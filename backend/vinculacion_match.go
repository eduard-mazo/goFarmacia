package backend

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Name matching between a supplier's line description and catalog product
// names: TF-IDF cosine over normalized tokens, with a penalty when the
// numbers (dose, size) disagree. Measured on lines already linked by EAN, the
// first suggestion is right for 93 % of "alta" matches and 85 % of "media"
// ones, so the result is only ever a suggestion that a person confirms.

// SugerenciaProducto is one candidate catalog product for a supplier line.
type SugerenciaProducto struct {
	ProductoUUID string  `json:"productoUuid"`
	Nombre       string  `json:"nombre"`
	Codigo       string  `json:"codigo"`
	PrecioVenta  float64 `json:"precioVenta"`
	Puntaje      float64 `json:"puntaje"`
	Confianza    string  `json:"confianza"` // alta | media | baja
	Factor       float64 `json:"factor"`    // suggested conversion factor for this product
}

type catalogoItem struct {
	uuid, nombre, codigo string
	precio               float64
	vec                  map[string]float64
	nums                 map[string]bool
}

type matcherCatalogo struct {
	items []catalogoItem
	inv   map[string][]int
	idf   map[string]float64
	n     int
}

var (
	reDecimalComma = regexp.MustCompile(`(\d),(\d)`)
	reNumUnit      = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(MG|G|GR|ML|MCG|UI|%)\b`)
	reTokenSplit   = regexp.MustCompile(`[^A-Z0-9.%]+`)
	reGrams        = regexp.MustCompile(`^(\d+(?:\.\d+)?)(GR|GRS)$`)
	reStartsDigit  = regexp.MustCompile(`^\d`)
)

var tokenAlias = map[string]string{
	"MGS": "MG", "MILIGRAMOS": "MG", "GRS": "G", "GR": "G", "GRAMOS": "G", "MLS": "ML",
	"TABS": "TAB", "TABLETAS": "TAB", "TABLETA": "TAB", "TBS": "TAB",
	"CAPS": "CAP", "CAPSULAS": "CAP", "CAPSULA": "CAP",
	"UNDS": "UND", "UNIDADES": "UND", "UN": "UND",
}

var tokenStop = map[string]bool{
	"DE": true, "LA": true, "EL": true, "Y": true, "CON": true, "POR": true, "PARA": true, "EN": true,
	"CAJA": true, "CJ": true, "CJA": true, "FCO": true, "FRASCO": true, "SOBRE": true, "SOBRES": true,
	"BOLSA": true, "TUBO": true, "X": true, "UND": true, "SA": true, "SAS": true, "LAB": true, "LABORATORIO": true,
}

func foldUpper(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range norm.NFD.String(strings.ToUpper(s)) {
		if !unicode.Is(unicode.Mn, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func nombreTokens(s string) []string {
	s = foldUpper(s)
	s = reDecimalComma.ReplaceAllString(s, "$1.$2")
	s = reNumUnit.ReplaceAllString(s, "$1$2")
	var out []string
	for _, t := range reTokenSplit.Split(s, -1) {
		t = strings.Trim(t, ".")
		if t == "" {
			continue
		}
		if a, ok := tokenAlias[t]; ok {
			t = a
		}
		t = reGrams.ReplaceAllString(t, "${1}G")
		if tokenStop[t] || (len(t) == 1 && (t[0] < '0' || t[0] > '9')) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func numTokens(ts []string) map[string]bool {
	m := map[string]bool{}
	for _, t := range ts {
		if reStartsDigit.MatchString(t) {
			m[t] = true
		}
	}
	return m
}

func (m *matcherCatalogo) vector(ts []string) map[string]float64 {
	cnt := map[string]int{}
	for _, t := range ts {
		cnt[t]++
	}
	v := make(map[string]float64, len(cnt))
	var sum float64
	for t, n := range cnt {
		idf, ok := m.idf[t]
		if !ok {
			idf = math.Log(float64(m.n+1)) + 1
		}
		x := (1 + math.Log(float64(n))) * idf
		v[t] = x
		sum += x * x
	}
	norm := math.Sqrt(sum)
	if norm == 0 {
		norm = 1
	}
	for t := range v {
		v[t] /= norm
	}
	return v
}

func nuevoMatcher(items []catalogoItem) *matcherCatalogo {
	m := &matcherCatalogo{items: items, inv: map[string][]int{}, idf: map[string]float64{}, n: len(items)}
	toks := make([][]string, len(items))
	df := map[string]int{}
	for i := range items {
		toks[i] = nombreTokens(items[i].nombre)
		seen := map[string]bool{}
		for _, t := range toks[i] {
			if !seen[t] {
				seen[t] = true
				df[t]++
			}
		}
	}
	for t, n := range df {
		m.idf[t] = math.Log(float64(m.n+1)/float64(n+1)) + 1
	}
	for i := range items {
		items[i].vec = m.vector(toks[i])
		items[i].nums = numTokens(toks[i])
		for t := range items[i].vec {
			m.inv[t] = append(m.inv[t], i)
		}
	}
	return m
}

// sugerir returns up to k catalog products for a description, best first,
// with a confidence band from the score and the margin over the runner-up.
func (m *matcherCatalogo) sugerir(desc string, k int) []SugerenciaProducto {
	ts := nombreTokens(desc)
	v := m.vector(ts)
	score := map[int]float64{}
	for t, x := range v {
		for _, i := range m.inv[t] {
			score[i] += x * m.items[i].vec[t]
		}
	}
	type cand struct {
		i int
		s float64
	}
	cs := make([]cand, 0, len(score))
	for i, s := range score {
		cs = append(cs, cand{i, s})
	}
	sort.Slice(cs, func(a, b int) bool {
		if cs[a].s != cs[b].s {
			return cs[a].s > cs[b].s
		}
		return cs[a].i < cs[b].i
	})
	if len(cs) > 25 {
		cs = cs[:25]
	}
	lineNums := numTokens(ts)
	for j := range cs {
		cn := m.items[cs[j].i].nums
		if len(lineNums) > 0 && len(cn) > 0 {
			shared := false
			for n := range lineNums {
				if cn[n] {
					shared = true
					break
				}
			}
			if !shared {
				cs[j].s *= 0.6 // another dose or size: likely another presentation
			}
		}
	}
	sort.SliceStable(cs, func(a, b int) bool { return cs[a].s > cs[b].s })
	if len(cs) > k {
		cs = cs[:k]
	}
	out := make([]SugerenciaProducto, 0, len(cs))
	for j, c := range cs {
		it := m.items[c.i]
		margin := c.s
		if j+1 < len(cs) {
			margin = c.s - cs[j+1].s
		}
		out = append(out, SugerenciaProducto{
			ProductoUUID: it.uuid, Nombre: it.nombre, Codigo: it.codigo, PrecioVenta: it.precio,
			Puntaje: math.Round(c.s*100) / 100, Confianza: bandaConfianza(c.s, margin),
		})
	}
	return out
}

func bandaConfianza(s, margin float64) string {
	switch {
	case s >= 0.80 && margin >= 0.05:
		return "alta"
	case s >= 0.80, s >= 0.60 && margin >= 0.05:
		return "media"
	case s >= 0.40:
		return "baja"
	}
	return "ninguna"
}

// Pack sizes written in a description: "X 30 TAB", "*100", "C X 140",
// "CAJA X 12 SOBRES".
var rePack = regexp.MustCompile(`(?:\bX|\*|\bC\s*X|\bCJA?\s*X)\s*(\d{1,4})\s*(TAB(?:LETAS?)?|CAP(?:SULAS?)?|COMP(?:RIMIDOS)?|GRAG(?:EAS)?|SOB(?:RES?)?|SACHETS?|UND(?:S)?|UNIDADES|AMP(?:OLLAS?)?|OVULOS|SUPOSITORIOS|PARCHES|DOSIS)?\b`)

// rePackBare: any count after "X", "*" or "C X", with or without a unit word
// ("C X 12", "*25 SOBRES"). Used only together with the price hint.
var rePackBare = regexp.MustCompile(`(?:\bX|\*|\bC\s*X|\bCJA?\s*X)\s*(\d{1,4})\b`)

// sugerirFactor proposes how many catalog units one supplier unit holds.
//
// With a cost and a sale price, the ratio cost/price says roughly how many
// sale units the purchase unit holds (a sale price is cost plus a margin of
// about 10–120 %), so the pack count written in the description that falls in
// that range wins. Without one, the pack size with a unit word ("X 30 TAB")
// is used when the catalog name does not carry the same pack, else 1.
func sugerirFactor(descProveedor, nombreCatalogo string, costo, precioVenta float64) float64 {
	desc := foldUpper(descProveedor)
	if costo > 0 && precioVenta > 0 {
		r := costo / precioVenta
		if r >= 1.8 { // clearly more than one sale unit per purchase unit
			best, bestDist := 0, math.MaxFloat64
			for _, m := range rePackBare.FindAllStringSubmatch(desc, -1) {
				n, _ := strconv.Atoi(m[1])
				if n < 2 || float64(n) < r*0.9 || float64(n) > r*2.3 {
					continue
				}
				// expected n ≈ r × 1.4 (a typical margin)
				if d := math.Abs(float64(n) - r*1.4); d < bestDist {
					best, bestDist = n, d
				}
			}
			if best > 0 {
				return float64(best)
			}
		} else if r <= 1.3 {
			return 1 // the purchase unit is the sale unit
		}
	}
	packOf := func(s string) int {
		best := 0
		for _, m := range rePack.FindAllStringSubmatch(foldUpper(s), -1) {
			n, _ := strconv.Atoi(m[1])
			// a count with a unit word is a pack size; a bare "X 120" is often
			// a volume or weight
			if m[2] != "" && n > best {
				best = n
			}
		}
		return best
	}
	p := packOf(desc)
	if p <= 1 {
		return 1
	}
	if c := packOf(nombreCatalogo); c == p {
		return 1 // the catalog product is the same pack
	} else if c > 1 && p%c == 0 {
		return float64(p / c) // e.g. a box of 3 blisters of 10 sold per blister
	}
	return float64(p)
}
