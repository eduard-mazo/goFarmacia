// processor/xml_parser.go
package processor

import (
	"encoding/xml"
	"fmt"
	"os"
	"strings"
)

// ─── DIAN UBL 2.1 Document Types ─────────────────────────────────────────────
//
// 01 → Factura de Venta          → XML root <Invoice>
// 02 → Factura de Exportación    → XML root <Invoice>
// 91 → Nota Crédito              → XML root <CreditNote>
// 92 → Nota Débito               → XML root <DebitNote>
//
// Each document can arrive either as a direct XML or wrapped inside an
// <AttachedDocument> envelope where the actual document is CDATA-encoded
// inside Attachment/ExternalReference/Description.
//
// ParserVersion 2 keeps every value version 1 produced (Code, Quantity,
// UnitPrice, Total, TaxAmount, Description, Properties) bit-for-bit in the
// *V1 fields, and adds what v1 discarded: every item identification with its
// scheme, a validated EAN, CUM, sanitary registration, lot and expiry (also
// from line notes), unit of measure, pack size, net price after discounts,
// free-of-charge lines, and order / despatch / payment data from the header.
//
// New numeric fields are decoded as strings and converted leniently, so a
// malformed value in a field v1 never read cannot make the document fail.

// ParserVersion is stored in facturas_compra.parser_version.
const ParserVersion = 2

// ─── Shared sub-elements ─────────────────────────────────────────────────────

type Supplier struct {
	Party Party `xml:"Party"`
}

type Customer struct {
	Party Party `xml:"Party"`
}

type Party struct {
	PartyTaxScheme PartyTaxScheme `xml:"PartyTaxScheme"`
	PartyName      []PartyName    `xml:"PartyName"`
}

type PartyTaxScheme struct {
	RegistrationName string `xml:"RegistrationName"`
	CompanyID        string `xml:"CompanyID"`
}

type PartyName struct {
	Name string `xml:"Name"`
}

type TaxTotal struct {
	TaxAmount float64 `xml:"TaxAmount"`
}

type LegalMonetaryTotal struct {
	LineExtensionAmount float64 `xml:"LineExtensionAmount"`
	TaxExclusiveAmount  float64 `xml:"TaxExclusiveAmount"`
	TaxInclusiveAmount  float64 `xml:"TaxInclusiveAmount"`
	PayableAmount       float64 `xml:"PayableAmount"`
}

// Item contains product description, code, and extra properties (v1 view).
type Item struct {
	// Name is the standard UBL product name (cbc:Name).
	// Some suppliers populate this while others use Description for LOTE info.
	Name                       string                     `xml:"Name"`
	Description                string                     `xml:"Description"`
	StandardItemIdentification StandardItemIdentification `xml:"StandardItemIdentification"`
	SellersItemIdentification  SellersItemIdentification  `xml:"SellersItemIdentification"`
	AdditionalItemProperties   []AdditionalItemProperty   `xml:"AdditionalItemProperty"`
}

type StandardItemIdentification struct {
	ID string `xml:"ID"`
}

type SellersItemIdentification struct {
	ID string `xml:"ID"`
}

// ItemIdentification keeps the identifier and its scheme attributes.
type ItemIdentification struct {
	ID SchemedID `xml:"ID"`
}

type SchemedID struct {
	Value      string `xml:",chardata"`
	SchemeID   string `xml:"schemeID,attr"`
	SchemeName string `xml:"schemeName,attr"`
}

type AdditionalItemProperty struct {
	Name  string `xml:"Name"`
	Value string `xml:"Value"`
}

type Price struct {
	PriceAmount  float64 `xml:"PriceAmount"`
	BaseQuantity float64 `xml:"BaseQuantity"`
}

type AllowanceCharge struct {
	ChargeIndicator         string `xml:"ChargeIndicator"`
	AllowanceChargeReason   string `xml:"AllowanceChargeReason"`
	MultiplierFactorNumeric string `xml:"MultiplierFactorNumeric"`
	Amount                  string `xml:"Amount"`
}

type PricingReference struct {
	AlternativeConditionPrice []struct {
		PriceAmount   string `xml:"PriceAmount"`
		PriceTypeCode string `xml:"PriceTypeCode"`
	} `xml:"AlternativeConditionPrice"`
}

// DiscrepancyResponse links a credit/debit note to its original invoice.
type DiscrepancyResponse struct {
	ReferenceID  string `xml:"ReferenceID"`
	ResponseCode string `xml:"ResponseCode"`
	Description  string `xml:"Description"`
}

type DocumentReference struct {
	ID string `xml:"ID"`
}

type PaymentMeans struct {
	ID               string `xml:"ID"`
	PaymentMeansCode string `xml:"PaymentMeansCode"`
	PaymentDueDate   string `xml:"PaymentDueDate"`
}

// HeaderExtras holds the v2 header fields shared by every document type.
type HeaderExtras struct {
	DueDate                   string              `xml:"DueDate"`
	OrderReference            []DocumentReference `xml:"OrderReference"`
	DespatchDocumentReference []DocumentReference `xml:"DespatchDocumentReference"`
	PaymentMeans              []PaymentMeans      `xml:"PaymentMeans"`
}

// ─── v2 view (second, independent decoding pass) ────────────────────────────
//
// encoding/xml cannot map one element to two fields, so the v2 data is read in
// a separate pass over the same bytes. Lines are paired with the v1 lines by
// position (both passes see the same <…Line> elements in document order).

type itemV2 struct {
	StandardIDs     []ItemIdentification `xml:"StandardItemIdentification"`
	SellersIDs      []ItemIdentification `xml:"SellersItemIdentification"`
	AdditionalIDs   []ItemIdentification `xml:"AdditionalItemIdentification"`
	PackSizeNumeric string               `xml:"PackSizeNumeric"`
}

type quantityV2 struct {
	UnitCode string `xml:"unitCode,attr"`
}

type lineV2 struct {
	Notes                 []string          `xml:"Note"`
	InvoicedQuantity      quantityV2        `xml:"InvoicedQuantity"`
	CreditedQuantity      quantityV2        `xml:"CreditedQuantity"`
	DebitedQuantity       quantityV2        `xml:"DebitedQuantity"`
	FreeOfChargeIndicator string            `xml:"FreeOfChargeIndicator"`
	AllowanceCharges      []AllowanceCharge `xml:"AllowanceCharge"`
	PricingReference      PricingReference  `xml:"PricingReference"`
	Item                  itemV2            `xml:"Item"`
}

func (l lineV2) unitCode() string {
	for _, u := range []string{l.InvoicedQuantity.UnitCode, l.CreditedQuantity.UnitCode, l.DebitedQuantity.UnitCode} {
		if u = strings.TrimSpace(u); u != "" {
			return u
		}
	}
	return ""
}

// docV2 has no XMLName: it decodes whichever root element it is given.
type docV2 struct {
	HeaderExtras
	InvoiceLines    []lineV2 `xml:"InvoiceLine"`
	CreditNoteLines []lineV2 `xml:"CreditNoteLine"`
	DebitNoteLines  []lineV2 `xml:"DebitNoteLine"`
}

func (d docV2) lines() []lineV2 {
	switch {
	case len(d.InvoiceLines) > 0:
		return d.InvoiceLines
	case len(d.CreditNoteLines) > 0:
		return d.CreditNoteLines
	default:
		return d.DebitNoteLines
	}
}

// applyV2 decodes the v2 view of data and fills the v2 fields of products,
// which were built by the v1 builders from the same bytes.
func applyV2(products []ParsedProduct, data []byte) {
	var d docV2
	_ = xml.Unmarshal(data, &d) // partial results are fine: v2 fields are best effort
	orderRef, despatchRef, dueDate, payForm := headerExtras(d.HeaderExtras)
	lines := d.lines()
	for i := range products {
		p := &products[i]
		p.LineNumber = i + 1
		p.OrderRef, p.DespatchRef, p.DueDate, p.PaymentForm = orderRef, despatchRef, dueDate, payForm
		var l lineV2
		if i < len(lines) {
			l = lines[i]
		}
		enrichLineV2(p, l)
	}
	finalizeCodes(products)
}

// ─── Invoice (tipo 01, 02) ────────────────────────────────────────────────────

type Invoice struct {
	XMLName          xml.Name           `xml:"Invoice"`
	ID               string             `xml:"ID"`
	UUID             string             `xml:"UUID"`
	IssueDate        string             `xml:"IssueDate"`
	IssueTime        string             `xml:"IssueTime"`
	DocumentCurrency string             `xml:"DocumentCurrencyCode"`
	Supplier         Supplier           `xml:"AccountingSupplierParty"`
	Customer         Customer           `xml:"AccountingCustomerParty"`
	TaxTotal         []TaxTotal         `xml:"TaxTotal"`
	MonetaryTotal    LegalMonetaryTotal `xml:"LegalMonetaryTotal"`
	InvoiceLines     []InvoiceLine      `xml:"InvoiceLine"`
}

type InvoiceLine struct {
	ID                  float64    `xml:"ID"`
	Note                string     `xml:"Note"`
	InvoicedQuantity    float64    `xml:"InvoicedQuantity"`
	LineExtensionAmount float64    `xml:"LineExtensionAmount"`
	TaxTotal            []TaxTotal `xml:"TaxTotal"`
	Item                Item       `xml:"Item"`
	Price               Price      `xml:"Price"`
}

// ─── CreditNote (tipo 91) ─────────────────────────────────────────────────────

type CreditNote struct {
	XMLName             xml.Name            `xml:"CreditNote"`
	ID                  string              `xml:"ID"`
	UUID                string              `xml:"UUID"`
	IssueDate           string              `xml:"IssueDate"`
	IssueTime           string              `xml:"IssueTime"`
	DocumentCurrency    string              `xml:"DocumentCurrencyCode"`
	DiscrepancyResponse DiscrepancyResponse `xml:"DiscrepancyResponse"`
	Supplier            Supplier            `xml:"AccountingSupplierParty"`
	Customer            Customer            `xml:"AccountingCustomerParty"`
	TaxTotal            []TaxTotal          `xml:"TaxTotal"`
	MonetaryTotal       LegalMonetaryTotal  `xml:"LegalMonetaryTotal"`
	CreditNoteLines     []CreditNoteLine    `xml:"CreditNoteLine"`
}

type CreditNoteLine struct {
	ID                  float64    `xml:"ID"`
	Note                string     `xml:"Note"`
	CreditedQuantity    float64    `xml:"CreditedQuantity"`
	LineExtensionAmount float64    `xml:"LineExtensionAmount"`
	TaxTotal            []TaxTotal `xml:"TaxTotal"`
	Item                Item       `xml:"Item"`
	Price               Price      `xml:"Price"`
}

// ─── DebitNote (tipo 92) ──────────────────────────────────────────────────────

type DebitNote struct {
	XMLName                xml.Name            `xml:"DebitNote"`
	ID                     string              `xml:"ID"`
	UUID                   string              `xml:"UUID"`
	IssueDate              string              `xml:"IssueDate"`
	IssueTime              string              `xml:"IssueTime"`
	DocumentCurrency       string              `xml:"DocumentCurrencyCode"`
	DiscrepancyResponse    DiscrepancyResponse `xml:"DiscrepancyResponse"`
	Supplier               Supplier            `xml:"AccountingSupplierParty"`
	Customer               Customer            `xml:"AccountingCustomerParty"`
	TaxTotal               []TaxTotal          `xml:"TaxTotal"`
	LegalMonetaryTotal     LegalMonetaryTotal  `xml:"LegalMonetaryTotal"`
	RequestedMonetaryTotal LegalMonetaryTotal  `xml:"RequestedMonetaryTotal"`
	DebitNoteLines         []DebitNoteLine     `xml:"DebitNoteLine"`
}

type DebitNoteLine struct {
	ID                  float64    `xml:"ID"`
	Note                string     `xml:"Note"`
	DebitedQuantity     float64    `xml:"DebitedQuantity"`
	LineExtensionAmount float64    `xml:"LineExtensionAmount"`
	TaxTotal            []TaxTotal `xml:"TaxTotal"`
	Item                Item       `xml:"Item"`
	Price               Price      `xml:"Price"`
}

// ─── AttachedDocument envelope ───────────────────────────────────────────────

type AttachedDocument struct {
	XMLName    xml.Name   `xml:"AttachedDocument"`
	Attachment Attachment `xml:"Attachment"`
}

type Attachment struct {
	ExternalReference ExternalReference `xml:"ExternalReference"`
}

type ExternalReference struct {
	Description CData `xml:"Description"`
}

type CData struct {
	Text string `xml:",cdata"`
}

// ─── Output ───────────────────────────────────────────────────────────────────

// ParsedProduct is the unified output for any DIAN document line.
type ParsedProduct struct {
	// Line-level fields
	Description string
	// Code is the best product code (v2): the supplier's own code, else a
	// standard code; never a placeholder ("0", "N/A", a scheme name) nor a
	// code the document repeats for different products.
	Code       string
	Quantity   float64
	UnitPrice  float64 // PriceAmount as sent (list price, before line discounts)
	Total      float64 // LineExtensionAmount (after line discounts, before tax)
	TaxAmount  float64
	Properties map[string]string

	// CodeV1 is the code parser v1 stored (StandardItemIdentification, else
	// SellersItemIdentification, unvalidated). Used to pair stored lines.
	CodeV1 string

	// v2 line fields
	LineNumber        int // 1-based position in the document
	SellerCode        string
	StandardCode      string
	StandardScheme    string
	EAN               string
	CUM               string
	RegistroSanitario string
	Lote              string
	Vencimiento       string // YYYY-MM-DD, "" when unknown
	UnitCode          string
	PackSize          float64 // > 1 only
	NetUnitPrice      float64 // Total / Quantity
	Discount          float64 // sum of line allowances
	IsFree            bool    // bonificación
	ReferencePrice    float64 // reference price of a free line

	// Document-level fields
	InvoiceID    string
	IssueDate    string
	IssueTime    string
	SupplierName string
	SupplierNIT  string
	CustomerName string
	CustomerNIT  string
	Currency     string
	TotalInvoice float64

	// Accounting metadata
	// DocumentType: "01"=Factura, "02"=FacturaExportación,
	//               "91"=NotaCrédito, "92"=NotaDébito
	DocumentType  string
	ReferenciaDoc string // For credit/debit notes: original invoice number
	// DocumentUUID is the CUFE (invoices) or CUDE (credit/debit notes) of THIS document.
	// Populated from the XML UUID element — reliable, avoids BillingReference confusion.
	DocumentUUID string

	// v2 document fields
	OrderRef    string
	DespatchRef string
	DueDate     string // YYYY-MM-DD
	PaymentForm string // "contado" | "credito" | ""
}

// ─── Parsing ──────────────────────────────────────────────────────────────────

// parseRawBytes attempts to decode raw XML as any known DIAN document type.
// It does NOT handle the AttachedDocument envelope.
func parseRawBytes(data []byte) ([]ParsedProduct, error) {
	// Try Invoice (01 / 02)
	var inv Invoice
	xml.Unmarshal(data, &inv) //nolint:errcheck — fall through on mismatch
	if len(inv.InvoiceLines) > 0 {
		products := buildInvoiceProducts(inv)
		applyV2(products, data)
		return products, nil
	}

	// Try CreditNote (91)
	var cn CreditNote
	xml.Unmarshal(data, &cn) //nolint:errcheck
	if len(cn.CreditNoteLines) > 0 {
		products := buildCreditNoteProducts(cn)
		applyV2(products, data)
		return products, nil
	}

	// Try DebitNote (92)
	var dn DebitNote
	xml.Unmarshal(data, &dn) //nolint:errcheck
	if len(dn.DebitNoteLines) > 0 {
		products := buildDebitNoteProducts(dn)
		applyV2(products, data)
		return products, nil
	}

	return nil, fmt.Errorf("tipo de documento no reconocido o sin líneas")
}

// ParseDocumentXMLBytes parses any DIAN UBL 2.1 document from raw XML bytes,
// handling both direct documents and AttachedDocument CDATA envelopes.
func ParseDocumentXMLBytes(data []byte) ([]ParsedProduct, error) {
	// 1. Try direct document first (most common case)
	products, err := parseRawBytes(data)
	if err == nil {
		return products, nil
	}

	// 2. Try AttachedDocument envelope
	var doc AttachedDocument
	if xmlErr := xml.Unmarshal(data, &doc); xmlErr != nil {
		return nil, fmt.Errorf("formato no reconocido: %w", err)
	}
	inner := strings.TrimSpace(doc.Attachment.ExternalReference.Description.Text)
	if inner == "" {
		return nil, fmt.Errorf("AttachedDocument sin CDATA interno")
	}

	// 3. Parse the inner document (could be any type)
	products, err = parseRawBytes([]byte(inner))
	if err != nil {
		return nil, fmt.Errorf("no se pudo decodificar el CDATA: %w", err)
	}
	return products, nil
}

// ParseInvoiceXMLBytes is kept for backward compatibility; delegates to
// ParseDocumentXMLBytes which handles all document types.
func ParseInvoiceXMLBytes(xmlData []byte) ([]ParsedProduct, error) {
	return ParseDocumentXMLBytes(xmlData)
}

// ParseInvoiceXML reads an XML file from disk and delegates to ParseDocumentXMLBytes.
func ParseInvoiceXML(xmlPath string) ([]ParsedProduct, error) {
	data, err := os.ReadFile(xmlPath)
	if err != nil {
		return nil, fmt.Errorf("no se pudo leer '%s': %w", xmlPath, err)
	}
	return ParseDocumentXMLBytes(data)
}

// ─── Builders ────────────────────────────────────────────────────────────────

func resolvePartyName(p Party) string {
	name := p.PartyTaxScheme.RegistrationName
	if name == "" && len(p.PartyName) > 0 {
		name = p.PartyName[0].Name
	}
	return name
}

func headerExtras(h HeaderExtras) (orderRef, despatchRef, dueDate, payForm string) {
	if len(h.OrderReference) > 0 {
		orderRef = strings.TrimSpace(h.OrderReference[0].ID)
	}
	var refs []string
	for _, d := range h.DespatchDocumentReference {
		if id := strings.TrimSpace(d.ID); id != "" {
			refs = append(refs, id)
		}
	}
	despatchRef = strings.Join(refs, ", ")
	dueDate = NormalizeDate(h.DueDate)
	for _, pm := range h.PaymentMeans {
		switch strings.TrimSpace(pm.ID) {
		case "1":
			payForm = "contado"
		case "2":
			payForm = "credito"
		}
		if dueDate == "" {
			dueDate = NormalizeDate(pm.PaymentDueDate)
		}
		if payForm != "" {
			break
		}
	}
	return
}

func buildInvoiceProducts(inv Invoice) []ParsedProduct {
	supplierName := resolvePartyName(inv.Supplier.Party)
	customerName := resolvePartyName(inv.Customer.Party)
	var products []ParsedProduct
	for _, line := range inv.InvoiceLines {
		products = append(products, buildLineProduct(
			line.Item, line.InvoicedQuantity, line.Price.PriceAmount,
			line.LineExtensionAmount, line.TaxTotal,
			inv.ID, inv.IssueDate, inv.IssueTime,
			supplierName, inv.Supplier.Party.PartyTaxScheme.CompanyID,
			customerName, inv.Customer.Party.PartyTaxScheme.CompanyID,
			inv.DocumentCurrency, inv.MonetaryTotal.PayableAmount,
			"01", "", inv.UUID,
		))
	}
	return products
}

func buildCreditNoteProducts(cn CreditNote) []ParsedProduct {
	supplierName := resolvePartyName(cn.Supplier.Party)
	customerName := resolvePartyName(cn.Customer.Party)
	refDoc := cn.DiscrepancyResponse.ReferenceID
	var products []ParsedProduct
	for _, line := range cn.CreditNoteLines {
		products = append(products, buildLineProduct(
			line.Item, line.CreditedQuantity, line.Price.PriceAmount,
			line.LineExtensionAmount, line.TaxTotal,
			cn.ID, cn.IssueDate, cn.IssueTime,
			supplierName, cn.Supplier.Party.PartyTaxScheme.CompanyID,
			customerName, cn.Customer.Party.PartyTaxScheme.CompanyID,
			cn.DocumentCurrency, cn.MonetaryTotal.PayableAmount,
			"91", refDoc, cn.UUID,
		))
	}
	return products
}

func buildDebitNoteProducts(dn DebitNote) []ParsedProduct {
	supplierName := resolvePartyName(dn.Supplier.Party)
	customerName := resolvePartyName(dn.Customer.Party)
	refDoc := dn.DiscrepancyResponse.ReferenceID
	total := dn.LegalMonetaryTotal.PayableAmount
	if total == 0 {
		total = dn.RequestedMonetaryTotal.PayableAmount
	}
	var products []ParsedProduct
	for _, line := range dn.DebitNoteLines {
		products = append(products, buildLineProduct(
			line.Item, line.DebitedQuantity, line.Price.PriceAmount,
			line.LineExtensionAmount, line.TaxTotal,
			dn.ID, dn.IssueDate, dn.IssueTime,
			supplierName, dn.Supplier.Party.PartyTaxScheme.CompanyID,
			customerName, dn.Customer.Party.PartyTaxScheme.CompanyID,
			dn.DocumentCurrency, total,
			"92", refDoc, dn.UUID,
		))
	}
	return products
}

// buildLineProduct creates a ParsedProduct from item fields shared across all
// document types, with exactly the v1 semantics (code, description, LOTE
// handling). v2 fields are filled afterwards by enrichLineV2.
func buildLineProduct(
	item Item, quantity, unitPrice, lineTotal float64, taxes []TaxTotal,
	invoiceID, issueDate, issueTime string,
	supplierName, supplierNIT, customerName, customerNIT string,
	currency string, totalInvoice float64,
	docType, refDoc, docUUID string,
) ParsedProduct {
	props := make(map[string]string)
	for _, prop := range item.AdditionalItemProperties {
		props[prop.Name] = prop.Value
	}
	var lineTax float64
	for _, tx := range taxes {
		lineTax += tx.TaxAmount
	}
	code := item.StandardItemIdentification.ID
	if code == "" {
		code = item.SellersItemIdentification.ID
	}

	// Choose description: prefer cbc:Name over cbc:Description when Description
	// is only a batch/lot reference (common in some suppliers like INVERSIONES
	// MACRODESCUENTOS that encode LOTE info in Description instead of a real name).
	desc := item.Description
	if IsLoteDescription(desc) {
		// Extract lot/expiry data into properties before discarding
		lote, vence := ParseLoteInfo(desc)
		if lote != "" {
			props["lote"] = lote
		}
		if vence != "" {
			props["vencimiento"] = vence
		}
		// Use Name if available; otherwise keep Description (PDF enrichment will fix it later)
		if item.Name != "" {
			props["descripcion_xml"] = desc
			desc = item.Name
		}
	}

	return ParsedProduct{
		Description:   desc,
		Code:          code,
		CodeV1:        code,
		Quantity:      quantity,
		UnitPrice:     unitPrice,
		Total:         lineTotal,
		TaxAmount:     lineTax,
		Properties:    props,
		InvoiceID:     invoiceID,
		IssueDate:     issueDate,
		IssueTime:     issueTime,
		SupplierName:  supplierName,
		SupplierNIT:   supplierNIT,
		CustomerName:  customerName,
		CustomerNIT:   customerNIT,
		Currency:      currency,
		TotalInvoice:  totalInvoice,
		DocumentType:  docType,
		ReferenciaDoc: refDoc,
		DocumentUUID:  docUUID,
	}
}
