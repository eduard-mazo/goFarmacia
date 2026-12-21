package backend

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Linking purchase lines to catalog products (see migration 17).
//
// The engine links what exact data proves, in this order:
//  1. a person's decision for the (supplier, key) pair: confirmado / ignorado
//  2. the line's EAN is a catalog barcode
//  3. the supplier's code is a catalog barcode
//  4. a pair learned from 2–3 (every linked line of that supplier code points
//     to one product) — saved as an "automatico" crosswalk row
//  5. a CUM whose linked lines all point to one product
// Name similarity is never applied by the engine: it only feeds suggestions.

var vinculoMu sync.Mutex // one engine run at a time (sync workers + manual runs)

// VinculacionStats counts what one engine run changed.
type VinculacionStats struct {
	Directas   int64 `json:"directas"`   // set by a decision, EAN or barcode code
	Aprendidas int64 `json:"aprendidas"` // new or changed automatic pairs
	PorPar     int64 `json:"porPar"`     // lines linked through a learned pair
	PorCUM     int64 `json:"porCum"`     // lines linked through a CUM
	DuracionMS int64 `json:"duracionMs"`
}

// AutoVincular runs the engine. facturaUUID limits the lines it updates to one
// document ("" = all); what it learns always comes from every line.
func (d *Db) AutoVincular(ctx context.Context, facturaUUID string) (VinculacionStats, error) {
	vinculoMu.Lock()
	defer vinculoMu.Unlock()
	start := time.Now()
	var st VinculacionStats

	tx, err := d.DB.BeginTx(ctx, nil)
	if err != nil {
		return st, err
	}
	defer func() { _ = tx.Rollback() }()

	var scope any
	if facturaUUID != "" {
		scope = facturaUUID
	}
	exec := func(dst *int64, q string, args ...any) error {
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			return err
		}
		if dst != nil {
			n, _ := res.RowsAffected()
			*dst += n
		}
		return nil
	}

	// 1–3. Direct evidence. Lines linked by a learned pair or CUM are left for
	// steps 4–5 unless direct evidence now exists for them.
	if err := exec(&st.Directas, `
		UPDATE facturas_compra_detalles d
		   SET producto_uuid = v.prod, vinculo = v.origen
		  FROM (
			SELECT d.uuid,
			       CASE WHEN pp.estado = 'confirmado' THEN pp.producto_uuid
			            WHEN pp.estado = 'ignorado'   THEN NULL
			            WHEN pe.uuid IS NOT NULL      THEN pe.uuid
			            WHEN pc.uuid IS NOT NULL      THEN pc.uuid END AS prod,
			       CASE WHEN pp.estado = 'confirmado' THEN pp.origen
			            WHEN pp.estado = 'ignorado'   THEN 'ignorado'
			            WHEN pe.uuid IS NOT NULL      THEN 'ean'
			            WHEN pc.uuid IS NOT NULL      THEN 'codigo' END AS origen,
			       d.vinculo AS actual
			  FROM facturas_compra_detalles d
			  JOIN facturas_compra f ON f.uuid = d.factura_compra_uuid
			  LEFT JOIN producto_proveedor pp
			         ON pp.proveedor_nit = f.proveedor_nit AND pp.clave = d.clave_vinculo
			        AND pp.estado IN ('confirmado', 'ignorado')
			  LEFT JOIN productos pe ON pe.codigo = d.ean AND pe.deleted_at IS NULL
			  LEFT JOIN productos pc ON d.clave_vinculo LIKE 'c:%' AND length(d.clave_vinculo) >= 10
			        AND pc.codigo = substr(d.clave_vinculo, 3) AND pc.deleted_at IS NULL
			 WHERE ($1::uuid IS NULL OR d.factura_compra_uuid = $1::uuid)
		  ) v
		 WHERE d.uuid = v.uuid
		   AND (v.origen IS NOT NULL OR v.actual IN ('ean', 'codigo', 'ignorado')
		        OR (v.actual IS NOT NULL AND v.actual NOT IN ('par', 'cum')))
		   AND (d.producto_uuid IS DISTINCT FROM v.prod OR d.vinculo IS DISTINCT FROM v.origen)`, scope); err != nil {
		return st, fmt.Errorf("vínculos directos: %w", err)
	}

	learn := func(origen string, from []string) error {
		// A (supplier, key) pair whose linked lines all point to one product.
		// Person-made rows are never touched; automatic ones follow the data.
		return exec(&st.Aprendidas, `
			INSERT INTO producto_proveedor (uuid, proveedor_nit, clave, producto_uuid, estado, origen, descripcion)
			SELECT gen_random_uuid(), f.proveedor_nit, d.clave_vinculo, MIN(d.producto_uuid::text)::uuid,
			       'automatico', $1, MAX(d.descripcion)
			  FROM facturas_compra_detalles d
			  JOIN facturas_compra f ON f.uuid = d.factura_compra_uuid
			 WHERE d.producto_uuid IS NOT NULL AND d.vinculo = ANY($2)
			   AND ($3::uuid IS NULL OR EXISTS (
			        SELECT 1 FROM facturas_compra_detalles d2
			         WHERE d2.factura_compra_uuid = $3::uuid AND d2.clave_vinculo = d.clave_vinculo
			           AND f.uuid IS NOT NULL
			           AND f.proveedor_nit = (SELECT proveedor_nit FROM facturas_compra WHERE uuid = $3::uuid)))
			 GROUP BY f.proveedor_nit, d.clave_vinculo
			HAVING COUNT(DISTINCT d.producto_uuid) = 1
			ON CONFLICT (proveedor_nit, clave) DO UPDATE
			   SET producto_uuid = EXCLUDED.producto_uuid, origen = EXCLUDED.origen, updated_at = now()
			 WHERE producto_proveedor.estado = 'automatico'
			   AND producto_proveedor.producto_uuid IS DISTINCT FROM EXCLUDED.producto_uuid`, origen, pqArray(from), scope)
	}
	applyPairs := func() error {
		return exec(&st.PorPar, `
			UPDATE facturas_compra_detalles d
			   SET producto_uuid = pp.producto_uuid, vinculo = 'par'
			  FROM facturas_compra f, producto_proveedor pp
			 WHERE f.uuid = d.factura_compra_uuid
			   AND pp.proveedor_nit = f.proveedor_nit AND pp.clave = d.clave_vinculo
			   AND pp.estado = 'automatico'
			   AND (d.vinculo IS NULL OR d.vinculo IN ('par', 'cum'))
			   AND d.producto_uuid IS DISTINCT FROM pp.producto_uuid
			   AND ($1::uuid IS NULL OR d.factura_compra_uuid = $1::uuid)`, scope)
	}

	// 4. Pairs learned from direct links, applied to the rest.
	if err := learn("par", []string{"ean", "codigo"}); err != nil {
		return st, fmt.Errorf("aprender pares: %w", err)
	}
	if err := applyPairs(); err != nil {
		return st, fmt.Errorf("aplicar pares: %w", err)
	}

	// 5. CUM: one CUM whose linked lines all point to one product.
	if err := exec(&st.PorCUM, `
		WITH cum AS (
			SELECT d.cum, MIN(d.producto_uuid::text)::uuid AS prod
			  FROM facturas_compra_detalles d
			 WHERE d.cum IS NOT NULL AND d.producto_uuid IS NOT NULL AND d.vinculo <> 'ignorado'
			   AND ($1::uuid IS NULL OR d.cum IN (SELECT cum FROM facturas_compra_detalles WHERE factura_compra_uuid = $1::uuid AND cum IS NOT NULL))
			 GROUP BY d.cum
			HAVING COUNT(DISTINCT d.producto_uuid) = 1)
		UPDATE facturas_compra_detalles d
		   SET producto_uuid = cum.prod, vinculo = 'cum'
		  FROM cum
		 WHERE d.cum = cum.cum AND d.producto_uuid IS NULL AND d.vinculo IS NULL
		   AND ($1::uuid IS NULL OR d.factura_compra_uuid = $1::uuid)`, scope); err != nil {
		return st, fmt.Errorf("vínculos por CUM: %w", err)
	}
	// Pairs seen only through a CUM are learned too, so the supplier's other
	// lines of that code follow.
	if st.PorCUM > 0 {
		if err := learn("cum", []string{"cum"}); err != nil {
			return st, fmt.Errorf("aprender pares por CUM: %w", err)
		}
		if err := applyPairs(); err != nil {
			return st, fmt.Errorf("aplicar pares por CUM: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return st, err
	}
	st.DuracionMS = time.Since(start).Milliseconds()
	return st, nil
}

// autoVincularFactura links one new or reprocessed document; a failure is
// logged and never fails the import.
func (d *Db) autoVincularFactura(facturaUUID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := d.AutoVincular(ctx, facturaUUID); err != nil && d.Log != nil {
		d.Log.Warnf("[vinculación] factura %s: %v", facturaUUID, err)
	}
}

// pqArray passes a []string as a Postgres text array literal.
func pqArray(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(x) + `"`
	}
	return "{" + strings.Join(q, ",") + "}"
}

// ── Summary ──────────────────────────────────────────────────────────────────

type VinculacionProveedor struct {
	NIT        string `json:"nit"`
	Nombre     string `json:"nombre"`
	Lineas     int    `json:"lineas"`
	Vinculadas int    `json:"vinculadas"`
	Ignoradas  int    `json:"ignoradas"`
	Pendientes int    `json:"pendientes"` // (supplier, key) pairs still to review
}

type VinculacionResumen struct {
	Meses       int                    `json:"meses"`
	Lineas      int                    `json:"lineas"`
	Vinculadas  int                    `json:"vinculadas"`
	Ignoradas   int                    `json:"ignoradas"`
	PorOrigen   map[string]int         `json:"porOrigen"`
	Pares       int                    `json:"pares"`       // pending pairs
	Confirmados int                    `json:"confirmados"` // crosswalk rows chosen by a person
	Automaticos int                    `json:"automaticos"`
	Productos   int                    `json:"productos"` // catalog products with linked purchases
	Proveedores []VinculacionProveedor `json:"proveedores"`
}

func periodoDesde(meses int) time.Time {
	if meses <= 0 {
		return time.Date(1900, 1, 1, 0, 0, 0, 0, time.Local)
	}
	return time.Now().AddDate(0, -meses, 0)
}

// ResumenVinculacion reports coverage over invoices (tipo 01) of the last
// `meses` months (0 = all).
func (d *Db) ResumenVinculacion(ctx context.Context, meses int) (VinculacionResumen, error) {
	r := VinculacionResumen{Meses: meses, PorOrigen: map[string]int{}}
	desde := periodoDesde(meses)
	rows, err := d.Query(ctx, `
		SELECT f.proveedor_nit, MAX(f.proveedor_nombre),
		       COUNT(*),
		       COUNT(*) FILTER (WHERE d.producto_uuid IS NOT NULL),
		       COUNT(*) FILTER (WHERE d.vinculo = 'ignorado'),
		       COUNT(DISTINCT d.clave_vinculo) FILTER (WHERE d.producto_uuid IS NULL AND d.vinculo IS DISTINCT FROM 'ignorado')
		  FROM facturas_compra_detalles d
		  JOIN facturas_compra f ON f.uuid = d.factura_compra_uuid
		 WHERE COALESCE(f.tipo_documento, '01') = '01' AND f.fecha_emision >= $1
		 GROUP BY f.proveedor_nit
		 ORDER BY COUNT(*) DESC`, desde)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var p VinculacionProveedor
		if err := rows.Scan(&p.NIT, &p.Nombre, &p.Lineas, &p.Vinculadas, &p.Ignoradas, &p.Pendientes); err != nil {
			return r, err
		}
		r.Lineas += p.Lineas
		r.Vinculadas += p.Vinculadas
		r.Ignoradas += p.Ignoradas
		r.Pares += p.Pendientes
		r.Proveedores = append(r.Proveedores, p)
	}
	if err := rows.Err(); err != nil {
		return r, err
	}
	orows, err := d.Query(ctx, `
		SELECT COALESCE(d.vinculo, 'pendiente'), COUNT(*)
		  FROM facturas_compra_detalles d
		  JOIN facturas_compra f ON f.uuid = d.factura_compra_uuid
		 WHERE COALESCE(f.tipo_documento, '01') = '01' AND f.fecha_emision >= $1
		 GROUP BY 1`, desde)
	if err != nil {
		return r, err
	}
	defer orows.Close()
	for orows.Next() {
		var k string
		var n int
		if err := orows.Scan(&k, &n); err != nil {
			return r, err
		}
		r.PorOrigen[k] = n
	}
	if err := orows.Err(); err != nil {
		return r, err
	}
	err = d.QueryRow(ctx, `
		SELECT COUNT(*) FILTER (WHERE estado <> 'automatico'),
		       COUNT(*) FILTER (WHERE estado = 'automatico'),
		       (SELECT COUNT(DISTINCT producto_uuid) FROM facturas_compra_detalles WHERE producto_uuid IS NOT NULL)
		  FROM producto_proveedor`).Scan(&r.Confirmados, &r.Automaticos, &r.Productos)
	return r, err
}

// ── Review queue ─────────────────────────────────────────────────────────────

// PendienteVinculo is one (supplier, key) pair with unlinked purchase lines.
type PendienteVinculo struct {
	ProveedorNIT    string               `json:"proveedorNit"`
	ProveedorNombre string               `json:"proveedorNombre"`
	Clave           string               `json:"clave"`
	Codigo          string               `json:"codigo"` // supplier code ("" when keyed by description)
	Descripcion     string               `json:"descripcion"`
	EAN             string               `json:"ean"`
	CUM             string               `json:"cum"`
	UnidadMedida    string               `json:"unidadMedida"`
	Lineas          int                  `json:"lineas"`
	Pedidos         int                  `json:"pedidos"`
	Unidades        float64              `json:"unidades"`
	UltimaCompra    string               `json:"ultimaCompra"`
	UltimoCosto     float64              `json:"ultimoCosto"`
	Sugerencias     []SugerenciaProducto `json:"sugerencias"`
	FactorSugerido  float64              `json:"factorSugerido"`
}

type PendientesFiltro struct {
	Meses        int    `query:"meses"`
	ProveedorNIT string `query:"proveedor"`
	Buscar       string `query:"q"`
	Limite       int    `query:"limite"`
	Desplazar    int    `query:"desde"`
}

type PendientesPagina struct {
	Total int                `json:"total"`
	Items []PendienteVinculo `json:"items"`
}

func (d *Db) cargarMatcher(ctx context.Context) (*matcherCatalogo, error) {
	rows, err := d.Query(ctx, `SELECT uuid::text, COALESCE(nombre,''), COALESCE(codigo,''), COALESCE(precio_venta,0) FROM productos WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []catalogoItem
	for rows.Next() {
		var it catalogoItem
		if err := rows.Scan(&it.uuid, &it.nombre, &it.codigo, &it.precio); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return nuevoMatcher(items), nil
}

// ObtenerPendientesVinculo lists the pairs to review, most purchase lines
// first, each with up to three suggested catalog products.
func (d *Db) ObtenerPendientesVinculo(ctx context.Context, f PendientesFiltro) (PendientesPagina, error) {
	var page PendientesPagina
	if f.Limite <= 0 || f.Limite > 200 {
		f.Limite = 50
	}
	if f.Desplazar < 0 {
		f.Desplazar = 0
	}
	desde := periodoDesde(f.Meses)
	q := strings.TrimSpace(f.Buscar)
	rows, err := d.Query(ctx, `
		WITH p AS (
			SELECT f.proveedor_nit, d.clave_vinculo,
			       MAX(f.proveedor_nombre) AS prov,
			       (ARRAY_AGG(d.descripcion ORDER BY f.fecha_emision DESC))[1] AS descripcion,
			       MAX(d.ean) AS ean, MAX(d.cum) AS cum,
			       (ARRAY_AGG(d.unidad_medida ORDER BY f.fecha_emision DESC) FILTER (WHERE d.unidad_medida IS NOT NULL))[1] AS um,
			       COUNT(*) AS lineas, COUNT(DISTINCT d.factura_compra_uuid) AS pedidos,
			       SUM(d.cantidad) AS unidades, MAX(f.fecha_emision) AS ultima,
			       (ARRAY_AGG(COALESCE(d.precio_neto, d.precio_unitario) ORDER BY f.fecha_emision DESC)
			          FILTER (WHERE NOT d.bonificacion))[1] AS costo
			  FROM facturas_compra_detalles d
			  JOIN facturas_compra f ON f.uuid = d.factura_compra_uuid
			 WHERE COALESCE(f.tipo_documento, '01') = '01'
			   AND d.producto_uuid IS NULL AND d.vinculo IS NULL
			   AND f.fecha_emision >= $1
			   AND ($2 = '' OR f.proveedor_nit = $2)
			   AND ($3 = '' OR d.descripcion ILIKE '%' || $3 || '%' OR d.clave_vinculo ILIKE '%' || $3 || '%' OR d.ean = $3)
			 GROUP BY f.proveedor_nit, d.clave_vinculo)
		SELECT proveedor_nit, prov, clave_vinculo, descripcion, COALESCE(ean,''), COALESCE(cum,''), COALESCE(um,''),
		       lineas, pedidos, COALESCE(unidades,0), ultima::date::text, COALESCE(costo,0), COUNT(*) OVER ()
		  FROM p
		 ORDER BY lineas DESC, pedidos DESC, ultima DESC, clave_vinculo
		 LIMIT $4 OFFSET $5`, desde, f.ProveedorNIT, q, f.Limite, f.Desplazar)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var p PendienteVinculo
		if err := rows.Scan(&p.ProveedorNIT, &p.ProveedorNombre, &p.Clave, &p.Descripcion, &p.EAN, &p.CUM, &p.UnidadMedida,
			&p.Lineas, &p.Pedidos, &p.Unidades, &p.UltimaCompra, &p.UltimoCosto, &page.Total); err != nil {
			return page, err
		}
		if strings.HasPrefix(p.Clave, "c:") {
			p.Codigo = p.Clave[2:]
		}
		p.UltimoCosto = math.Round(p.UltimoCosto)
		page.Items = append(page.Items, p)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Items) == 0 {
		page.Items = []PendienteVinculo{}
		return page, nil
	}
	m, err := d.cargarMatcher(ctx)
	if err != nil {
		return page, err
	}
	for i := range page.Items {
		p := &page.Items[i]
		p.Sugerencias = m.sugerir(p.Descripcion, 3)
		for j := range p.Sugerencias {
			s := &p.Sugerencias[j]
			s.Factor = sugerirFactor(p.Descripcion, s.Nombre, p.UltimoCosto, s.PrecioVenta)
		}
		p.FactorSugerido = sugerirFactor(p.Descripcion, "", p.UltimoCosto, 0)
		if len(p.Sugerencias) > 0 {
			p.FactorSugerido = p.Sugerencias[0].Factor
		}
	}
	return page, nil
}

// ── Decisions ────────────────────────────────────────────────────────────────

// VinculoDecision is a person's decision for one (supplier, key) pair.
type VinculoDecision struct {
	ProveedorNIT string  `json:"proveedorNit"`
	Clave        string  `json:"clave"`
	ProductoUUID string  `json:"productoUuid"`
	Factor       float64 `json:"factor"`
	Origen       string  `json:"origen"` // nombre (a suggestion) | manual (searched) | nuevo (created)
}

var ErrVinculoInvalido = errors.New("vínculo inválido")

func (v *VinculoDecision) validar(conProducto bool) error {
	v.ProveedorNIT = strings.TrimSpace(v.ProveedorNIT)
	v.Clave = strings.TrimSpace(v.Clave)
	if v.ProveedorNIT == "" || (!strings.HasPrefix(v.Clave, "c:") && !strings.HasPrefix(v.Clave, "d:")) {
		return fmt.Errorf("%w: proveedor y clave son obligatorios", ErrVinculoInvalido)
	}
	if conProducto {
		if _, err := uuid.Parse(v.ProductoUUID); err != nil {
			return fmt.Errorf("%w: producto inválido", ErrVinculoInvalido)
		}
	}
	if v.Factor == 0 {
		v.Factor = 1
	}
	if v.Factor < 0 || v.Factor > 100000 || math.IsNaN(v.Factor) {
		return fmt.Errorf("%w: el factor debe ser mayor que 0", ErrVinculoInvalido)
	}
	switch v.Origen {
	case "nombre", "manual", "nuevo":
	default:
		v.Origen = "manual"
	}
	return nil
}

// ConfirmarVinculos saves people's decisions and applies them to the lines.
// confirmadoPor is the user's UUID ("" if unknown).
func (d *Db) ConfirmarVinculos(ctx context.Context, decisiones []VinculoDecision, confirmadoPor string) (int64, error) {
	if len(decisiones) == 0 {
		return 0, nil
	}
	for i := range decisiones {
		if err := decisiones[i].validar(true); err != nil {
			return 0, err
		}
	}
	var by any
	if _, err := uuid.Parse(confirmadoPor); err == nil {
		by = confirmadoPor
	}
	vinculoMu.Lock()
	defer vinculoMu.Unlock()
	tx, err := d.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var lineas int64
	for _, v := range decisiones {
		var ok bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM productos WHERE uuid = $1 AND deleted_at IS NULL)`, v.ProductoUUID).Scan(&ok); err != nil {
			return 0, err
		}
		if !ok {
			return 0, fmt.Errorf("%w: el producto no existe", ErrVinculoInvalido)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO producto_proveedor (uuid, proveedor_nit, clave, producto_uuid, estado, origen, factor, descripcion, confirmado_por)
			VALUES ($1, $2, $3, $4, 'confirmado', $5, $6, $7, $8)
			ON CONFLICT (proveedor_nit, clave) DO UPDATE
			   SET producto_uuid = EXCLUDED.producto_uuid, estado = 'confirmado', origen = EXCLUDED.origen,
			       factor = EXCLUDED.factor, confirmado_por = EXCLUDED.confirmado_por, updated_at = now()`,
			uuid.NewString(), v.ProveedorNIT, v.Clave, v.ProductoUUID, v.Origen, v.Factor,
			descripcionDeClave(v.Clave), by); err != nil {
			return 0, err
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE facturas_compra_detalles d
			   SET producto_uuid = $3, vinculo = $4
			  FROM facturas_compra f
			 WHERE f.uuid = d.factura_compra_uuid AND f.proveedor_nit = $1 AND d.clave_vinculo = $2`,
			v.ProveedorNIT, v.Clave, v.ProductoUUID, v.Origen)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		lineas += n
	}
	return lineas, tx.Commit()
}

func descripcionDeClave(clave string) any {
	if strings.HasPrefix(clave, "d:") {
		return clave[2:]
	}
	return nil
}

// IgnorarVinculo marks a pair as "not a product" (a fee, freight…).
func (d *Db) IgnorarVinculo(ctx context.Context, v VinculoDecision, confirmadoPor string) (int64, error) {
	if err := v.validar(false); err != nil {
		return 0, err
	}
	var by any
	if _, err := uuid.Parse(confirmadoPor); err == nil {
		by = confirmadoPor
	}
	vinculoMu.Lock()
	defer vinculoMu.Unlock()
	tx, err := d.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO producto_proveedor (uuid, proveedor_nit, clave, producto_uuid, estado, origen, descripcion, confirmado_por)
		VALUES ($1, $2, $3, NULL, 'ignorado', 'manual', $4, $5)
		ON CONFLICT (proveedor_nit, clave) DO UPDATE
		   SET producto_uuid = NULL, estado = 'ignorado', origen = 'manual', confirmado_por = EXCLUDED.confirmado_por, updated_at = now()`,
		uuid.NewString(), v.ProveedorNIT, v.Clave, descripcionDeClave(v.Clave), by); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE facturas_compra_detalles d
		   SET producto_uuid = NULL, vinculo = 'ignorado'
		  FROM facturas_compra f
		 WHERE f.uuid = d.factura_compra_uuid AND f.proveedor_nit = $1 AND d.clave_vinculo = $2`,
		v.ProveedorNIT, v.Clave)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, tx.Commit()
}

// DesvincularClave undoes a decision: the pair's lines go back to the review
// queue (or to what exact data proves, on the next engine run).
func (d *Db) DesvincularClave(ctx context.Context, v VinculoDecision) (int64, error) {
	if err := v.validar(false); err != nil {
		return 0, err
	}
	vinculoMu.Lock()
	tx, err := d.DB.BeginTx(ctx, nil)
	if err != nil {
		vinculoMu.Unlock()
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM producto_proveedor WHERE proveedor_nit = $1 AND clave = $2`, v.ProveedorNIT, v.Clave); err != nil {
		vinculoMu.Unlock()
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE facturas_compra_detalles d
		   SET producto_uuid = NULL, vinculo = NULL
		  FROM facturas_compra f
		 WHERE f.uuid = d.factura_compra_uuid AND f.proveedor_nit = $1 AND d.clave_vinculo = $2`,
		v.ProveedorNIT, v.Clave)
	if err != nil {
		vinculoMu.Unlock()
		return 0, err
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		vinculoMu.Unlock()
		return 0, err
	}
	vinculoMu.Unlock()
	// Exact data (EAN, barcode code, CUM) may still prove a link.
	if _, err := d.AutoVincular(ctx, ""); err != nil {
		return n, err
	}
	return n, nil
}

// NuevoProductoDesdeCompra creates a catalog product from a supplier line and
// links the pair to it. Stock starts at 0 (inventory is out of scope).
type NuevoProductoDesdeCompra struct {
	ProveedorNIT string  `json:"proveedorNit"`
	Clave        string  `json:"clave"`
	Nombre       string  `json:"nombre"`
	Codigo       string  `json:"codigo"` // barcode; empty = an internal code is generated
	PrecioVenta  float64 `json:"precioVenta"`
	Factor       float64 `json:"factor"`
}

func (d *Db) CrearProductoDesdeCompra(ctx context.Context, req NuevoProductoDesdeCompra, vendedorUUID string) (Producto, int64, error) {
	req.Nombre = strings.TrimSpace(req.Nombre)
	req.Codigo = strings.TrimSpace(req.Codigo)
	if req.Nombre == "" {
		return Producto{}, 0, fmt.Errorf("%w: el nombre es obligatorio", ErrVinculoInvalido)
	}
	if req.PrecioVenta < 0 {
		return Producto{}, 0, fmt.Errorf("%w: el precio no puede ser negativo", ErrVinculoInvalido)
	}
	if req.Codigo == "" {
		req.Codigo = "INT-" + strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:10])
	}
	dec := VinculoDecision{ProveedorNIT: req.ProveedorNIT, Clave: req.Clave, Factor: req.Factor, Origen: "nuevo"}
	if err := dec.validar(false); err != nil {
		return Producto{}, 0, err
	}
	p, err := d.RegistrarProducto(NuevoProducto{
		VendedorUUID: vendedorUUID, Nombre: req.Nombre, Codigo: req.Codigo, PrecioVenta: req.PrecioVenta, Stock: 0,
	})
	if err != nil {
		return Producto{}, 0, err
	}
	dec.ProductoUUID = p.UUID
	n, err := d.ConfirmarVinculos(ctx, []VinculoDecision{dec}, vendedorUUID)
	return p, n, err
}

// ── Purchases of one product ─────────────────────────────────────────────────

type CompraProveedor struct {
	NIT          string   `json:"nit"`
	Nombre       string   `json:"nombre"`
	Pedidos      int      `json:"pedidos"`
	Unidades     float64  `json:"unidades"`     // supplier units
	UnidadesProd float64  `json:"unidadesProd"` // catalog units (× factor)
	CostoTipico  float64  `json:"costoTipico"`  // median net cost per supplier unit, last 6 months with purchases
	CostoUnidad  float64  `json:"costoUnidad"`  // the same per catalog unit
	UltimoCosto  float64  `json:"ultimoCosto"`
	UltimaCompra string   `json:"ultimaCompra"`
	Codigos      []string `json:"codigos"`
}

type ComprasProducto struct {
	ProductoUUID string            `json:"productoUuid"`
	Nombre       string            `json:"nombre"`
	Codigo       string            `json:"codigo"`
	PrecioVenta  float64           `json:"precioVenta"`
	Meses        int               `json:"meses"`
	Proveedores  []CompraProveedor `json:"proveedores"`
	Mensual      []CompraMes       `json:"mensual"`
}

type CompraMes struct {
	Mes      string  `json:"mes"`
	Unidades float64 `json:"unidades"` // catalog units
	Pedidos  int     `json:"pedidos"`
}

// ObtenerComprasDeProducto answers "who did I buy this from, how much and at
// what cost" for one catalog product over the last `meses` months.
func (d *Db) ObtenerComprasDeProducto(ctx context.Context, productoUUID string, meses int) (ComprasProducto, error) {
	out := ComprasProducto{ProductoUUID: productoUUID, Meses: meses, Proveedores: []CompraProveedor{}, Mensual: []CompraMes{}}
	if _, err := uuid.Parse(productoUUID); err != nil {
		return out, fmt.Errorf("%w: producto inválido", ErrVinculoInvalido)
	}
	if err := d.QueryRow(ctx, `SELECT COALESCE(nombre,''), COALESCE(codigo,''), COALESCE(precio_venta,0) FROM productos WHERE uuid = $1`, productoUUID).
		Scan(&out.Nombre, &out.Codigo, &out.PrecioVenta); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return out, fmt.Errorf("%w: el producto no existe", ErrVinculoInvalido)
		}
		return out, err
	}
	desde := periodoDesde(meses)
	rows, err := d.Query(ctx, `
		WITH l AS (
			SELECT f.proveedor_nit, f.proveedor_nombre, f.fecha_emision, d.factura_compra_uuid, d.cantidad,
			       d.bonificacion, COALESCE(d.precio_neto, d.precio_unitario) AS costo, d.clave_vinculo,
			       COALESCE(pp.factor, 1) AS factor
			  FROM facturas_compra_detalles d
			  JOIN facturas_compra f ON f.uuid = d.factura_compra_uuid
			  LEFT JOIN producto_proveedor pp ON pp.proveedor_nit = f.proveedor_nit AND pp.clave = d.clave_vinculo
			 WHERE d.producto_uuid = $1 AND COALESCE(f.tipo_documento, '01') = '01' AND f.fecha_emision >= $2),
		recientes AS (
			SELECT proveedor_nit, MAX(fecha_emision) - INTERVAL '6 months' AS desde FROM l GROUP BY 1)
		SELECT l.proveedor_nit, MAX(l.proveedor_nombre),
		       COUNT(DISTINCT l.factura_compra_uuid), SUM(l.cantidad), SUM(l.cantidad * l.factor),
		       COALESCE(PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY l.costo)
		                FILTER (WHERE NOT l.bonificacion AND l.costo > 0 AND l.fecha_emision >= r.desde), 0),
		       COALESCE(PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY l.costo / l.factor)
		                FILTER (WHERE NOT l.bonificacion AND l.costo > 0 AND l.fecha_emision >= r.desde), 0),
		       COALESCE((ARRAY_AGG(l.costo ORDER BY l.fecha_emision DESC) FILTER (WHERE NOT l.bonificacion AND l.costo > 0))[1], 0),
		       MAX(l.fecha_emision)::date::text,
		       ARRAY_AGG(DISTINCT l.clave_vinculo)
		  FROM l JOIN recientes r USING (proveedor_nit)
		 GROUP BY l.proveedor_nit
		 ORDER BY COUNT(DISTINCT l.factura_compra_uuid) DESC`, productoUUID, desde)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var p CompraProveedor
		var claves []byte
		if err := rows.Scan(&p.NIT, &p.Nombre, &p.Pedidos, &p.Unidades, &p.UnidadesProd, &p.CostoTipico, &p.CostoUnidad,
			&p.UltimoCosto, &p.UltimaCompra, &claves); err != nil {
			return out, err
		}
		for _, c := range parsePgTextArray(string(claves)) {
			if strings.HasPrefix(c, "c:") {
				p.Codigos = append(p.Codigos, c[2:])
			}
		}
		p.CostoTipico = math.Round(p.CostoTipico)
		p.CostoUnidad = math.Round(p.CostoUnidad)
		p.UltimoCosto = math.Round(p.UltimoCosto)
		out.Proveedores = append(out.Proveedores, p)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	mrows, err := d.Query(ctx, `
		SELECT to_char(date_trunc('month', f.fecha_emision), 'YYYY-MM'),
		       SUM(d.cantidad * COALESCE(pp.factor, 1)), COUNT(DISTINCT d.factura_compra_uuid)
		  FROM facturas_compra_detalles d
		  JOIN facturas_compra f ON f.uuid = d.factura_compra_uuid
		  LEFT JOIN producto_proveedor pp ON pp.proveedor_nit = f.proveedor_nit AND pp.clave = d.clave_vinculo
		 WHERE d.producto_uuid = $1 AND COALESCE(f.tipo_documento, '01') = '01' AND f.fecha_emision >= $2
		 GROUP BY 1 ORDER BY 1`, productoUUID, desde)
	if err != nil {
		return out, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var m CompraMes
		if err := mrows.Scan(&m.Mes, &m.Unidades, &m.Pedidos); err != nil {
			return out, err
		}
		out.Mensual = append(out.Mensual, m)
	}
	return out, mrows.Err()
}

// parsePgTextArray reads a Postgres text[] literal such as {a,"b c"}.
func parsePgTextArray(s string) []string {
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return nil
	}
	s = s[1 : len(s)-1]
	var out []string
	var b strings.Builder
	inQ, esc := false, false
	for _, r := range s {
		switch {
		case esc:
			b.WriteRune(r)
			esc = false
		case r == '\\':
			esc = true
		case r == '"':
			inQ = !inQ
		case r == ',' && !inQ:
			out = append(out, b.String())
			b.Reset()
		default:
			b.WriteRune(r)
		}
	}
	if s != "" {
		out = append(out, b.String())
	}
	return out
}
