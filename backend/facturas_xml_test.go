package backend

import (
	"strings"
	"testing"
	"time"

	"goFarmacia/internal/processor"

	"github.com/google/uuid"
)

func TestEmparejarLineas(t *testing.T) {
	xml := []processor.ParsedProduct{
		{CodeV1: "0", Quantity: 2, UnitPrice: 1000, Total: 2000},    // 0
		{CodeV1: "0", Quantity: 1, UnitPrice: 500, Total: 500},      // 1
		{CodeV1: "A1", Quantity: 1, UnitPrice: 0, Total: 0},         // 2 bonificación
		{CodeV1: "A1", Quantity: 3, UnitPrice: 100.004, Total: 300}, // 3
		{CodeV1: "B2", Quantity: 1.5, UnitPrice: 10, Total: 15},     // 4 (no stored line)
		{CodeV1: "C3", Quantity: 1, UnitPrice: 99.99, Total: 99.99}, // 5
	}
	guardadas := []lineaGuardada{
		{UUID: "g0", CodigoV1: "A1", Cantidad: 3, Precio: 100, Total: 300}, // price rounded to cents
		{UUID: "g1", CodigoV1: "0", Cantidad: 1, Precio: 500, Total: 500},
		{UUID: "g2", CodigoV1: "0", Cantidad: 2, Precio: 1000, Total: 2000},
		{UUID: "g3", CodigoV1: "A1", Cantidad: 1, Precio: 0, Total: 0},
		{UUID: "g4", CodigoV1: "ZZ", Cantidad: 7, Precio: 1, Total: 7}, // nothing in the XML
		{UUID: "g5", CodigoV1: "C3-old", Cantidad: 1, Precio: 99.99, Total: 99.99},
	}
	got := emparejarLineas(guardadas, xml)
	want := map[int]int{0: 3, 1: 1, 2: 0, 3: 2, 5: 5}
	if len(got) != len(want) {
		t.Fatalf("pares = %v, want %v", got, want)
	}
	for i, j := range want {
		if got[i] != j {
			t.Errorf("guardada %d → %d, want %d (pares %v)", i, got[i], j, got)
		}
	}
}

func TestEmparejarLineasRepetidas(t *testing.T) {
	// Two identical lines (same product twice) pair one-to-one, in order.
	xml := []processor.ParsedProduct{
		{CodeV1: "X", Quantity: 1, UnitPrice: 10, Total: 10, Lote: "L1"},
		{CodeV1: "X", Quantity: 1, UnitPrice: 10, Total: 10, Lote: "L2"},
	}
	g := []lineaGuardada{
		{UUID: "a", CodigoV1: "X", Cantidad: 1, Precio: 10, Total: 10},
		{UUID: "b", CodigoV1: "X", Cantidad: 1, Precio: 10, Total: 10},
	}
	got := emparejarLineas(g, xml)
	if len(got) != 2 || got[0] == got[1] {
		t.Fatalf("pares = %v", got)
	}
}

func TestGzipRoundTrip(t *testing.T) {
	in := []byte(strings.Repeat("<cbc:ID>123</cbc:ID>", 1000))
	gz, err := gzipBytes(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(gz) >= len(in) {
		t.Errorf("gzip no comprime: %d → %d", len(in), len(gz))
	}
	out, err := gunzipBytes(gz)
	if err != nil || string(out) != string(in) {
		t.Fatalf("round trip: %v", err)
	}
}

// v2TestXML has 3 lines: a placeholder standard code "0" with a seller code,
// a free line, and an EAN in a property.
const v2TestXML = `<?xml version="1.0" encoding="UTF-8"?>
<Invoice xmlns="urn:oasis:names:specification:ubl:schema:xsd:Invoice-2"
  xmlns:cac="urn:oasis:names:specification:ubl:schema:xsd:CommonAggregateComponents-2"
  xmlns:cbc="urn:oasis:names:specification:ubl:schema:xsd:CommonBasicComponents-2">
  <cbc:ID>FV-XML-1</cbc:ID><cbc:UUID>CUFE_PLACEHOLDER</cbc:UUID>
  <cbc:IssueDate>2026-11-15</cbc:IssueDate><cbc:DueDate>2026-12-15</cbc:DueDate>
  <cbc:DocumentCurrencyCode>COP</cbc:DocumentCurrencyCode>
  <cac:OrderReference><cbc:ID>PED-9</cbc:ID></cac:OrderReference>
  <cac:AccountingSupplierParty><cac:Party><cac:PartyTaxScheme>
    <cbc:RegistrationName>PROV XML</cbc:RegistrationName><cbc:CompanyID>NIT_PLACEHOLDER</cbc:CompanyID>
  </cac:PartyTaxScheme></cac:Party></cac:AccountingSupplierParty>
  <cac:PaymentMeans><cbc:ID>1</cbc:ID></cac:PaymentMeans>
  <cac:LegalMonetaryTotal><cbc:PayableAmount>3500</cbc:PayableAmount></cac:LegalMonetaryTotal>
  <cac:InvoiceLine><cbc:ID>1</cbc:ID>
    <cbc:InvoicedQuantity unitCode="94">2</cbc:InvoicedQuantity>
    <cbc:LineExtensionAmount>1800</cbc:LineExtensionAmount>
    <cac:AllowanceCharge><cbc:ChargeIndicator>false</cbc:ChargeIndicator><cbc:Amount>200</cbc:Amount></cac:AllowanceCharge>
    <cac:Item><cbc:Description>PRODUCTO UNO X 10</cbc:Description>
      <cac:SellersItemIdentification><cbc:ID>S-001</cbc:ID></cac:SellersItemIdentification>
      <cac:StandardItemIdentification><cbc:ID schemeID="999">0</cbc:ID></cac:StandardItemIdentification>
      <cac:AdditionalItemProperty><cbc:Name>Lote</cbc:Name><cbc:Value>L77</cbc:Value></cac:AdditionalItemProperty>
      <cac:AdditionalItemProperty><cbc:Name>Vlote</cbc:Name><cbc:Value>Oct  1 2027 12:00AM</cbc:Value></cac:AdditionalItemProperty>
    </cac:Item>
    <cac:Price><cbc:PriceAmount>1000</cbc:PriceAmount></cac:Price>
  </cac:InvoiceLine>
  <cac:InvoiceLine><cbc:ID>2</cbc:ID>
    <cbc:InvoicedQuantity unitCode="94">1</cbc:InvoicedQuantity>
    <cbc:LineExtensionAmount>0</cbc:LineExtensionAmount>
    <cbc:FreeOfChargeIndicator>true</cbc:FreeOfChargeIndicator>
    <cac:Item><cbc:Description>PRODUCTO UNO X 10</cbc:Description>
      <cac:SellersItemIdentification><cbc:ID>S-001</cbc:ID></cac:SellersItemIdentification>
    </cac:Item>
    <cac:Price><cbc:PriceAmount>0</cbc:PriceAmount></cac:Price>
  </cac:InvoiceLine>
  <cac:InvoiceLine><cbc:ID>3</cbc:ID>
    <cbc:InvoicedQuantity unitCode="EA">1</cbc:InvoicedQuantity>
    <cbc:LineExtensionAmount>1700</cbc:LineExtensionAmount>
    <cac:Item><cbc:Description>PRODUCTO DOS</cbc:Description>
      <cac:SellersItemIdentification><cbc:ID>S-002</cbc:ID></cac:SellersItemIdentification>
      <cac:AdditionalItemProperty><cbc:Name>Alterno</cbc:Name><cbc:Value>7702057801731</cbc:Value></cac:AdditionalItemProperty>
      <cac:AdditionalItemProperty><cbc:Name>CodigoCum</cbc:Name><cbc:Value>000123-01</cbc:Value></cac:AdditionalItemProperty>
    </cac:Item>
    <cac:Price><cbc:PriceAmount>1700</cbc:PriceAmount></cac:Price>
  </cac:InvoiceLine>
</Invoice>`

func testXML(nit, cufe string) []byte {
	return []byte(strings.NewReplacer("NIT_PLACEHOLDER", nit, "CUFE_PLACEHOLDER", cufe).Replace(v2TestXML))
}

// A document imported by parser v1 (no XML archived), then given its XML and
// reprocessed: v2 fields filled, v1 values untouched, codes corrected.
func TestIntegrationReprocesarFacturaV1(t *testing.T) {
	d := integrationDB(t)
	nit := "ITX" + uuid.NewString()[:8]
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM facturas_compra WHERE proveedor_nit = $1`, nit) })

	raw := testXML(nit, "cufe-"+uuid.NewString())
	products, err := processor.ParseDocumentXMLBytes(raw)
	if err != nil || len(products) != 3 {
		t.Fatalf("parse: %v (%d líneas)", err, len(products))
	}

	// Simulate the v1 import: v1 codes, no v2 fields, parser_version 1,
	// lines stored in an order unrelated to the XML.
	f := FacturaCompra{UUID: uuid.NewString(), ProveedorNIT: nit, ProveedorNombre: "PROV XML",
		NumeroFactura: "FV-XML-1", CUFE: products[0].DocumentUUID, FechaEmision: time.Now(), Moneda: "COP",
		Estado: "PROCESADA", TipoDocumento: "01", EmailMessageID: "gmail:" + uuid.NewString()}
	for _, i := range []int{2, 0, 1} {
		p := products[i]
		f.Detalles = append(f.Detalles, FacturaCompraDetalle{UUID: uuid.NewString(), CodigoProducto: p.CodeV1,
			Descripcion: "DESC ENRIQUECIDA " + p.Description, Cantidad: p.Quantity, PrecioUnitario: p.UnitPrice,
			TotalLinea: p.Total, Propiedades: p.Properties})
	}
	// An extra stored line the XML does not contain.
	f.Detalles = append(f.Detalles, FacturaCompraDetalle{UUID: uuid.NewString(), CodigoProducto: "MANUAL",
		Descripcion: "línea manual", Cantidad: 9, PrecioUnitario: 1, TotalLinea: 9})
	if err := d.GuardarFacturaCompra(f); err != nil {
		t.Fatal(err)
	}

	stored, rep, err := d.AdjuntarXMLFactura(f.UUID, raw, "backfill")
	if err != nil || !stored || rep == nil {
		t.Fatalf("adjuntar: stored=%v rep=%v err=%v", stored, rep, err)
	}
	if rep.Lineas != 4 || rep.Emparejadas != 3 || rep.SinPar != 1 || rep.XMLSinPar != 0 || rep.CodigosCorregid != 1 {
		t.Errorf("resultado reproceso: %+v", *rep)
	}

	got, err := d.ObtenerDetalleFacturaCompra(f.UUID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Estado != "PROCESADA" || got.ParserVersion != processor.ParserVersion || !got.TieneXML {
		t.Errorf("cabecera: estado=%s version=%d xml=%v", got.Estado, got.ParserVersion, got.TieneXML)
	}
	if got.OrdenCompra != "PED-9" || got.FechaVencimientoPago != "2026-12-15" || got.FormaPago != "contado" {
		t.Errorf("cabecera v2: %q %q %q", got.OrdenCompra, got.FechaVencimientoPago, got.FormaPago)
	}
	if len(got.Detalles) != 4 {
		t.Fatalf("detalles: %d", len(got.Detalles))
	}
	l1, l2, l3, manual := got.Detalles[0], got.Detalles[1], got.Detalles[2], got.Detalles[3]
	if l1.Linea != 1 || l2.Linea != 2 || l3.Linea != 3 || manual.Linea != 0 {
		t.Errorf("orden por línea: %d %d %d %d", l1.Linea, l2.Linea, l3.Linea, manual.Linea)
	}
	if l1.CodigoProducto != "S-001" || l1.CodigoOriginal != "0" || l1.CodigoVendedor != "S-001" {
		t.Errorf("línea 1 código: %+v", l1)
	}
	if l1.Lote != "L77" || l1.FechaVencimiento != "2027-10-01" || l1.PrecioNeto != 900 || l1.DescuentoLinea != 200 || l1.UnidadMedida != "94" {
		t.Errorf("línea 1 v2: %+v", l1)
	}
	if !strings.HasPrefix(l1.Descripcion, "DESC ENRIQUECIDA") || l1.PrecioUnitario != 1000 || l1.TotalLinea != 1800 || l1.Cantidad != 2 {
		t.Errorf("línea 1 valores v1 modificados: %+v", l1)
	}
	if !l2.Bonificacion || l2.CodigoOriginal != "" {
		t.Errorf("línea 2 bonificación: %+v", l2)
	}
	if l3.EAN != "7702057801731" || l3.CUM != "000123-01" || l3.CodigoProducto != "S-002" {
		t.Errorf("línea 3 EAN/CUM: %+v", l3)
	}
	if manual.CodigoProducto != "MANUAL" || manual.CodigoOriginal != "" {
		t.Errorf("línea sin par modificada: %+v", manual)
	}

	// Idempotent: a second pass changes nothing and keeps codigo_original.
	again, err := d.ReprocesarFacturaCompra(f.UUID)
	if err != nil || again.Emparejadas != 3 || again.CodigosCorregid != 0 {
		t.Errorf("segundo reproceso: %+v %v", again, err)
	}
	got2, _ := d.ObtenerDetalleFacturaCompra(f.UUID)
	if got2.Detalles[0].CodigoOriginal != "0" {
		t.Errorf("codigo_original perdido: %+v", got2.Detalles[0])
	}

	// The XML is archived once.
	if stored, _, err := d.AdjuntarXMLFactura(f.UUID, raw, "backfill"); err != nil || stored {
		t.Errorf("segundo archivo: stored=%v err=%v", stored, err)
	}
	back, err := d.ObtenerXMLFactura(f.UUID)
	if err != nil || string(back) != string(raw) {
		t.Errorf("XML archivado distinto: %v", err)
	}

	rep2, err := d.ReporteCalidadFacturasXML()
	if err != nil {
		t.Fatal(err)
	}
	var fila *CalidadProveedor
	for i := range rep2.Proveedores {
		if rep2.Proveedores[i].ProveedorNIT == nit {
			fila = &rep2.Proveedores[i]
		}
	}
	if fila == nil || fila.Facturas != 1 || fila.ConXML != 1 || fila.Reprocesadas != 1 || fila.Lineas != 4 ||
		fila.LineasSinPar != 1 || fila.CodigosCorregidos != 1 || fila.ConEAN != 1 || fila.ConCUM != 1 ||
		fila.ConLote != 1 || fila.Bonificaciones != 1 || fila.PrecioNetoDistinto != 1 {
		t.Errorf("reporte: %+v", fila)
	}
}

// A new document imported by the sync with parser v2 stores its XML and all
// v2 fields directly.
func TestIntegrationGuardarFacturaV2(t *testing.T) {
	d := integrationDB(t)
	nit := "ITY" + uuid.NewString()[:8]
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM facturas_compra WHERE proveedor_nit = $1`, nit) })

	raw := testXML(nit, "cufe-"+uuid.NewString())
	products, err := processor.ParseDocumentXMLBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	f := facturaDesdeProductos(products, "gmail:"+uuid.NewString(), raw)
	if err := d.GuardarFacturaCompra(f); err != nil {
		t.Fatal(err)
	}
	got, err := d.ObtenerDetalleFacturaCompra(f.UUID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.TieneXML || got.ParserVersion != processor.ParserVersion || got.OrdenCompra != "PED-9" {
		t.Errorf("cabecera: %+v", got)
	}
	if len(got.Detalles) != 3 || got.Detalles[0].CodigoProducto != "S-001" || got.Detalles[0].CodigoOriginal != "" ||
		got.Detalles[0].PrecioNeto != 900 || !got.Detalles[1].Bonificacion || got.Detalles[1].PrecioNeto != 0 ||
		got.Detalles[2].EAN != "7702057801731" {
		t.Errorf("detalles: %+v", got.Detalles)
	}
	// Nothing left for the recovery job.
	res, err := d.ReprocesarFacturaCompra(f.UUID)
	if err != nil || res.Emparejadas != 3 || res.CodigosCorregid != 0 {
		t.Errorf("reproceso de un documento v2: %+v %v", res, err)
	}
}
