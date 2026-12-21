package backend

// ─────────────────────────────────────────────────────────────────────────────
// Archivo del XML original de cada documento de compra y reproceso con el
// lector v2.
//
//   - guardarXMLFacturaTx / AdjuntarXMLFactura: guardan el XML (gzip) una vez
//     por documento. Lo hace la sincronización normal y la recuperación masiva.
//   - ReprocesarFacturaCompra: vuelve a leer el XML guardado y completa los
//     campos v2 de la cabecera y de cada línea. NO cambia cantidades, precios,
//     totales, descripción, propiedades ni el estado del documento; solo
//     corrige codigo_producto (guardando el valor anterior en codigo_original).
//   - emparejarLineas: une cada línea guardada con su línea del XML usando los
//     valores que v1 guardó (código v1, cantidad, precio, total).
// ─────────────────────────────────────────────────────────────────────────────

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"goFarmacia/internal/processor"

	"github.com/google/uuid"
)

const maxArchivedXMLSize = 20 << 20 // same limit as a ZIP entry

// ─── Conversión ParsedProduct → modelo ───────────────────────────────────────

// facturaDesdeProductos builds the document to store from the parsed lines of
// one XML (all lines share the document-level fields).
func facturaDesdeProductos(products []processor.ParsedProduct, messageID string, xmlRaw []byte) FacturaCompra {
	sample := products[0]
	fechaEmision, _ := time.ParseInLocation("2006-01-02", sample.IssueDate, time.Local)
	f := FacturaCompra{
		UUID:                 uuid.NewString(),
		ProveedorNIT:         sample.SupplierNIT,
		ProveedorNombre:      sample.SupplierName,
		ClienteNIT:           sample.CustomerNIT,
		ClienteNombre:        sample.CustomerName,
		NumeroFactura:        sample.InvoiceID,
		CUFE:                 sample.DocumentUUID,
		FechaEmision:         fechaEmision,
		Moneda:               sample.Currency,
		Total:                sample.TotalInvoice,
		Estado:               "PENDIENTE",
		TipoDocumento:        sample.DocumentType,
		ReferenciaDocumento:  sample.ReferenciaDoc,
		EmailMessageID:       messageID,
		OrdenCompra:          sample.OrderRef,
		Remision:             sample.DespatchRef,
		FechaVencimientoPago: sample.DueDate,
		FormaPago:            sample.PaymentForm,
		ParserVersion:        processor.ParserVersion,
		XMLRaw:               xmlRaw,
	}
	for _, p := range products {
		f.IVA += p.TaxAmount
		f.Subtotal += p.Total
		f.Detalles = append(f.Detalles, detalleDesdeProducto(p))
	}
	return f
}

func detalleDesdeProducto(p processor.ParsedProduct) FacturaCompraDetalle {
	return FacturaCompraDetalle{
		UUID:              uuid.NewString(),
		CodigoProducto:    p.Code,
		Descripcion:       p.Description,
		Cantidad:          p.Quantity,
		PrecioUnitario:    p.UnitPrice,
		TotalLinea:        p.Total,
		ImpuestoLinea:     p.TaxAmount,
		Propiedades:       p.Properties,
		Linea:             p.LineNumber,
		CodigoVendedor:    p.SellerCode,
		CodigoEstandar:    p.StandardCode,
		EsquemaEstandar:   p.StandardScheme,
		EAN:               p.EAN,
		CUM:               p.CUM,
		RegistroSanitario: p.RegistroSanitario,
		Lote:              p.Lote,
		FechaVencimiento:  p.Vencimiento,
		UnidadMedida:      p.UnitCode,
		Empaque:           p.PackSize,
		PrecioNeto:        p.NetUnitPrice,
		DescuentoLinea:    p.Discount,
		Bonificacion:      p.IsFree,
		PrecioReferencia:  p.ReferencePrice,
	}
}

// ─── Archivo del XML ─────────────────────────────────────────────────────────

func gzipBytes(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if _, err := zw.Write(data); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func gunzipBytes(data []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out, err := io.ReadAll(io.LimitReader(zr, maxArchivedXMLSize+1))
	if err != nil {
		return nil, err
	}
	if len(out) > maxArchivedXMLSize {
		return nil, fmt.Errorf("XML archivado excede %d MB", maxArchivedXMLSize>>20)
	}
	return out, nil
}

type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// dbExecer adapts *Db (which handles a nil connection) to sqlExecer.
type dbExecer struct{ d *Db }

func (e dbExecer) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return e.d.Exec(ctx, query, args...)
}

// guardarXMLFacturaTx archives the XML of a document inside a transaction.
func guardarXMLFacturaTx(ctx context.Context, ex sqlExecer, facturaUUID string, xmlRaw []byte, origen string) error {
	_, err := guardarXMLFactura(ctx, ex, facturaUUID, xmlRaw, origen)
	return err
}

// guardarXMLFactura archives the XML of a document. Keeps the first copy:
// returns false if the document already had one.
func guardarXMLFactura(ctx context.Context, ex sqlExecer, facturaUUID string, xmlRaw []byte, origen string) (bool, error) {
	if len(xmlRaw) == 0 {
		return false, nil
	}
	if len(xmlRaw) > maxArchivedXMLSize {
		return false, fmt.Errorf("XML de %d MB excede el límite", len(xmlRaw)>>20)
	}
	gz, err := gzipBytes(xmlRaw)
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256(xmlRaw)
	res, err := ex.ExecContext(ctx, `
		INSERT INTO facturas_compra_xml (factura_compra_uuid, xml_gz, sha256, tamano_bytes, origen)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (factura_compra_uuid) DO NOTHING`,
		facturaUUID, gz, hex.EncodeToString(sum[:]), len(xmlRaw), origen)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ObtenerXMLFactura returns the archived XML of a document (nil if none).
func (d *Db) ObtenerXMLFactura(facturaUUID string) ([]byte, error) {
	var gz []byte
	err := d.QueryRow(context.Background(),
		`SELECT xml_gz FROM facturas_compra_xml WHERE factura_compra_uuid = $1`, facturaUUID).Scan(&gz)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return gunzipBytes(gz)
}

// AdjuntarXMLFactura archives the XML of an existing document (if it had none)
// and reprocesses the document when its data is from an older parser.
// Returns whether the XML was stored by this call.
func (d *Db) AdjuntarXMLFactura(facturaUUID string, xmlRaw []byte, origen string) (bool, *ReprocesoResultado, error) {
	ctx := context.Background()
	var version int
	var tiene bool
	if err := d.QueryRow(ctx, `
		SELECT parser_version,
		       EXISTS (SELECT 1 FROM facturas_compra_xml x WHERE x.factura_compra_uuid = f.uuid)
		FROM facturas_compra f WHERE f.uuid = $1`, facturaUUID).Scan(&version, &tiene); err != nil {
		return false, nil, err
	}
	if tiene && version >= processor.ParserVersion {
		return false, nil, nil // the usual case on a re-read: nothing to do
	}
	stored := false
	if !tiene {
		var err error
		if stored, err = guardarXMLFactura(ctx, dbExecer{d}, facturaUUID, xmlRaw, origen); err != nil {
			return false, nil, err
		}
	}
	if version >= processor.ParserVersion {
		return stored, nil, nil
	}
	res, err := d.ReprocesarFacturaCompra(facturaUUID)
	return stored, &res, err
}

// ─── Reproceso ───────────────────────────────────────────────────────────────

// ReprocesoResultado summarises one document reprocessed with the v2 parser.
type ReprocesoResultado struct {
	Lineas          int `json:"lineas"`      // lines stored in the DB
	Emparejadas     int `json:"emparejadas"` // stored lines paired with an XML line
	SinPar          int `json:"sinPar"`      // stored lines with no XML line (left untouched)
	XMLSinPar       int `json:"xmlSinPar"`   // XML lines with no stored line (not inserted)
	CodigosCorregid int `json:"codigosCorregidos"`
}

// lineaGuardada is the part of a stored line used to pair it.
type lineaGuardada struct {
	UUID      string
	CodigoV1  string // codigo_original when v2 corrected it, else codigo_producto
	Cantidad  float64
	Precio    float64
	Total     float64
	CodigoAct string
}

func cents(x float64) int64   { return int64(math.Round(x * 100)) }
func tenths4(x float64) int64 { return int64(math.Round(x * 10000)) }

// emparejarLineas pairs stored lines with XML lines. Each pass uses a looser
// key; within a key, lines are taken in order. Returns stored index → XML index.
func emparejarLineas(guardadas []lineaGuardada, xml []processor.ParsedProduct) map[int]int {
	type keyFn func(code string, q, p, t float64) string
	passes := []keyFn{
		func(c string, q, p, t float64) string {
			return fmt.Sprintf("%s|%d|%d|%d", strings.TrimSpace(c), tenths4(q), cents(p), cents(t))
		},
		func(_ string, q, p, t float64) string { return fmt.Sprintf("%d|%d|%d", tenths4(q), cents(p), cents(t)) },
		func(_ string, q, _, t float64) string { return fmt.Sprintf("%d|%d", tenths4(q), cents(t)) },
	}
	pares := map[int]int{}
	usadoXML := make([]bool, len(xml))
	for _, key := range passes {
		libres := map[string][]int{}
		for j, p := range xml {
			if !usadoXML[j] {
				k := key(p.CodeV1, p.Quantity, p.UnitPrice, p.Total)
				libres[k] = append(libres[k], j)
			}
		}
		for i, g := range guardadas {
			if _, ok := pares[i]; ok {
				continue
			}
			k := key(g.CodigoV1, g.Cantidad, g.Precio, g.Total)
			if cola := libres[k]; len(cola) > 0 {
				pares[i] = cola[0]
				usadoXML[cola[0]] = true
				libres[k] = cola[1:]
			}
		}
	}
	return pares
}

// ReprocesarFacturaCompra re-reads the archived XML of a document with the
// current parser and fills the v2 fields. Idempotent.
func (d *Db) ReprocesarFacturaCompra(facturaUUID string) (ReprocesoResultado, error) {
	var res ReprocesoResultado
	raw, err := d.ObtenerXMLFactura(facturaUUID)
	if err != nil {
		return res, err
	}
	if raw == nil {
		return res, fmt.Errorf("el documento no tiene XML archivado")
	}
	products, err := processor.ParseDocumentXMLBytes(raw)
	if err != nil {
		return res, fmt.Errorf("XML archivado no legible: %w", err)
	}
	if len(products) == 0 {
		return res, fmt.Errorf("XML archivado sin líneas")
	}

	ctx := context.Background()
	tx, err := d.BeginTx(ctx)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT uuid::text, COALESCE(codigo_original, codigo_producto, ''), COALESCE(codigo_producto,''),
		       cantidad::float8, precio_unitario::float8, total_linea::float8
		FROM facturas_compra_detalles
		WHERE factura_compra_uuid = $1
		ORDER BY linea NULLS LAST, created_at, uuid
		FOR UPDATE`, facturaUUID)
	if err != nil {
		return res, err
	}
	var guardadas []lineaGuardada
	for rows.Next() {
		var g lineaGuardada
		if err := rows.Scan(&g.UUID, &g.CodigoV1, &g.CodigoAct, &g.Cantidad, &g.Precio, &g.Total); err != nil {
			rows.Close()
			return res, err
		}
		guardadas = append(guardadas, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}

	pares := emparejarLineas(guardadas, products)
	res.Lineas = len(guardadas)
	res.Emparejadas = len(pares)
	res.SinPar = len(guardadas) - len(pares)
	res.XMLSinPar = len(products) - len(pares)

	for i, g := range guardadas {
		j, ok := pares[i]
		if !ok {
			// A line the XML no longer explains: leave it as it is, unnumbered.
			if _, err := tx.ExecContext(ctx,
				`UPDATE facturas_compra_detalles SET linea = NULL WHERE uuid = $1`, g.UUID); err != nil {
				return res, err
			}
			continue
		}
		p := products[j]
		if strings.TrimSpace(g.CodigoAct) != p.Code {
			res.CodigosCorregid++
		}
		var precioNeto any
		if p.Quantity > 0 {
			precioNeto = p.NetUnitPrice
		}
		_, err := tx.ExecContext(ctx, `
			UPDATE facturas_compra_detalles SET
				linea              = $2,
				codigo_original    = CASE WHEN codigo_original IS NULL AND COALESCE(codigo_producto,'') <> $3
				                          THEN COALESCE(codigo_producto,'') ELSE codigo_original END,
				codigo_producto    = $3,
				codigo_vendedor    = NULLIF($4,''),
				codigo_estandar    = NULLIF($5,''),
				esquema_estandar   = NULLIF($6,''),
				ean                = NULLIF($7,''),
				cum                = NULLIF($8,''),
				registro_sanitario = NULLIF($9,''),
				lote               = NULLIF($10,''),
				fecha_vencimiento  = NULLIF($11,'')::date,
				unidad_medida      = NULLIF($12,''),
				empaque            = NULLIF($13::numeric,0),
				precio_neto        = $14,
				descuento_linea    = $15,
				bonificacion       = $16,
				precio_referencia  = NULLIF($17::numeric,0)
			WHERE uuid = $1`,
			g.UUID, p.LineNumber, p.Code, p.SellerCode, p.StandardCode, p.StandardScheme,
			p.EAN, p.CUM, p.RegistroSanitario, p.Lote, p.Vencimiento, p.UnitCode,
			p.PackSize, precioNeto, p.Discount, p.IsFree, p.ReferencePrice)
		if err != nil {
			return res, fmt.Errorf("actualizar línea %d: %w", p.LineNumber, err)
		}
	}

	h := products[0]
	if _, err := tx.ExecContext(ctx, `
		UPDATE facturas_compra SET
			orden_compra           = NULLIF($2,''),
			remision               = NULLIF($3,''),
			fecha_vencimiento_pago = NULLIF($4,'')::date,
			forma_pago             = NULLIF($5,''),
			parser_version         = $6
		WHERE uuid = $1`,
		facturaUUID, h.OrderRef, h.DespatchRef, h.DueDate, h.PaymentForm, processor.ParserVersion); err != nil {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, err
	}
	// Codes may have changed: relink the document's lines.
	d.autoVincularFactura(facturaUUID)
	return res, nil
}

// ─── Reporte de calidad ──────────────────────────────────────────────────────

// CalidadProveedor is one row of the data-quality report.
type CalidadProveedor struct {
	ProveedorNIT       string `json:"proveedorNit"`
	ProveedorNombre    string `json:"proveedorNombre"`
	Facturas           int    `json:"facturas"`
	ConXML             int    `json:"conXml"`
	Reprocesadas       int    `json:"reprocesadas"`
	Lineas             int    `json:"lineas"`
	LineasSinPar       int    `json:"lineasSinPar"`
	CodigosCorregidos  int    `json:"codigosCorregidos"`
	SinCodigo          int    `json:"sinCodigo"`
	ConEAN             int    `json:"conEan"`
	EANEnCatalogo      int    `json:"eanEnCatalogo"`
	ConCUM             int    `json:"conCum"`
	ConLote            int    `json:"conLote"`
	ConVencimiento     int    `json:"conVencimiento"`
	Bonificaciones     int    `json:"bonificaciones"`
	PrecioNetoDistinto int    `json:"precioNetoDistinto"`
	UltimaFactura      string `json:"ultimaFactura"`
}

// ReporteCalidadXML is the report plus its totals.
type ReporteCalidadXML struct {
	Proveedores []CalidadProveedor `json:"proveedores"`
	Totales     CalidadProveedor   `json:"totales"`
	XMLBytes    int64              `json:"xmlBytes"`   // archived size (compressed)
	XMLVersion  int                `json:"xmlVersion"` // current parser version
}

// ReporteCalidadFacturasXML returns, per supplier, how much of the purchase
// data is archived, reprocessed and identified.
func (d *Db) ReporteCalidadFacturasXML() (ReporteCalidadXML, error) {
	ctx := context.Background()
	rep := ReporteCalidadXML{Proveedores: []CalidadProveedor{}, XMLVersion: processor.ParserVersion}
	rows, err := d.Query(ctx, `
		WITH f AS (
			SELECT fc.uuid, fc.proveedor_nit, fc.proveedor_nombre, fc.fecha_emision, fc.parser_version,
			       EXISTS (SELECT 1 FROM facturas_compra_xml x WHERE x.factura_compra_uuid = fc.uuid) AS con_xml
			FROM facturas_compra fc
		), l AS (
			SELECT f.proveedor_nit,
			       COUNT(dt.uuid)                                                      AS lineas,
			       COUNT(dt.uuid) FILTER (WHERE f.parser_version >= $1 AND dt.linea IS NULL) AS sin_par,
			       COUNT(dt.uuid) FILTER (WHERE dt.codigo_original IS NOT NULL)        AS corregidos,
			       COUNT(dt.uuid) FILTER (WHERE COALESCE(dt.codigo_producto,'') = '')  AS sin_codigo,
			       COUNT(dt.ean)                                                       AS con_ean,
			       COUNT(p.uuid)                                                       AS ean_catalogo,
			       COUNT(dt.cum)                                                       AS con_cum,
			       COUNT(dt.lote)                                                      AS con_lote,
			       COUNT(dt.fecha_vencimiento)                                         AS con_venc,
			       COUNT(dt.uuid) FILTER (WHERE dt.bonificacion)                       AS bonif,
			       COUNT(dt.uuid) FILTER (WHERE dt.precio_neto IS NOT NULL
			              AND abs(dt.precio_neto - dt.precio_unitario) > GREATEST(1, 0.02 * abs(dt.precio_unitario))) AS neto_distinto
			FROM f
			JOIN facturas_compra_detalles dt ON dt.factura_compra_uuid = f.uuid
			LEFT JOIN productos p ON p.codigo = dt.ean AND p.deleted_at IS NULL
			GROUP BY f.proveedor_nit
		)
		SELECT f.proveedor_nit,
		       (array_agg(f.proveedor_nombre ORDER BY f.fecha_emision DESC NULLS LAST))[1],
		       COUNT(*), COUNT(*) FILTER (WHERE f.con_xml), COUNT(*) FILTER (WHERE f.parser_version >= $1),
		       COALESCE(MAX(l.lineas),0), COALESCE(MAX(l.sin_par),0), COALESCE(MAX(l.corregidos),0),
		       COALESCE(MAX(l.sin_codigo),0), COALESCE(MAX(l.con_ean),0), COALESCE(MAX(l.ean_catalogo),0),
		       COALESCE(MAX(l.con_cum),0), COALESCE(MAX(l.con_lote),0), COALESCE(MAX(l.con_venc),0),
		       COALESCE(MAX(l.bonif),0), COALESCE(MAX(l.neto_distinto),0),
		       COALESCE(to_char(MAX(f.fecha_emision),'YYYY-MM-DD'),'')
		FROM f LEFT JOIN l ON l.proveedor_nit = f.proveedor_nit
		GROUP BY f.proveedor_nit
		ORDER BY COALESCE(MAX(l.lineas),0) DESC, f.proveedor_nit`, processor.ParserVersion)
	if err != nil {
		return rep, err
	}
	defer rows.Close()
	t := &rep.Totales
	t.ProveedorNombre = "Total"
	for rows.Next() {
		var c CalidadProveedor
		if err := rows.Scan(&c.ProveedorNIT, &c.ProveedorNombre, &c.Facturas, &c.ConXML, &c.Reprocesadas,
			&c.Lineas, &c.LineasSinPar, &c.CodigosCorregidos, &c.SinCodigo, &c.ConEAN, &c.EANEnCatalogo,
			&c.ConCUM, &c.ConLote, &c.ConVencimiento, &c.Bonificaciones, &c.PrecioNetoDistinto,
			&c.UltimaFactura); err != nil {
			return rep, err
		}
		c.ProveedorNombre = strings.TrimSpace(c.ProveedorNombre)
		rep.Proveedores = append(rep.Proveedores, c)
		t.Facturas += c.Facturas
		t.ConXML += c.ConXML
		t.Reprocesadas += c.Reprocesadas
		t.Lineas += c.Lineas
		t.LineasSinPar += c.LineasSinPar
		t.CodigosCorregidos += c.CodigosCorregidos
		t.SinCodigo += c.SinCodigo
		t.ConEAN += c.ConEAN
		t.EANEnCatalogo += c.EANEnCatalogo
		t.ConCUM += c.ConCUM
		t.ConLote += c.ConLote
		t.ConVencimiento += c.ConVencimiento
		t.Bonificaciones += c.Bonificaciones
		t.PrecioNetoDistinto += c.PrecioNetoDistinto
	}
	if err := rows.Err(); err != nil {
		return rep, err
	}
	_ = d.QueryRow(ctx, `SELECT COALESCE(SUM(octet_length(xml_gz)),0) FROM facturas_compra_xml`).Scan(&rep.XMLBytes)
	return rep, nil
}
