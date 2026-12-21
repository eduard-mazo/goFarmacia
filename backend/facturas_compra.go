package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// FacturaCompra represents an electronic purchase invoice received via Gmail (DIAN UBL 2.1).
type FacturaCompra struct {
	UUID            string                 `json:"UUID"`
	ProveedorUUID   *string                `json:"ProveedorUUID"`
	ProveedorNIT    string                 `json:"ProveedorNIT"`
	ProveedorNombre string                 `json:"ProveedorNombre"`
	ClienteNIT      string                 `json:"ClienteNIT"`
	ClienteNombre   string                 `json:"ClienteNombre"`
	NumeroFactura   string                 `json:"NumeroFactura"`
	CUFE            string                 `json:"CUFE"`
	FechaEmision    time.Time              `json:"FechaEmision" ts_type:"string"`
	Moneda          string                 `json:"Moneda"`
	Subtotal        float64                `json:"Subtotal"`
	IVA             float64                `json:"IVA"`
	Total           float64                `json:"Total"`
	Estado              string                 `json:"Estado"` // PENDIENTE | PROCESADA | IGNORADA
	TipoDocumento       string                 `json:"TipoDocumento"`   // 01=Factura 91=NotaCrédito 92=NotaDébito
	ReferenciaDocumento string                 `json:"ReferenciaDocumento"` // Para notas: número factura origen
	EmailMessageID      string                 `json:"EmailMessageID"`
	Detalles        []FacturaCompraDetalle `json:"Detalles"`

	// Parser v2 (vacíos en documentos aún no reprocesados).
	OrdenCompra          string `json:"OrdenCompra"`
	Remision             string `json:"Remision"`
	FechaVencimientoPago string `json:"FechaVencimientoPago"` // YYYY-MM-DD
	FormaPago            string `json:"FormaPago"`            // contado | credito
	ParserVersion        int    `json:"ParserVersion"`
	TieneXML             bool   `json:"TieneXML"`

	// XMLRaw is the original XML to archive with the document (not serialised).
	XMLRaw []byte `json:"-"`
}

// FacturaCompraDetalle represents one product line from a DIAN electronic invoice.
type FacturaCompraDetalle struct {
	UUID              string            `json:"UUID"`
	FacturaCompraUUID string            `json:"FacturaCompraUUID"`
	CodigoProducto    string            `json:"CodigoProducto"`
	Descripcion       string            `json:"Descripcion"`
	Cantidad          float64           `json:"Cantidad"`
	PrecioUnitario    float64           `json:"PrecioUnitario"`
	TotalLinea        float64           `json:"TotalLinea"`
	ImpuestoLinea     float64           `json:"ImpuestoLinea"`
	Propiedades       map[string]string `json:"Propiedades"`

	// Parser v2 (vacíos en líneas aún no reprocesadas).
	Linea             int     `json:"Linea"`
	CodigoOriginal    string  `json:"CodigoOriginal"`
	CodigoVendedor    string  `json:"CodigoVendedor"`
	CodigoEstandar    string  `json:"CodigoEstandar"`
	EsquemaEstandar   string  `json:"EsquemaEstandar"`
	EAN               string  `json:"EAN"`
	CUM               string  `json:"CUM"`
	RegistroSanitario string  `json:"RegistroSanitario"`
	Lote              string  `json:"Lote"`
	FechaVencimiento  string  `json:"FechaVencimiento"` // YYYY-MM-DD
	UnidadMedida      string  `json:"UnidadMedida"`
	Empaque           float64 `json:"Empaque"`
	PrecioNeto        float64 `json:"PrecioNeto"`
	DescuentoLinea    float64 `json:"DescuentoLinea"`
	Bonificacion      bool    `json:"Bonificacion"`
	PrecioReferencia  float64 `json:"PrecioReferencia"`
}

// FacturasCompraResponse is the paginated response returned to the frontend.
type FacturasCompraResponse struct {
	Records      []FacturaCompra `json:"Records"`
	TotalRecords int             `json:"TotalRecords"`
}

// ErrFacturaCompraDuplicada is returned by GuardarFacturaCompra when the
// document already exists (same CUFE, or — without CUFE — same email message,
// number, supplier and type). Happens when two runs race on the same message.
var ErrFacturaCompraDuplicada = errors.New("factura de compra duplicada")

// bareMessageID strips the provider prefix ("gmail:", "outlook:") so rows
// stored before the prefix existed are matched too.
func bareMessageID(id string) string {
	if i := strings.IndexByte(id, ':'); i >= 0 {
		return id[i+1:]
	}
	return id
}

// ExisteFacturaCompraConDetalle reports whether a document already exists and,
// if so, which row matched. Deduplication:
//  1. CUFE (DIAN cryptographic hash — unique per document) when present.
//  2. Without CUFE: the same email message (either ID format) AND the same
//     number, supplier and document type. Matching on the message alone would
//     hide the second document of a ZIP that holds several.
func (d *Db) ExisteFacturaCompraConDetalle(emailMessageID, cufe, numero, proveedorNIT, tipoDoc string) (bool, string, error) {
	uuid, reason, err := d.BuscarFacturaCompraExistente(emailMessageID, cufe, numero, proveedorNIT, tipoDoc)
	return uuid != "", reason, err
}

// BuscarFacturaCompraExistente is ExisteFacturaCompraConDetalle returning the
// UUID of the matching row ("" when the document is new).
func (d *Db) BuscarFacturaCompraExistente(emailMessageID, cufe, numero, proveedorNIT, tipoDoc string) (string, string, error) {
	ctx := context.Background()
	cufe = strings.TrimSpace(cufe)
	if tipoDoc == "" {
		tipoDoc = "01"
	}
	var matchedUUID, matchedNumero, matchedCUFE, matchedMsgID, matchedTipo string
	err := d.QueryRow(ctx,
		`SELECT uuid::text,
		        numero_factura,
		        COALESCE(cufe,''),
		        COALESCE(email_message_id,''),
		        COALESCE(tipo_documento,'01')
		 FROM facturas_compra
		 WHERE ($2 <> '' AND cufe = $2)
		    -- Same email, number, supplier and type is the same document even
		    -- when its stored CUFE differs (an earlier parser read another one).
		    OR (email_message_id IN ($1, $6)
		        AND numero_factura = $3 AND proveedor_nit = $4
		        AND COALESCE(tipo_documento,'01') = $5)
		 ORDER BY CASE WHEN $2 <> '' AND cufe = $2 THEN 0 ELSE 1 END
		 LIMIT 1`,
		emailMessageID, cufe, numero, proveedorNIT, tipoDoc, bareMessageID(emailMessageID),
	).Scan(&matchedUUID, &matchedNumero, &matchedCUFE, &matchedMsgID, &matchedTipo)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	reason := fmt.Sprintf("ya existe %s[%s] cufe=%.16s… msg=%.16s…",
		matchedNumero, matchedTipo, matchedCUFE, matchedMsgID)
	return matchedUUID, reason, nil
}

// GuardarFacturaCompra inserts a purchase invoice and all its line items in one
// transaction. A missing CUFE is stored as NULL (the partial unique index
// facturas_compra_sin_cufe_unique covers those rows). Returns
// ErrFacturaCompraDuplicada if the document already exists.
func (d *Db) GuardarFacturaCompra(f FacturaCompra) error {
	ctx := context.Background()
	tx, err := d.BeginTx(ctx)
	if err != nil {
		return fmt.Errorf("error iniciando transacción: %w", err)
	}
	defer tx.Rollback()

	var cufe any
	if c := strings.TrimSpace(f.CUFE); c != "" {
		cufe = c
	}

	tipoDoc := f.TipoDocumento
	if tipoDoc == "" {
		tipoDoc = "01"
	}
	parserVersion := f.ParserVersion
	if parserVersion == 0 {
		parserVersion = 1
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO facturas_compra
			(uuid, proveedor_nit, proveedor_nombre, cliente_nit, cliente_nombre,
			 numero_factura, cufe, fecha_emision, moneda, subtotal, iva, total,
			 estado, tipo_documento, referencia_documento, email_message_id,
			 orden_compra, remision, fecha_vencimiento_pago, forma_pago, parser_version)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,
		        NULLIF($17,''), NULLIF($18,''), NULLIF($19,'')::date, NULLIF($20,''), $21)
		ON CONFLICT DO NOTHING`,
		f.UUID, f.ProveedorNIT, f.ProveedorNombre, f.ClienteNIT, f.ClienteNombre,
		f.NumeroFactura, cufe, f.FechaEmision, f.Moneda,
		f.Subtotal, f.IVA, f.Total, f.Estado,
		tipoDoc, f.ReferenciaDocumento, f.EmailMessageID,
		f.OrdenCompra, f.Remision, f.FechaVencimientoPago, f.FormaPago, parserVersion,
	)
	if err != nil {
		return fmt.Errorf("error insertando factura_compra: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrFacturaCompraDuplicada
	}

	for _, det := range f.Detalles {
		props, _ := json.Marshal(det.Propiedades)
		_, err = tx.ExecContext(ctx, `
			INSERT INTO facturas_compra_detalles
				(uuid, factura_compra_uuid, codigo_producto, descripcion,
				 cantidad, precio_unitario, total_linea, impuesto_linea, propiedades,
				 linea, codigo_vendedor, codigo_estandar, esquema_estandar, ean, cum,
				 registro_sanitario, lote, fecha_vencimiento, unidad_medida, empaque,
				 precio_neto, descuento_linea, bonificacion, precio_referencia)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,
			        NULLIF($10,0), NULLIF($11,''), NULLIF($12,''), NULLIF($13,''), NULLIF($14,''), NULLIF($15,''),
			        NULLIF($16,''), NULLIF($17,''), NULLIF($18,'')::date, NULLIF($19,''), NULLIF($20::numeric,0),
			        CASE WHEN $10 > 0 AND $5::numeric > 0 THEN $21::numeric END, $22, $23, NULLIF($24::numeric,0))`,
			det.UUID, f.UUID, det.CodigoProducto, det.Descripcion,
			det.Cantidad, det.PrecioUnitario, det.TotalLinea, det.ImpuestoLinea,
			string(props),
			det.Linea, det.CodigoVendedor, det.CodigoEstandar, det.EsquemaEstandar, det.EAN, det.CUM,
			det.RegistroSanitario, det.Lote, det.FechaVencimiento, det.UnidadMedida, det.Empaque,
			det.PrecioNeto, det.DescuentoLinea, det.Bonificacion, det.PrecioReferencia,
		)
		if err != nil {
			return fmt.Errorf("error insertando detalle '%s': %w", det.Descripcion, err)
		}
	}

	if len(f.XMLRaw) > 0 {
		if err := guardarXMLFacturaTx(ctx, tx, f.UUID, f.XMLRaw, "sync"); err != nil {
			return fmt.Errorf("error archivando XML de %s: %w", f.NumeroFactura, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	// Link its lines to catalog products (exact data only; never fails the import).
	d.autoVincularFactura(f.UUID)
	return nil
}

// validFacturaCompraSort maps frontend column IDs to safe SQL column names.
var validFacturaCompraSort = map[string]string{
	"NumeroFactura":   "numero_factura",
	"FechaEmision":    "fecha_emision",
	"ProveedorNombre": "proveedor_nombre",
	"Total":           "total",
	"Estado":          "estado",
}

// ObtenerFacturasCompraPaginado returns a paginated list of purchase invoices.
func (d *Db) ObtenerFacturasCompraPaginado(page, pageSize int, busqueda, sortField, sortDir string) (FacturasCompraResponse, error) {
	ctx := context.Background()
	offset := (page - 1) * pageSize

	args := []interface{}{}
	whereClause := ""
	argIdx := 1

	if q := strings.TrimSpace(busqueda); q != "" {
		like := "%" + q + "%"
		whereClause = fmt.Sprintf(
			`WHERE (proveedor_nombre ILIKE $%d OR proveedor_nit ILIKE $%d OR numero_factura ILIKE $%d)`,
			argIdx, argIdx+1, argIdx+2,
		)
		args = append(args, like, like, like)
		argIdx += 3
	}

	// Build ORDER BY — validate to prevent SQL injection
	col, ok := validFacturaCompraSort[sortField]
	if !ok {
		col = "fecha_emision"
	}
	dir := "DESC"
	if strings.ToLower(sortDir) == "asc" {
		dir = "ASC"
	}
	orderClause := fmt.Sprintf("ORDER BY %s %s", col, dir)

	var total int
	if err := d.QueryRow(ctx, "SELECT COUNT(*) FROM facturas_compra "+whereClause, args...).Scan(&total); err != nil {
		return FacturasCompraResponse{}, err
	}

	args = append(args, pageSize, offset)
	query := fmt.Sprintf(`
		SELECT uuid, proveedor_nit, proveedor_nombre, cliente_nit, cliente_nombre,
		       numero_factura, COALESCE(cufe,''), fecha_emision, moneda,
		       subtotal, iva, total, estado,
		       COALESCE(tipo_documento,'01'), COALESCE(referencia_documento,''),
		       COALESCE(email_message_id,'')
		FROM facturas_compra %s
		%s
		LIMIT $%d OFFSET $%d`, whereClause, orderClause, argIdx, argIdx+1)

	rows, err := d.Query(ctx, query, args...)
	if err != nil {
		return FacturasCompraResponse{}, err
	}
	defer rows.Close()

	var records []FacturaCompra
	for rows.Next() {
		var f FacturaCompra
		if err := rows.Scan(
			&f.UUID, &f.ProveedorNIT, &f.ProveedorNombre,
			&f.ClienteNIT, &f.ClienteNombre, &f.NumeroFactura, &f.CUFE,
			&f.FechaEmision, &f.Moneda, &f.Subtotal, &f.IVA, &f.Total,
			&f.Estado, &f.TipoDocumento, &f.ReferenciaDocumento,
			&f.EmailMessageID,
		); err != nil {
			return FacturasCompraResponse{}, err
		}
		records = append(records, f)
	}
	if records == nil {
		records = []FacturaCompra{}
	}
	return FacturasCompraResponse{Records: records, TotalRecords: total}, nil
}

// ObtenerDetalleFacturaCompra returns one purchase invoice with all its line items.
func (d *Db) ObtenerDetalleFacturaCompra(uuid string) (FacturaCompra, error) {
	ctx := context.Background()
	var f FacturaCompra
	err := d.QueryRow(ctx, `
		SELECT uuid, proveedor_nit, proveedor_nombre, cliente_nit, cliente_nombre,
		       numero_factura, COALESCE(cufe,''), fecha_emision, moneda,
		       subtotal, iva, total, estado,
		       COALESCE(tipo_documento,'01'), COALESCE(referencia_documento,''),
		       COALESCE(email_message_id,''),
		       COALESCE(orden_compra,''), COALESCE(remision,''),
		       COALESCE(to_char(fecha_vencimiento_pago,'YYYY-MM-DD'),''), COALESCE(forma_pago,''),
		       parser_version,
		       EXISTS (SELECT 1 FROM facturas_compra_xml x WHERE x.factura_compra_uuid = facturas_compra.uuid)
		FROM facturas_compra WHERE uuid = $1`, uuid,
	).Scan(
		&f.UUID, &f.ProveedorNIT, &f.ProveedorNombre,
		&f.ClienteNIT, &f.ClienteNombre, &f.NumeroFactura, &f.CUFE,
		&f.FechaEmision, &f.Moneda, &f.Subtotal, &f.IVA, &f.Total,
		&f.Estado, &f.TipoDocumento, &f.ReferenciaDocumento,
		&f.EmailMessageID,
		&f.OrdenCompra, &f.Remision, &f.FechaVencimientoPago, &f.FormaPago,
		&f.ParserVersion, &f.TieneXML,
	)
	if err != nil {
		return FacturaCompra{}, err
	}

	rows, err := d.Query(ctx, `
		SELECT uuid, COALESCE(codigo_producto,''), descripcion,
		       cantidad, precio_unitario, total_linea, impuesto_linea,
		       COALESCE(propiedades::text,'{}'),
		       COALESCE(linea,0), COALESCE(codigo_original,''), COALESCE(codigo_vendedor,''),
		       COALESCE(codigo_estandar,''), COALESCE(esquema_estandar,''), COALESCE(ean,''),
		       COALESCE(cum,''), COALESCE(registro_sanitario,''), COALESCE(lote,''),
		       COALESCE(to_char(fecha_vencimiento,'YYYY-MM-DD'),''), COALESCE(unidad_medida,''),
		       COALESCE(empaque,0), COALESCE(precio_neto,0), COALESCE(descuento_linea,0),
		       bonificacion, COALESCE(precio_referencia,0)
		FROM facturas_compra_detalles
		WHERE factura_compra_uuid = $1
		ORDER BY linea NULLS LAST, created_at, uuid`, uuid)
	if err != nil {
		return f, err
	}
	defer rows.Close()

	for rows.Next() {
		var det FacturaCompraDetalle
		var propsJSON string
		det.FacturaCompraUUID = uuid
		if err := rows.Scan(
			&det.UUID, &det.CodigoProducto, &det.Descripcion,
			&det.Cantidad, &det.PrecioUnitario, &det.TotalLinea,
			&det.ImpuestoLinea, &propsJSON,
			&det.Linea, &det.CodigoOriginal, &det.CodigoVendedor,
			&det.CodigoEstandar, &det.EsquemaEstandar, &det.EAN,
			&det.CUM, &det.RegistroSanitario, &det.Lote,
			&det.FechaVencimiento, &det.UnidadMedida,
			&det.Empaque, &det.PrecioNeto, &det.DescuentoLinea,
			&det.Bonificacion, &det.PrecioReferencia,
		); err != nil {
			return f, err
		}
		_ = json.Unmarshal([]byte(propsJSON), &det.Propiedades)
		f.Detalles = append(f.Detalles, det)
	}
	if err := rows.Err(); err != nil {
		return f, err
	}
	if f.Detalles == nil {
		f.Detalles = []FacturaCompraDetalle{}
	}
	return f, nil
}

// ActualizarEstadoFacturaCompra updates the estado field of a purchase invoice.
func (d *Db) ActualizarEstadoFacturaCompra(uuid, estado string) error {
	_, err := d.Exec(context.Background(),
		`UPDATE facturas_compra SET estado = $1, updated_at = NOW() WHERE uuid = $2`,
		estado, uuid,
	)
	return err
}
