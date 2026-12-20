// processor/xml_v2.go — line-level extraction of parser v2.
package processor

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// ─── Codes ───────────────────────────────────────────────────────────────────

// IsValidGTIN reports whether s is a GTIN-8/12/13/14 with a valid GS1 check digit.
func IsValidGTIN(s string) bool {
	n := len(s)
	if n != 8 && n != 12 && n != 13 && n != 14 {
		return false
	}
	sum := 0
	for i := 0; i < n-1; i++ {
		c := s[n-2-i]
		if c < '0' || c > '9' {
			return false
		}
		d := int(c - '0')
		if i%2 == 0 {
			d *= 3
		}
		sum += d
	}
	last := s[n-1]
	if last < '0' || last > '9' {
		return false
	}
	return (10-sum%10)%10 == int(last-'0')
}

var reAllZeros = regexp.MustCompile(`^0+$`)

// isPlaceholderCode reports values suppliers put where no real code exists:
// "0", "N/A", the scheme name ("Estándar de adopción del contribuyente")…
func isPlaceholderCode(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || reAllZeros.MatchString(s) || len([]rune(s)) > 40 {
		return true
	}
	switch strings.ToUpper(s) {
	case "N/A", "NA", "ND", "N.A.", "NULL", "NONE", "-", "--", "SIN CODIGO", "SIN CÓDIGO", "0.00":
		return true
	}
	l := strings.ToLower(foldAccents(s))
	return strings.Contains(l, "estandar") || strings.Contains(l, "adopcion")
}

// cleanCode trims a code and returns "" for placeholders.
func cleanCode(s string) string {
	s = strings.TrimSpace(s)
	if isPlaceholderCode(s) {
		return ""
	}
	return s
}

// ─── Text helpers ────────────────────────────────────────────────────────────

// foldAccents removes diacritics ("Estándar" → "Estandar"). Stateless and
// safe for concurrent use (a shared x/text transform.Chain is not).
func foldAccents(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range norm.NFD.String(s) {
		if !unicode.Is(unicode.Mn, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// propKey normalises a property name: lower case, no accents, no separators.
func propKey(s string) string {
	s = strings.ToLower(foldAccents(strings.TrimSpace(s)))
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// normDesc is a coarse description key used to tell products apart.
func normDesc(s string) string {
	k := propKey(s)
	if len(k) > 14 {
		k = k[:14]
	}
	return k
}

// parseNumber converts "1,234.50", "1234,50" or "1234.50" leniently.
func parseNumber(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if strings.Contains(s, ",") && strings.Contains(s, ".") {
		if strings.LastIndex(s, ",") > strings.LastIndex(s, ".") {
			s = strings.ReplaceAll(strings.ReplaceAll(s, ".", ""), ",", ".")
		} else {
			s = strings.ReplaceAll(s, ",", "")
		}
	} else if strings.Count(s, ",") == 1 {
		s = strings.ReplaceAll(s, ",", ".")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

// ─── Dates ───────────────────────────────────────────────────────────────────

var spanishMonths = map[string]int{
	"ene": 1, "enero": 1, "jan": 1, "january": 1,
	"feb": 2, "febrero": 2, "february": 2,
	"mar": 3, "marzo": 3, "march": 3,
	"abr": 4, "abril": 4, "apr": 4, "april": 4,
	"may": 5, "mayo": 5,
	"jun": 6, "junio": 6, "june": 6,
	"jul": 7, "julio": 7, "july": 7,
	"ago": 8, "agosto": 8, "aug": 8, "august": 8,
	"sep": 9, "sept": 9, "set": 9, "septiembre": 9, "setiembre": 9, "september": 9,
	"oct": 10, "octubre": 10, "october": 10,
	"nov": 11, "noviembre": 11, "november": 11,
	"dic": 12, "diciembre": 12, "dec": 12, "december": 12,
}

var (
	reISODate     = regexp.MustCompile(`^(\d{4})[-/.](\d{1,2})[-/.](\d{1,2})`)
	reSlashDate   = regexp.MustCompile(`^(\d{1,2})[/.-](\d{1,2})[/.-](\d{2,4})`)
	reCompactDate = regexp.MustCompile(`^(\d{4})(\d{2})(\d{2})$`)
	reMonDayYear  = regexp.MustCompile(`^([a-z]+)\.?\s+(\d{1,2}),?\s+(\d{4})`)   // "Oct  1 2022 12:00AM"
	reMonYear     = regexp.MustCompile(`^([a-z]+)\.?[\s/\-]*(?:de\s+)?(\d{4})$`) // "Septiembre2024", "SEP-2024"
	reMonthSlash  = regexp.MustCompile(`^(\d{1,2})[/\-](\d{4})$`)                // "09/2024"
)

func mkDate(y, m, d int) string {
	if y < 100 {
		y += 2000
	}
	if y < 1990 || y > 2100 || m < 1 || m > 12 || d < 1 || d > 31 {
		return ""
	}
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	if t.Month() != time.Month(m) { // 31/02 and similar
		return ""
	}
	return t.Format("2006-01-02")
}

// NormalizeDate converts the date formats seen in supplier XML to YYYY-MM-DD.
// Slash dates are read as MM/DD/YYYY (the format suppliers here use) unless
// the first part cannot be a month. A month-only date maps to its first day.
// Returns "" when the value is not a recognisable date.
func NormalizeDate(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	l := strings.ToLower(foldAccents(s))
	atoi := func(x string) int { n, _ := strconv.Atoi(x); return n }
	if m := reISODate.FindStringSubmatch(l); m != nil {
		return mkDate(atoi(m[1]), atoi(m[2]), atoi(m[3]))
	}
	if m := reCompactDate.FindStringSubmatch(l); m != nil {
		return mkDate(atoi(m[1]), atoi(m[2]), atoi(m[3]))
	}
	if m := reSlashDate.FindStringSubmatch(l); m != nil {
		a, b, y := atoi(m[1]), atoi(m[2]), atoi(m[3])
		if a > 12 { // DD/MM/YYYY
			return mkDate(y, b, a)
		}
		return mkDate(y, a, b) // MM/DD/YYYY
	}
	if m := reMonDayYear.FindStringSubmatch(l); m != nil {
		if mon, ok := spanishMonths[m[1]]; ok {
			return mkDate(atoi(m[3]), mon, atoi(m[2]))
		}
	}
	if m := reMonYear.FindStringSubmatch(l); m != nil {
		if mon, ok := spanishMonths[m[1]]; ok {
			return mkDate(atoi(m[2]), mon, 1)
		}
	}
	if m := reMonthSlash.FindStringSubmatch(l); m != nil {
		return mkDate(atoi(m[2]), atoi(m[1]), 1)
	}
	return ""
}

// ─── Properties ──────────────────────────────────────────────────────────────

var (
	loteKeys   = map[string]bool{"lote": true, "numerolote": true, "nolote": true, "nrolote": true, "lotes": true}
	vencKeys   = map[string]bool{"vlote": true, "vtolote": true, "vencimiento": true, "fechavencimiento": true, "fechavence": true, "vence": true, "fvencimiento": true, "vencelote": true}
	cumKeys    = map[string]bool{"cum": true, "codigocum": true, "codcum": true}
	regKeys    = map[string]bool{"registrosanitario": true, "registroinvima": true, "invima": true, "regsanitario": true, "registro": true}
	nonEANKeys = map[string]bool{"lote": true, "numerolote": true, "codigomaterial": true, "cantidad": true, "pedida": true, "despachada": true}

	// Value like "L:135721 V:Septiembre2024".
	reLoteLV = regexp.MustCompile(`(?i)^\s*L\s*:\s*(\S+)\s+V\s*:\s*(.+?)\s*$`)
	// Note like "Lote:1559007     F.Vcto:04/30/2027 Cant:  1".
	reNoteLote = regexp.MustCompile(`(?i)\blote\s*[:#.]?\s*([A-Za-z0-9][A-Za-z0-9\-/.]*)`)
	reNoteVenc = regexp.MustCompile(`(?i)\b(?:f\.?\s*vcto|f\.?\s*venc\w*|vence|vto|venc\w*)\s*[:.]?\s*(\d{1,4}[/\-.]\d{1,2}[/\-.]\d{1,4})`)
	// A property NAME that is itself a sanitary registration (ROMA 2024–2025).
	reRegistroName = regexp.MustCompile(`(?i)^(invima\s*)?(\d{4}\s?[a-z]{1,3}\s?-?\s?[0-9o]{4,}|nso[a-z]?\d+|nsa-?\d+|rsa-?\d+|pfm\d+|sd\d{4})`)
)

func isMeaningful(v string) bool {
	v = strings.TrimSpace(v)
	return v != "" && !isPlaceholderCode(v)
}

// ─── Line enrichment ─────────────────────────────────────────────────────────

func idValues(ids []ItemIdentification) []SchemedID {
	out := make([]SchemedID, 0, len(ids))
	for _, id := range ids {
		v := id.ID
		v.Value = strings.TrimSpace(v.Value)
		v.SchemeID = strings.TrimSpace(v.SchemeID)
		out = append(out, v)
	}
	return out
}

// enrichLineV2 fills the v2 fields of p from the v1 values already in p and
// the v2 decoding l of the same line.
func enrichLineV2(p *ParsedProduct, l lineV2) {
	sellers := idValues(l.Item.SellersIDs)
	standards := idValues(l.Item.StandardIDs)
	additional := idValues(l.Item.AdditionalIDs)

	for _, s := range sellers {
		if c := cleanCode(s.Value); c != "" {
			p.SellerCode = c
			break
		}
	}
	for _, s := range standards {
		if c := cleanCode(s.Value); c != "" {
			p.StandardCode = c
			p.StandardScheme = s.SchemeID
			break
		}
	}

	// EAN: any identification that is a valid GTIN. 8-digit values only when
	// declared as GTIN (scheme 010) — too easy to confuse with internal codes.
	for _, group := range [][]SchemedID{standards, sellers, additional} {
		for _, s := range group {
			v := s.Value
			if IsValidGTIN(v) && (len(v) != 8 || s.SchemeID == "010") {
				p.EAN = v
				break
			}
		}
		if p.EAN != "" {
			break
		}
	}

	// Properties: CUM, registration, lot, expiry, EAN hidden in a value.
	for name, val := range p.Properties {
		k := propKey(name)
		v := strings.TrimSpace(val)
		switch {
		case cumKeys[k]:
			if isMeaningful(v) && strings.ContainsAny(v, "0123456789") && p.CUM == "" {
				p.CUM = v
			}
		case regKeys[k]:
			if isMeaningful(v) && p.RegistroSanitario == "" {
				p.RegistroSanitario = v
			}
		case loteKeys[k]:
			if m := reLoteLV.FindStringSubmatch(v); m != nil {
				p.Lote = m[1]
				if p.Vencimiento == "" {
					p.Vencimiento = NormalizeDate(m[2])
				}
			} else if isMeaningful(v) && p.Lote == "" {
				p.Lote = v
			}
		case vencKeys[k]:
			if d := NormalizeDate(v); d != "" && p.Vencimiento == "" {
				p.Vencimiento = d
			}
		}
		if p.RegistroSanitario == "" && reRegistroName.MatchString(strings.TrimSpace(name)) {
			p.RegistroSanitario = strings.TrimSpace(name)
		}
		if p.EAN == "" && !nonEANKeys[k] && !loteKeys[k] && len(v) >= 12 && IsValidGTIN(v) {
			p.EAN = v
		}
	}

	// Lot / expiry written in the line notes.
	if p.Lote == "" || p.Vencimiento == "" {
		for _, n := range l.Notes {
			if p.Lote == "" {
				if m := reNoteLote.FindStringSubmatch(n); m != nil && !strings.Contains(m[1], "/") {
					p.Lote = strings.TrimRight(m[1], ".")
				}
			}
			if p.Vencimiento == "" {
				if m := reNoteVenc.FindStringSubmatch(n); m != nil {
					p.Vencimiento = NormalizeDate(m[1])
				}
			}
		}
	}

	p.UnitCode = l.unitCode()
	if ps := parseNumber(l.Item.PackSizeNumeric); ps > 1 {
		p.PackSize = ps
	}

	// Prices: LineExtensionAmount is after line allowances, before tax.
	if p.Quantity > 0 {
		p.NetUnitPrice = math.Round(p.Total/p.Quantity*10000) / 10000
	}
	for _, ac := range l.AllowanceCharges {
		if strings.EqualFold(strings.TrimSpace(ac.ChargeIndicator), "false") {
			p.Discount += parseNumber(ac.Amount)
		}
	}
	p.Discount = math.Round(p.Discount*100) / 100
	p.IsFree = strings.EqualFold(strings.TrimSpace(l.FreeOfChargeIndicator), "true") ||
		(p.Quantity > 0 && p.Total == 0)
	if p.IsFree {
		for _, acp := range l.PricingReference.AlternativeConditionPrice {
			if v := parseNumber(acp.PriceAmount); v > 0 {
				p.ReferencePrice = v
				break
			}
		}
	}
}

// finalizeCodes chooses the v2 Code of every line of one document.
//
// A code the document repeats for lines that are clearly different products
// is not a product code (a category, a constant) and is discarded. Priority:
// the supplier's own code, then the standard code.
func finalizeCodes(products []ParsedProduct) {
	descsByCode := map[string]map[string]bool{}
	add := func(code, desc string) {
		if code == "" {
			return
		}
		if descsByCode[code] == nil {
			descsByCode[code] = map[string]bool{}
		}
		descsByCode[code][normDesc(desc)] = true
	}
	for _, p := range products {
		add(p.SellerCode, p.Description)
		if p.StandardCode != p.SellerCode {
			add(p.StandardCode, p.Description)
		}
	}
	shared := func(code string) bool { return len(descsByCode[code]) > 1 }

	for i := range products {
		p := &products[i]
		if p.SellerCode != "" && shared(p.SellerCode) {
			p.SellerCode = ""
		}
		if p.StandardCode != "" && shared(p.StandardCode) {
			p.StandardCode, p.StandardScheme = "", ""
		}
		switch {
		case p.SellerCode != "":
			p.Code = p.SellerCode
		case p.StandardCode != "":
			p.Code = p.StandardCode
			// A supplier that only sends a standard code uses it as its own.
			p.SellerCode = p.StandardCode
		case p.EAN != "":
			p.Code = p.EAN
		default:
			p.Code = ""
		}
	}
}

// DescribeLineV2 renders the v2 fields of a line (debugging / tests).
func DescribeLineV2(p ParsedProduct) string {
	return fmt.Sprintf("#%d code=%q seller=%q std=%q(%s) ean=%q cum=%q reg=%q lote=%q venc=%q unit=%q pack=%g net=%.2f desc=%.2f free=%v ref=%.2f",
		p.LineNumber, p.Code, p.SellerCode, p.StandardCode, p.StandardScheme, p.EAN, p.CUM, p.RegistroSanitario,
		p.Lote, p.Vencimiento, p.UnitCode, p.PackSize, p.NetUnitPrice, p.Discount, p.IsFree, p.ReferencePrice)
}
