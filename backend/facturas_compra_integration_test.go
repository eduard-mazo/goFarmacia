package backend

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Integration tests against a real, DISPOSABLE PostgreSQL with all migrations
// applied. Skipped unless GOFARMACIA_TEST_DSN is set — never point it at a
// database with real data (the tests insert and delete rows).
func integrationDB(t *testing.T) *Db {
	t.Helper()
	dsn := os.Getenv("GOFARMACIA_TEST_DSN")
	if dsn == "" {
		t.Skip("GOFARMACIA_TEST_DSN not set")
	}
	d := &Db{Log: GetDbInstance().Log, ctx: context.Background()}
	conn, err := d.NewPostgresDB(dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	d.DB = conn
	t.Cleanup(func() { conn.Close() })
	return d
}

func TestIntegrationFacturaCompraDedup(t *testing.T) {
	d := integrationDB(t)
	msg := "gmail:IT-" + uuid.NewString()
	nit := "IT" + uuid.NewString()[:8]
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM facturas_compra WHERE proveedor_nit = $1`, nit) })

	mk := func(numero, cufe, tipo string) FacturaCompra {
		return FacturaCompra{UUID: uuid.NewString(), ProveedorNIT: nit, ProveedorNombre: "Prov IT",
			NumeroFactura: numero, CUFE: cufe, FechaEmision: time.Now(), Moneda: "COP",
			Estado: "PENDIENTE", TipoDocumento: tipo, EmailMessageID: msg,
			Detalles: []FacturaCompraDetalle{{UUID: uuid.NewString(), Descripcion: "x", Cantidad: 1}}}
	}

	// Two documents of ONE email (multi-document ZIP) must both be saved.
	cufe1 := "cufe-" + uuid.NewString()
	if err := d.GuardarFacturaCompra(mk("FV-1", cufe1, "01")); err != nil {
		t.Fatalf("doc 1: %v", err)
	}
	if err := d.GuardarFacturaCompra(mk("NC-1", "", "91")); err != nil {
		t.Fatalf("doc 2 (same email, no CUFE): %v", err)
	}

	// Duplicate checks.
	if ok, _, err := d.ExisteFacturaCompraConDetalle(msg, cufe1, "FV-1", nit, "01"); err != nil || !ok {
		t.Fatalf("CUFE duplicate not detected: %v %v", ok, err)
	}
	if ok, _, err := d.ExisteFacturaCompraConDetalle(msg, "", "NC-1", nit, "91"); err != nil || !ok {
		t.Fatalf("no-CUFE duplicate not detected: %v %v", ok, err)
	}
	// A legacy row stored with the bare ID (before the "gmail:" prefix existed)
	// is still found when the incoming (prefixed) message is checked.
	legacy := mk("ND-7", "", "92")
	legacy.EmailMessageID = bareMessageID(msg)
	if err := d.GuardarFacturaCompra(legacy); err != nil {
		t.Fatalf("legacy row: %v", err)
	}
	if ok, _, _ := d.ExisteFacturaCompraConDetalle(msg, "", "ND-7", nit, "92"); !ok {
		t.Fatal("prefixed message ID must match the legacy bare-ID row")
	}
	// A different document in the same email is NOT a duplicate.
	if ok, _, _ := d.ExisteFacturaCompraConDetalle(msg, "", "NC-2", nit, "91"); ok {
		t.Fatal("another document of the same email reported as duplicate")
	}

	// Racing inserts report ErrFacturaCompraDuplicada instead of a DB error.
	if err := d.GuardarFacturaCompra(mk("FV-1", cufe1, "01")); !errors.Is(err, ErrFacturaCompraDuplicada) {
		t.Fatalf("CUFE race: want ErrFacturaCompraDuplicada, got %v", err)
	}
	if err := d.GuardarFacturaCompra(mk("NC-1", "", "91")); !errors.Is(err, ErrFacturaCompraDuplicada) {
		t.Fatalf("no-CUFE race: want ErrFacturaCompraDuplicada, got %v", err)
	}

	// The same document of the same email read with another CUFE (an earlier
	// parser read a different one) is the same document: found by the check
	// and rejected by the unique index of migration 16.
	if ok, _, err := d.ExisteFacturaCompraConDetalle(msg, "cufe-otro-"+uuid.NewString(), "FV-1", nit, "01"); err != nil || !ok {
		t.Fatalf("same email+number with another CUFE not detected: %v %v", ok, err)
	}
	if err := d.GuardarFacturaCompra(mk("FV-1", "cufe-otro-"+uuid.NewString(), "01")); !errors.Is(err, ErrFacturaCompraDuplicada) {
		t.Fatalf("same email+number with another CUFE: want ErrFacturaCompraDuplicada, got %v", err)
	}
	// The CUFE match wins over the email match when both exist.
	if got, _, _ := d.BuscarFacturaCompraExistente("gmail:otro-"+uuid.NewString(), cufe1, "FV-1", nit, "01"); got == "" {
		t.Fatal("CUFE match from another email not found")
	}

	var nullCufe int
	_ = d.DB.QueryRow(`SELECT COUNT(*) FROM facturas_compra WHERE proveedor_nit = $1 AND cufe IS NULL`, nit).Scan(&nullCufe)
	if nullCufe != 2 {
		t.Fatalf("missing CUFE must be stored as NULL, got %d NULL rows", nullCufe)
	}
}

func TestIntegrationSyncStatePersistsAcrossRestart(t *testing.T) {
	d := integrationDB(t)
	prov := "ittest" + uuid.NewString()[:6]
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM app_settings WHERE key LIKE $1`, prov+".%") })

	r := newMailSyncRunner(prov, "IT", d, 2)
	src := &blockingSource{refs: 3}
	if _, err := r.Run(SyncOptions{Modo: "hoy"}, "manual", func() (mailSource, error) { return src, nil }); err != nil {
		t.Fatal(err)
	}

	// "Restart": a fresh runner restores the last run and the watermark.
	r2 := newMailSyncRunner(prov, "IT", d, 2)
	r2.restore()
	s := r2.Snapshot()
	if s.Estado != syncEstadoCompletado || s.Duplicadas != 3 || s.Fin == "" || len(s.Log) == 0 {
		t.Fatalf("last run not restored: %+v", s)
	}
	if r2.LastSuccess().IsZero() {
		t.Fatal("watermark not restored")
	}

	// A run interrupted by a crash is reported as such after restart.
	r3 := newMailSyncRunner(prov, "IT", d, 2)
	r3.state = GmailSyncProgress{Running: true, Estado: syncEstadoEnCurso, Log: []SyncLogEntry{}}
	r3.persist()
	r4 := newMailSyncRunner(prov, "IT", d, 2)
	r4.restore()
	if st := r4.Snapshot(); st.Running || st.Estado != syncEstadoInterrumpido {
		t.Fatalf("interrupted run must be reported, got %+v", st)
	}
}
