package backend

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestNombreTokens(t *testing.T) {
	got := nombreTokens("Acetaminofén 500 MG caja x 100 Tabletas GENFAR")
	want := []string{"ACETAMINOFEN", "500MG", "100", "TAB", "GENFAR"}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	if g := nombreTokens("Crema 15 GR"); g[len(g)-1] != "15G" {
		t.Fatalf("grams not normalized: %v", g)
	}
}

func testMatcher() *matcherCatalogo {
	return nuevoMatcher([]catalogoItem{
		{uuid: "a", nombre: "ACETAMINOFEN 500mg TABLETAS GENFAR"},
		{uuid: "b", nombre: "ACETAMINOFEN 500MG + CAFEINA 65MG TABLETAS GENFAR"},
		{uuid: "c", nombre: "ACIDO FUSIDICO 2% CREMA X 15G LAPROFF"},
		{uuid: "d", nombre: "LOSARTAN 50MG X 10 LAPROFF"},
		{uuid: "e", nombre: "LOSARTAN 100MG X 30 LAPROFF"},
		{uuid: "f", nombre: "AGUA OXIGENADA X 120 ML OSA"},
	})
}

func TestMatcherSugerir(t *testing.T) {
	m := testMatcher()
	cases := []struct{ desc, want string }{
		{"ACIDO FUSIDICO 2% CREMA 15GR  LAPROFF", "c"},
		{"AGUA OXIGENADA *120ML OSA", "f"},
		{"ACETAMINOFEN 500 MG CJA X 100 TAB GENFAR", "a"},
		{"LOSARTAN 100 MG TABLETAS LAPROFF", "e"}, // the dose decides between presentations
	}
	for _, c := range cases {
		s := m.sugerir(c.desc, 3)
		if len(s) == 0 || s[0].ProductoUUID != c.want {
			t.Errorf("%q: got %+v, want %s first", c.desc, s, c.want)
		}
	}
	if s := m.sugerir("FACTURA FLETE TRANSPORTE", 3); len(s) != 0 {
		t.Errorf("unrelated text matched: %+v", s)
	}
	if s := m.sugerir("ACIDO FUSIDICO 2% CREMA X 15G LAPROFF", 1); s[0].Confianza != "alta" {
		t.Errorf("exact name should be alta, got %+v", s[0])
	}
}

func TestBandaConfianza(t *testing.T) {
	cases := []struct {
		s, margin float64
		want      string
	}{
		{0.95, 0.30, "alta"}, {0.95, 0.01, "media"}, {0.70, 0.10, "media"},
		{0.70, 0.01, "baja"}, {0.45, 0.20, "baja"}, {0.20, 0.20, "ninguna"},
	}
	for _, c := range cases {
		if got := bandaConfianza(c.s, c.margin); got != c.want {
			t.Errorf("banda(%v,%v)=%s want %s", c.s, c.margin, got, c.want)
		}
	}
}

func TestSugerirFactor(t *testing.T) {
	cases := []struct {
		prov, cat     string
		costo, precio float64
		want          float64
	}{
		// pack word, no prices
		{"ACETAMINOFEN 500 MG CJA X 100 TAB GENFAR", "ACETAMINOFEN 500mg TABLETAS GENFAR", 0, 0, 100},
		{"LOSARTAN 50MG X 30 TAB", "LOSARTAN 50MG X 30 TABLETAS", 0, 0, 1},    // same pack
		{"LOSARTAN 50MG CAJA X 30 TAB", "LOSARTAN 50MG X 10 TAB", 0, 0, 3},    // 3 blisters of 10
		{"AGUA OXIGENADA *120ML OSA", "AGUA OXIGENADA X 120 ML OSA", 0, 0, 1}, // a volume, not a pack
		{"SUERO ORAL CAJA X 12 SOBRES", "SUERO ORAL SOBRE", 0, 0, 12},
		// the price hint picks the pack count (seen in production data)
		{"VICK VAPORUB LATAS DE 12GR C X 12 P&G", "VICK VAPORUB POMADA LATA X 12G", 61043, 5900, 12},
		{"ASPIRINA NIÑOS 100MG TAB C X 140 BAYER", "ASPIRINA 100 MG TABLETAS", 68749, 700, 140},
		{"GENFAR ACETAMINO+CAFEINA 65 MG X 48 TAB", "ACETAMINOFEN 500MG + CAFEINA 65MG TABLETAS", 25116, 900, 48},
		{"ACIDO FUSIDICO 2% CR TUBO *15GR LAPROFF", "ACIDO FUSIDICO 2% CREMA X 15G", 6734, 8900, 1},
		{"AGUA OXIGENADA FCO *120ML OSA", "AGUA OXIGENADA X 120 ML OSA", 2285, 3900, 1},
		// a box priced like one unit: the price says 1 even with a pack word
		{"ALCOHOL X 12 UND", "ALCOHOL", 3000, 3500, 1},
	}
	for _, c := range cases {
		if got := sugerirFactor(c.prov, c.cat, c.costo, c.precio); got != c.want {
			t.Errorf("sugerirFactor(%q, %q, %v, %v)=%v want %v", c.prov, c.cat, c.costo, c.precio, got, c.want)
		}
	}
}

func TestPgArrays(t *testing.T) {
	if got := pqArray([]string{"ean", `a"b`}); got != `{"ean","a\"b"}` {
		t.Fatalf("pqArray: %s", got)
	}
	got := parsePgTextArray(`{c:123,"d:ACIDO, X","c:9"}`)
	if len(got) != 3 || got[0] != "c:123" || got[1] != "d:ACIDO, X" || got[2] != "c:9" {
		t.Fatalf("parsePgTextArray: %#v", got)
	}
	if parsePgTextArray("{}") != nil {
		t.Fatal("empty array")
	}
}

// ── Integration (GOFARMACIA_TEST_DSN) ────────────────────────────────────────

func TestIntegrationAutoVincular(t *testing.T) {
	d := integrationDB(t)
	ctx := context.Background()
	sfx := uuid.NewString()[:8]
	nitA, nitB := "VA"+sfx, "VB"+sfx

	mkProd := func(nombre, codigo string) string {
		p, err := d.RegistrarProducto(NuevoProducto{Nombre: nombre, Codigo: codigo})
		if err != nil {
			t.Fatalf("producto %s: %v", nombre, err)
		}
		return p.UUID
	}
	eanX := "77" + sfx[:6] + "00011"
	eanY := "77" + sfx[:6] + "00022"
	prodX := mkProd("PRODUCTO X 500MG TABLETAS "+sfx, eanX)
	prodY := mkProd("PRODUCTO Y JARABE "+sfx, eanY)

	t.Cleanup(func() {
		_, _ = d.DB.Exec(`DELETE FROM facturas_compra WHERE proveedor_nit IN ($1,$2)`, nitA, nitB)
		_, _ = d.DB.Exec(`DELETE FROM producto_proveedor WHERE proveedor_nit IN ($1,$2)`, nitA, nitB)
		_, _ = d.DB.Exec(`DELETE FROM operacion_stocks WHERE producto_uuid IN (SELECT uuid FROM productos WHERE nombre LIKE '%' || $1)`, sfx)
		_, _ = d.DB.Exec(`DELETE FROM productos WHERE nombre LIKE '%' || $1`, sfx)
	})

	type ln struct{ cod, ean, cum, desc string }
	mkFac := func(nit, num string, lines ...ln) string {
		f := FacturaCompra{UUID: uuid.NewString(), ProveedorNIT: nit, ProveedorNombre: "Prov " + nit,
			NumeroFactura: num, CUFE: "cufe-" + uuid.NewString(), FechaEmision: time.Now(), Moneda: "COP",
			Estado: "PENDIENTE", TipoDocumento: "01", EmailMessageID: "gmail:VT-" + uuid.NewString(), ParserVersion: 2}
		for i, l := range lines {
			f.Detalles = append(f.Detalles, FacturaCompraDetalle{UUID: uuid.NewString(), Linea: i + 1,
				CodigoProducto: l.cod, CodigoVendedor: l.cod, EAN: l.ean, CUM: l.cum, Descripcion: l.desc,
				Cantidad: 2, PrecioUnitario: 1000, TotalLinea: 2000})
		}
		if err := d.GuardarFacturaCompra(f); err != nil {
			t.Fatalf("factura %s: %v", num, err)
		}
		return f.UUID
	}
	linkOf := func(nit, clave string) (prod, vinculo string) {
		_ = d.DB.QueryRow(`
			SELECT COALESCE(MIN(d.producto_uuid::text),''), COALESCE(MIN(d.vinculo),'')
			  FROM facturas_compra_detalles d JOIN facturas_compra f ON f.uuid = d.factura_compra_uuid
			 WHERE f.proveedor_nit = $1 AND d.clave_vinculo = $2`, nit, clave).Scan(&prod, &vinculo)
		return
	}

	// Supplier A: line 1 carries the EAN of X, so A's code "A-1" is learned;
	// a later document with "A-1" and no EAN follows. Line 2 has a CUM only.
	mkFac(nitA, "FA-1", ln{"A-1", eanX, "CUM-" + sfx, "PROD X CAJA X 30 TAB"}, ln{"A-9", "", "", "FLETE"})
	mkFac(nitA, "FA-2", ln{"A-1", "", "", "PROD X CAJA X 30 TAB"})
	// Supplier B: its own code is Y's barcode; another line shares X's CUM.
	mkFac(nitB, "FB-1", ln{eanY, "", "", "JARABE Y"}, ln{"B-7", "", "CUM-" + sfx, "X GENERICO"})

	if _, err := d.AutoVincular(ctx, ""); err != nil {
		t.Fatalf("AutoVincular: %v", err)
	}
	checks := []struct{ nit, clave, prod, vinculo string }{
		{nitA, "c:A-1", prodX, "ean"}, // FA-1 by EAN; FA-2 by the learned pair: both prodX
		{nitB, "c:" + eanY, prodY, "codigo"},
		{nitB, "c:B-7", prodX, "cum"},
		{nitA, "c:A-9", "", ""},
	}
	for _, c := range checks {
		p, v := linkOf(c.nit, c.clave)
		if p != c.prod || (c.vinculo != "" && v != c.vinculo) {
			t.Errorf("%s %s: got (%s,%s) want (%s,%s)", c.nit, c.clave, p, v, c.prod, c.vinculo)
		}
	}
	var porPar int
	_ = d.DB.QueryRow(`SELECT COUNT(*) FROM facturas_compra_detalles d JOIN facturas_compra f ON f.uuid=d.factura_compra_uuid
		WHERE f.proveedor_nit=$1 AND d.clave_vinculo='c:A-1' AND d.vinculo='par' AND d.producto_uuid=$2`, nitA, prodX).Scan(&porPar)
	if porPar != 1 {
		t.Errorf("the EAN-less A-1 line should follow the learned pair, got %d", porPar)
	}

	// A new document is linked as it is saved.
	fa3 := mkFac(nitA, "FA-3", ln{"A-1", "", "", "PROD X"})
	var v3 string
	_ = d.DB.QueryRow(`SELECT COALESCE(vinculo,'') FROM facturas_compra_detalles WHERE factura_compra_uuid=$1`, fa3).Scan(&v3)
	if v3 != "par" {
		t.Errorf("new document not linked on save: %q", v3)
	}

	// The review queue holds A-9 with suggestions computed.
	page, err := d.ObtenerPendientesVinculo(ctx, PendientesFiltro{Meses: 12, ProveedorNIT: nitA})
	if err != nil || page.Total != 1 || page.Items[0].Clave != "c:A-9" {
		t.Fatalf("pendientes: %+v %v", page, err)
	}

	// Ignore A-9; a person's link wins over exact data; undo restores it.
	if n, err := d.IgnorarVinculo(ctx, VinculoDecision{ProveedorNIT: nitA, Clave: "c:A-9"}, ""); err != nil || n != 1 {
		t.Fatalf("ignorar: %d %v", n, err)
	}
	if n, err := d.ConfirmarVinculos(ctx, []VinculoDecision{{ProveedorNIT: nitB, Clave: "c:B-7", ProductoUUID: prodY, Factor: 12, Origen: "manual"}}, ""); err != nil || n != 1 {
		t.Fatalf("confirmar: %d %v", n, err)
	}
	if _, err := d.AutoVincular(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if p, v := linkOf(nitB, "c:B-7"); p != prodY || v != "manual" {
		t.Errorf("confirmed link overwritten by the engine: (%s,%s)", p, v)
	}
	if p, v := linkOf(nitA, "c:A-9"); p != "" || v != "ignorado" {
		t.Errorf("ignored pair: (%s,%s)", p, v)
	}
	if _, err := d.DesvincularClave(ctx, VinculoDecision{ProveedorNIT: nitB, Clave: "c:B-7"}); err != nil {
		t.Fatal(err)
	}
	if p, v := linkOf(nitB, "c:B-7"); p != prodX || v != "cum" {
		t.Errorf("after undo the CUM should link it again: (%s,%s)", p, v)
	}

	// Create a product from a line.
	np, n, err := d.CrearProductoDesdeCompra(ctx, NuevoProductoDesdeCompra{ProveedorNIT: nitA, Clave: "c:A-9", Nombre: "SERVICIO NUEVO " + sfx, Factor: 1}, "")
	if err != nil || n != 1 || np.Codigo == "" {
		t.Fatalf("crear producto: %+v %d %v", np, n, err)
	}

	// Purchases of X: two suppliers.
	cp, err := d.ObtenerComprasDeProducto(ctx, prodX, 12)
	if err != nil || len(cp.Proveedores) != 2 {
		t.Fatalf("compras de X: %+v %v", cp, err)
	}

	// Validation.
	if _, err := d.ConfirmarVinculos(ctx, []VinculoDecision{{ProveedorNIT: nitA, Clave: "x", ProductoUUID: prodX}}, ""); err == nil {
		t.Error("a key without prefix must be refused")
	}
	if _, err := d.ConfirmarVinculos(ctx, []VinculoDecision{{ProveedorNIT: nitA, Clave: "c:A-1", ProductoUUID: uuid.NewString()}}, ""); err == nil {
		t.Error("an unknown product must be refused")
	}
}
