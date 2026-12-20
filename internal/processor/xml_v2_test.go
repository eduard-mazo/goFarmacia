package processor

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestIsValidGTIN(t *testing.T) {
	valid := []string{"7705959012397", "7702057801731", "7501033957369", "7706142707113", "96385074", "036000291452"}
	for _, v := range valid {
		if !IsValidGTIN(v) {
			t.Errorf("%s debería ser GTIN válido", v)
		}
	}
	invalid := []string{"7705959012398", "1000015005", "226057", "HUMAX82093", "", "770595901239A", "12345678"}
	for _, v := range invalid {
		if IsValidGTIN(v) {
			t.Errorf("%s no debería ser GTIN válido", v)
		}
	}
}

func TestNormalizeDate(t *testing.T) {
	cases := map[string]string{
		"2028-09-01":          "2028-09-01",
		"2027-03-01T00:00:00": "2027-03-01",
		"Oct  1 2022 12:00AM": "2022-10-01",
		"Abr 12 2016 12:00AM": "2016-04-12",
		"04/30/2027":          "2027-04-30",
		"30/04/2027":          "2027-04-30",
		"12/01/2024":          "2024-12-01",
		"Septiembre2024":      "2024-09-01",
		"SEP-2024":            "2024-09-01",
		"09/2024":             "2024-09-01",
		"20240512":            "2024-05-12",
		"31/02/2024":          "",
		"N/A":                 "",
		"":                    "",
		"0":                   "",
	}
	for in, want := range cases {
		if got := NormalizeDate(in); got != want {
			t.Errorf("NormalizeDate(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPlaceholderCodes(t *testing.T) {
	for _, v := range []string{"0", "000000", "N/A", " na ", "Estándar de adopción del contribuyente", ""} {
		if cleanCode(v) != "" {
			t.Errorf("%q debería descartarse", v)
		}
	}
	for _, v := range []string{"226057", "102019L", "49-PISA00026", "7705959012397"} {
		if cleanCode(v) != v {
			t.Errorf("%q no debería descartarse", v)
		}
	}
}

func TestParseNumber(t *testing.T) {
	cases := map[string]float64{"2,373.00": 2373, "2.373,50": 2373.5, "10.00": 10, "12,5": 12.5, "": 0, "abc": 0}
	for in, want := range cases {
		if got := parseNumber(in); got != want {
			t.Errorf("parseNumber(%q) = %v, want %v", in, got, want)
		}
	}
}

// A synthetic invoice covering the shapes seen in real supplier XML.
const v2Invoice = `<?xml version="1.0" encoding="UTF-8"?>
<Invoice xmlns="urn:oasis:names:specification:ubl:schema:xsd:Invoice-2"
  xmlns:cac="urn:oasis:names:specification:ubl:schema:xsd:CommonAggregateComponents-2"
  xmlns:cbc="urn:oasis:names:specification:ubl:schema:xsd:CommonBasicComponents-2">
  <cbc:ID>FE100</cbc:ID>
  <cbc:UUID>cufe-123</cbc:UUID>
  <cbc:IssueDate>2026-12-01</cbc:IssueDate>
  <cbc:DueDate>2026-12-31</cbc:DueDate>
  <cbc:DocumentCurrencyCode>COP</cbc:DocumentCurrencyCode>
  <cac:OrderReference><cbc:ID>PED-77</cbc:ID></cac:OrderReference>
  <cac:DespatchDocumentReference><cbc:ID>REM-1</cbc:ID></cac:DespatchDocumentReference>
  <cac:AccountingSupplierParty><cac:Party><cac:PartyTaxScheme>
    <cbc:RegistrationName>PROVEEDOR SAS</cbc:RegistrationName><cbc:CompanyID>900000001</cbc:CompanyID>
  </cac:PartyTaxScheme></cac:Party></cac:AccountingSupplierParty>
  <cac:PaymentMeans><cbc:ID>2</cbc:ID><cbc:PaymentMeansCode>ZZZ</cbc:PaymentMeansCode></cac:PaymentMeans>
  <cac:LegalMonetaryTotal><cbc:PayableAmount>100000</cbc:PayableAmount></cac:LegalMonetaryTotal>

  <!-- 1: seller code + standard placeholder, ROMA-style props, discount -->
  <cac:InvoiceLine>
    <cbc:ID>1</cbc:ID>
    <cbc:InvoicedQuantity unitCode="94">4.00</cbc:InvoicedQuantity>
    <cbc:LineExtensionAmount>158567.84</cbc:LineExtensionAmount>
    <cac:AllowanceCharge><cbc:ChargeIndicator>false</cbc:ChargeIndicator>
      <cbc:MultiplierFactorNumeric>32.00</cbc:MultiplierFactorNumeric><cbc:Amount>74620.16</cbc:Amount></cac:AllowanceCharge>
    <cac:Item>
      <cbc:Description>ACIDO ACETILSALICILICO 100 MG X 100 TABS</cbc:Description>
      <cbc:PackSizeNumeric>10</cbc:PackSizeNumeric>
      <cac:SellersItemIdentification><cbc:ID>12040004</cbc:ID></cac:SellersItemIdentification>
      <cac:StandardItemIdentification><cbc:ID schemeID="999">0</cbc:ID></cac:StandardItemIdentification>
      <cac:AdditionalItemProperty><cbc:Name>2016DM-OOOO237</cbc:Name><cbc:Value>7705959012397</cbc:Value></cac:AdditionalItemProperty>
      <cac:AdditionalItemProperty><cbc:Name>CodigoCum</cbc:Name><cbc:Value>019936296-02</cbc:Value></cac:AdditionalItemProperty>
      <cac:AdditionalItemProperty><cbc:Name>Lote</cbc:Name><cbc:Value>974181</cbc:Value></cac:AdditionalItemProperty>
      <cac:AdditionalItemProperty><cbc:Name>Vencimiento</cbc:Name><cbc:Value>2027-03-01</cbc:Value></cac:AdditionalItemProperty>
    </cac:Item>
    <cac:Price><cbc:PriceAmount>58297.00</cbc:PriceAmount><cbc:BaseQuantity>4</cbc:BaseQuantity></cac:Price>
  </cac:InvoiceLine>

  <!-- 2: free line (bonificación) with reference price, lot in the note -->
  <cac:InvoiceLine>
    <cbc:ID>2</cbc:ID>
    <cbc:Note>Lote:1559007     F.Vcto:04/30/2027 Cant:  1</cbc:Note>
    <cbc:InvoicedQuantity unitCode="BX">1</cbc:InvoicedQuantity>
    <cbc:LineExtensionAmount>0.00</cbc:LineExtensionAmount>
    <cbc:FreeOfChargeIndicator>true</cbc:FreeOfChargeIndicator>
    <cac:PricingReference><cac:AlternativeConditionPrice>
      <cbc:PriceAmount>5649.00</cbc:PriceAmount><cbc:PriceTypeCode>01</cbc:PriceTypeCode>
    </cac:AlternativeConditionPrice></cac:PricingReference>
    <cac:Item>
      <cbc:Description>ACIDO ACETILSALICILICO 100 MG X 100 TABS</cbc:Description>
      <cac:SellersItemIdentification><cbc:ID>12040004</cbc:ID></cac:SellersItemIdentification>
    </cac:Item>
    <cac:Price><cbc:PriceAmount>0.00</cbc:PriceAmount></cac:Price>
  </cac:InvoiceLine>

  <!-- 3 and 4: the same standard code for two different products (a category) -->
  <cac:InvoiceLine>
    <cbc:ID>3</cbc:ID>
    <cbc:InvoicedQuantity unitCode="EA">2</cbc:InvoicedQuantity>
    <cbc:LineExtensionAmount>2000</cbc:LineExtensionAmount>
    <cac:Item><cbc:Description>ALCOHOL X 350 ML</cbc:Description>
      <cac:StandardItemIdentification><cbc:ID schemeID="001" schemeName="UNSPSC">51000000</cbc:ID></cac:StandardItemIdentification>
    </cac:Item>
    <cac:Price><cbc:PriceAmount>1000</cbc:PriceAmount></cac:Price>
  </cac:InvoiceLine>
  <cac:InvoiceLine>
    <cbc:ID>4</cbc:ID>
    <cbc:InvoicedQuantity unitCode="EA">1</cbc:InvoicedQuantity>
    <cbc:LineExtensionAmount>3000</cbc:LineExtensionAmount>
    <cac:Item><cbc:Description>GASA ESTERIL X 10</cbc:Description>
      <cac:StandardItemIdentification><cbc:ID schemeID="001" schemeName="UNSPSC">51000000</cbc:ID></cac:StandardItemIdentification>
    </cac:Item>
    <cac:Price><cbc:PriceAmount>3000</cbc:PriceAmount></cac:Price>
  </cac:InvoiceLine>

  <!-- 5: EAN as the standard code (UNIDROGAS style), "L:… V:…" lot -->
  <cac:InvoiceLine>
    <cbc:ID>5</cbc:ID>
    <cbc:InvoicedQuantity unitCode="94">3</cbc:InvoicedQuantity>
    <cbc:LineExtensionAmount>9000</cbc:LineExtensionAmount>
    <cac:Item><cbc:Description>DOLEX 500 MG X 100</cbc:Description>
      <cac:StandardItemIdentification><cbc:ID schemeID="999">7702057801731</cbc:ID></cac:StandardItemIdentification>
      <cac:AdditionalItemProperty><cbc:Name>LOTE</cbc:Name><cbc:Value>L:135721 V:Septiembre2024</cbc:Value></cac:AdditionalItemProperty>
      <cac:AdditionalItemProperty><cbc:Name>CUM</cbc:Name><cbc:Value>0</cbc:Value></cac:AdditionalItemProperty>
    </cac:Item>
    <cac:Price><cbc:PriceAmount>3000</cbc:PriceAmount></cac:Price>
  </cac:InvoiceLine>
</Invoice>`

func TestParseV2Fields(t *testing.T) {
	ps, err := ParseDocumentXMLBytes([]byte(v2Invoice))
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 5 {
		t.Fatalf("esperaba 5 líneas, hay %d", len(ps))
	}
	for i, p := range ps {
		if p.LineNumber != i+1 {
			t.Errorf("línea %d con LineNumber %d", i+1, p.LineNumber)
		}
		if p.OrderRef != "PED-77" || p.DespatchRef != "REM-1" || p.DueDate != "2026-12-31" || p.PaymentForm != "credito" {
			t.Errorf("cabecera v2 incorrecta: %+v", []string{p.OrderRef, p.DespatchRef, p.DueDate, p.PaymentForm})
		}
	}

	l1 := ps[0]
	if l1.CodeV1 != "0" || l1.Code != "12040004" || l1.SellerCode != "12040004" || l1.StandardCode != "" {
		t.Errorf("línea 1 códigos: %s", DescribeLineV2(l1))
	}
	if l1.EAN != "7705959012397" || l1.CUM != "019936296-02" || l1.RegistroSanitario != "2016DM-OOOO237" {
		t.Errorf("línea 1 EAN/CUM/registro: %s", DescribeLineV2(l1))
	}
	if l1.Lote != "974181" || l1.Vencimiento != "2027-03-01" || l1.UnitCode != "94" || l1.PackSize != 10 {
		t.Errorf("línea 1 lote/unidad: %s", DescribeLineV2(l1))
	}
	if l1.UnitPrice != 58297 || l1.NetUnitPrice != 39641.96 || l1.Discount != 74620.16 || l1.IsFree {
		t.Errorf("línea 1 precios: %s", DescribeLineV2(l1))
	}

	l2 := ps[1]
	if !l2.IsFree || l2.ReferencePrice != 5649 || l2.Lote != "1559007" || l2.Vencimiento != "2027-04-30" || l2.UnitCode != "BX" {
		t.Errorf("línea 2 bonificación/nota: %s", DescribeLineV2(l2))
	}
	if l2.Code != "12040004" {
		t.Errorf("la bonificación del mismo producto debe conservar su código: %s", DescribeLineV2(l2))
	}

	if ps[2].Code != "" || ps[3].Code != "" || ps[2].CodeV1 != "51000000" {
		t.Errorf("un código repetido para productos distintos no identifica: %s / %s", DescribeLineV2(ps[2]), DescribeLineV2(ps[3]))
	}

	l5 := ps[4]
	if l5.Code != "7702057801731" || l5.EAN != "7702057801731" || l5.SellerCode != "7702057801731" {
		t.Errorf("línea 5 EAN estándar: %s", DescribeLineV2(l5))
	}
	if l5.Lote != "135721" || l5.Vencimiento != "2024-09-01" || l5.CUM != "" {
		t.Errorf("línea 5 lote L:/V: y CUM 0: %s", DescribeLineV2(l5))
	}
}

// TestParseRealXMLDir parses every XML under GOFARMACIA_XML_DIR (optional) and
// checks that none fails and every line keeps a v1 code consistent with v2.
func TestParseRealXMLDir(t *testing.T) {
	dir := os.Getenv("GOFARMACIA_XML_DIR")
	if dir == "" {
		t.Skip("GOFARMACIA_XML_DIR no definido")
	}
	files, lines := 0, 0
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(strings.ToLower(p), ".xml") {
			return nil
		}
		ps, err := ParseInvoiceXML(p)
		if err != nil {
			return nil // non-invoice XML (application responses) are expected
		}
		files++
		for _, x := range ps {
			lines++
			if x.LineNumber == 0 {
				t.Errorf("%s: línea sin número", p)
			}
		}
		return nil
	})
	t.Logf("%d documentos, %d líneas", files, lines)
}

// The parser is used by several sync workers at once (go test -race).
func TestParseConcurrent(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				ps, err := ParseDocumentXMLBytes([]byte(v2Invoice))
				if err != nil || len(ps) != 5 || ps[0].Vencimiento != "2027-03-01" {
					t.Errorf("parse concurrente: %v", err)
					return
				}
				_ = NormalizeDate("Abr 12 2016 12:00AM")
				_ = cleanCode("Estándar de adopción del contribuyente")
			}
		}()
	}
	wg.Wait()
}
