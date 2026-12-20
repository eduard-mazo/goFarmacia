package backend

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"goFarmacia/internal/processor"

	"golang.org/x/oauth2"
	"google.golang.org/api/gmail/v1"
)

func mustLoc(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/Bogota")
	if err != nil {
		t.Skip("tzdata no disponible")
	}
	return loc
}

func withLocal(t *testing.T, loc *time.Location) {
	t.Helper()
	old := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = old })
}

func TestGraphFilterIsUTCAndOrderedForOrderBy(t *testing.T) {
	withLocal(t, mustLoc(t))
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.Local)

	got := graphMessagesFilter(SyncOptions{Modo: "rango", Desde: "2026-12-01", Hasta: "2026-12-15"}, now)
	want := "receivedDateTime ge 2026-12-01T05:00:00Z and receivedDateTime lt 2026-12-16T05:00:00Z and hasAttachments eq true"
	if got != want {
		t.Fatalf("rango:\n got %s\nwant %s", got, want)
	}

	got = graphMessagesFilter(SyncOptions{Modo: "completo"}, now)
	if !strings.HasPrefix(got, "receivedDateTime ge 1900-01-01T00:00:00Z") || !strings.HasSuffix(got, "hasAttachments eq true") {
		t.Fatalf("completo must lead with receivedDateTime: %s", got)
	}

	got = graphMessagesFilter(SyncOptions{Modo: "hoy"}, now)
	if got != "receivedDateTime ge 2026-12-20T05:00:00Z and hasAttachments eq true" {
		t.Fatalf("hoy: %s", got)
	}
}

func TestGmailQueryUsesEpochLocalDays(t *testing.T) {
	withLocal(t, mustLoc(t))
	g := &GmailService{}
	q := g.buildGmailQuery(SyncOptions{Modo: "rango", Desde: "2026-12-01", Hasta: "2026-12-15"})
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local).Unix() - 1
	to := time.Date(2026, 12, 16, 0, 0, 0, 0, time.Local).Unix()
	want := "has:attachment filename:zip after:" + itoa(from) + " before:" + itoa(to)
	if q != want {
		t.Fatalf("got %s want %s", q, want)
	}
	if q := g.buildGmailQuery(SyncOptions{Modo: "completo"}); q != "has:attachment filename:zip" {
		t.Fatalf("completo: %s", q)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestIncrementalOptions(t *testing.T) {
	if o := incrementalOptions(time.Time{}); o.Modo != "semana" {
		t.Fatalf("no watermark → semana, got %+v", o)
	}
	last := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	o := incrementalOptions(last)
	from, to := syncWindow(o, time.Now())
	if !to.IsZero() || !from.Equal(last.Add(-incrementalOverlap)) {
		t.Fatalf("incremental window wrong: %v %v", from, to)
	}
}

func TestValidateSyncOptions(t *testing.T) {
	ok := []SyncOptions{{Modo: "hoy"}, {Modo: "completo"}, {Modo: "rango", Desde: "2026-01-01"}}
	for _, o := range ok {
		if err := ValidateSyncOptions(o); err != nil {
			t.Fatalf("%+v: %v", o, err)
		}
	}
	bad := []SyncOptions{{Modo: "x"}, {Modo: "rango"}, {Modo: "rango", Desde: "2026-02-01", Hasta: "2026-01-01"}, {Modo: "rango", Desde: "01/02/2026"}, {Modo: "incremental"}}
	for _, o := range bad {
		if err := ValidateSyncOptions(o); err == nil {
			t.Fatalf("%+v should be rejected", o)
		}
	}
}

func TestCollectZipPartsFindsNested(t *testing.T) {
	msg := &gmail.MessagePart{
		MimeType: "multipart/mixed",
		Parts: []*gmail.MessagePart{
			{MimeType: "multipart/alternative", Parts: []*gmail.MessagePart{{MimeType: "text/plain"}}},
			{Filename: "factura.ZIP", Body: &gmail.MessagePartBody{AttachmentId: "a1"}},
			{MimeType: "message/rfc822", Parts: []*gmail.MessagePart{
				{Filename: "reenviada.zip", Body: &gmail.MessagePartBody{AttachmentId: "a2"}},
			}},
			{Filename: "otra.pdf", Body: &gmail.MessagePartBody{AttachmentId: "a3"}},
		},
	}
	parts := collectZipParts(msg)
	if len(parts) != 2 || parts[0].Body.AttachmentId != "a1" || parts[1].Body.AttachmentId != "a2" {
		t.Fatalf("got %d parts", len(parts))
	}
}

func TestUnzipRejectsOversizedEntries(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("ok.xml")
	_, _ = w.Write([]byte("<Invoice/>"))
	w, _ = zw.Create("bomb.xml")
	chunk := bytes.Repeat([]byte("A"), 1<<20)
	for i := 0; i < 21; i++ { // 21 MB > 20 MB entry limit
		_, _ = w.Write(chunk)
	}
	_ = zw.Close()

	res, err := processor.UnzipInMemoryAll(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.XMLFiles) != 1 || string(res.XMLFiles[0]) != "<Invoice/>" {
		t.Fatalf("expected only the small entry, got %d", len(res.XMLFiles))
	}
}

func TestIsReauthError(t *testing.T) {
	re := &oauth2.RetrieveError{Response: &http.Response{StatusCode: 400}, ErrorCode: "invalid_grant"}
	wrapped := errors.Join(errors.New("Get https://...: oauth2: cannot fetch token"), re)
	if !isReauthError(wrapped) {
		t.Fatal("invalid_grant must require re-auth")
	}
	if isReauthError(&httpStatusError{Status: 503}) {
		t.Fatal("503 is transient")
	}
	if !isReauthError(&reauthError{msg: "x"}) {
		t.Fatal("reauthError")
	}
}

func TestWithRetryRetriesTransientOnly(t *testing.T) {
	calls := 0
	err := withRetry(context.Background(), func() error {
		calls++
		if calls < 2 {
			return &httpStatusError{Status: 429, RetryAfter: 10 * time.Millisecond}
		}
		return nil
	})
	if err != nil || calls != 2 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
	calls = 0
	_ = withRetry(context.Background(), func() error { calls++; return &httpStatusError{Status: 400} })
	if calls != 1 {
		t.Fatalf("400 must not be retried, calls=%d", calls)
	}
}

// ── token store ──────────────────────────────────────────────────────────────

type fakeSource struct {
	mu   sync.Mutex
	n    int
	tok  *oauth2.Token
	errs error
}

func (f *fakeSource) Token() (*oauth2.Token, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	if f.errs != nil {
		return nil, f.errs
	}
	return f.tok, nil
}

func TestSavingTokenSourceKeepsRefreshToken(t *testing.T) {
	dir := t.TempDir()
	store := newTokenStore(filepath.Join(dir, "tok.json"))
	inner := &fakeSource{tok: &oauth2.Token{AccessToken: "new", Expiry: time.Now().Add(time.Hour)}}
	s := &savingTokenSource{inner: inner, last: "old", refresh: "R1", save: store.persistRefreshed}
	tok, err := s.Token()
	if err != nil || tok.RefreshToken != "R1" {
		t.Fatalf("refresh token lost: %+v %v", tok, err)
	}
	saved, err := store.Load()
	if err != nil || saved.AccessToken != "new" || saved.RefreshToken != "R1" {
		t.Fatalf("persisted token wrong: %+v %v", saved, err)
	}
	info, _ := os.Stat(store.path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode %v", info.Mode().Perm())
	}
}

func TestTokenStoreCorruptFileIsClearError(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tok.json")
	_ = os.WriteFile(p, []byte("{trunc"), 0o600)
	if _, err := newTokenStore(p).Load(); err == nil || !strings.Contains(err.Error(), "vuelve a conectar") {
		t.Fatalf("expected re-connect hint, got %v", err)
	}
}

// ── runner ───────────────────────────────────────────────────────────────────

type blockingSource struct {
	release chan struct{}
	refs    int
	fatalAt int
	seen    atomic.Int32
}

func (b *blockingSource) ListMessages(ctx context.Context, _ SyncOptions, onFound func(int)) ([]mailMessageRef, error) {
	refs := make([]mailMessageRef, b.refs)
	for i := range refs {
		refs[i] = mailMessageRef{ID: string(rune('a' + i))}
	}
	onFound(len(refs))
	return refs, nil
}

func (b *blockingSource) ProcessMessage(ctx context.Context, ref mailMessageRef) msgProcessResult {
	n := int(b.seen.Add(1))
	if b.release != nil {
		select {
		case <-b.release:
		case <-ctx.Done():
			return msgProcessResult{}
		}
	}
	if b.fatalAt > 0 && n == b.fatalAt {
		return msgProcessResult{fatal: &reauthError{msg: "invalid_grant"}}
	}
	return msgProcessResult{duplicadas: 1}
}

// newTestRunner builds a runner whose persistence is a no-op (nil DB is not
// usable), by swapping in a Db with no connection and tolerating its errors.
func newTestRunner(t *testing.T) *mailSyncRunner {
	t.Helper()
	db := GetDbInstance()
	if db.DB != nil {
		t.Skip("test requires no live DB connection")
	}
	return newMailSyncRunner("test", "Test", db, 3)
}

func TestRunnerSingleFlightAndCancel(t *testing.T) {
	r := newTestRunner(t)
	src := &blockingSource{release: make(chan struct{}), refs: 5}
	newSrc := func() (mailSource, error) { return src, nil }

	st, err := r.Start(SyncOptions{Modo: "hoy"}, "manual", newSrc)
	if err != nil || !st.Running {
		t.Fatalf("start: %+v %v", st, err)
	}
	if _, err := r.Start(SyncOptions{Modo: "hoy"}, "manual", newSrc); !errors.Is(err, ErrSyncEnCurso) {
		t.Fatalf("second start must fail with ErrSyncEnCurso, got %v", err)
	}
	if !r.Cancel() {
		t.Fatal("cancel should report a running sync")
	}
	waitFor(t, func() bool { return !r.IsRunning() })
	final := r.Snapshot()
	if final.Estado != syncEstadoCancelado || final.Fin == "" {
		t.Fatalf("expected cancelado, got %+v", final)
	}
	if !r.LastSuccess().IsZero() {
		t.Fatal("a cancelled run must not advance the watermark")
	}
	// A new run can start after the previous one ended.
	close(src.release)
	if _, err := r.Run(SyncOptions{Modo: "hoy"}, "auto", newSrc); err != nil {
		t.Fatal(err)
	}
	if s := r.Snapshot(); s.Estado != syncEstadoCompletado || s.Duplicadas != 5 || r.LastSuccess().IsZero() {
		t.Fatalf("expected clean completion, got %+v", s)
	}
}

func TestRunnerReauthStopsRun(t *testing.T) {
	r := newTestRunner(t)
	var flagged atomic.Bool
	r.onReauth = func(string) { flagged.Store(true) }
	src := &blockingSource{refs: 50, fatalAt: 2}
	if _, err := r.Run(SyncOptions{Modo: "hoy"}, "manual", func() (mailSource, error) { return src, nil }); err != nil {
		t.Fatal(err)
	}
	s := r.Snapshot()
	if s.Estado != syncEstadoError || !s.ReautenticacionRequerida || !flagged.Load() {
		t.Fatalf("expected reauth error, got %+v", s)
	}
	if int(src.seen.Load()) >= 50 {
		t.Fatalf("run should stop early, processed %d", src.seen.Load())
	}
}

func TestAutoSyncDaemonToggleNoLeak(t *testing.T) {
	db := GetDbInstance()
	if db.DB != nil {
		t.Skip("test requires no live DB connection")
	}
	var runs atomic.Int32
	d := &autoSyncDaemon{settingKey: "test.auto", period: 5 * time.Millisecond, db: db,
		canRun: func() bool { return true }, runOnce: func() { runs.Add(1) }}
	for i := 0; i < 20; i++ {
		d.setEnabled(true)
		d.setEnabled(false)
	}
	d.mu.Lock()
	d.enabled = true
	d.mu.Unlock()
	d.ensure(time.Millisecond)
	waitFor(t, func() bool { return runs.Load() >= 2 })
	d.halt()
	if _, looping, _ := d.status(); looping {
		t.Fatal("halt must stop the loop")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timeout waiting for condition")
}

// panicSource panics on one message; the run must survive and report it.
type panicSource struct {
	refs  int
	seen  atomic.Int32
	boomN int
}

func (p *panicSource) ListMessages(_ context.Context, _ SyncOptions, onFound func(int)) ([]mailMessageRef, error) {
	refs := make([]mailMessageRef, p.refs)
	for i := range refs {
		refs[i] = mailMessageRef{ID: fmt.Sprint(i), Subject: fmt.Sprint("msg ", i)}
	}
	onFound(len(refs))
	return refs, nil
}

func (p *panicSource) ProcessMessage(_ context.Context, ref mailMessageRef) msgProcessResult {
	p.seen.Add(1)
	if ref.ID == fmt.Sprint(p.boomN) {
		panic("boom")
	}
	return msgProcessResult{duplicadas: 1}
}

func TestRunnerWorkerPanicIsContained(t *testing.T) {
	r := newTestRunner(t)
	src := &panicSource{refs: 10, boomN: 3}
	res, err := r.Run(SyncOptions{Modo: "hoy"}, "manual", func() (mailSource, error) { return src, nil })
	if err != nil {
		t.Fatal(err)
	}
	if src.seen.Load() != 10 || res.Duplicadas != 9 || len(res.Errores) != 1 || !strings.Contains(res.Errores[0], "boom") {
		t.Fatalf("seen=%d result=%+v", src.seen.Load(), res)
	}
	if s := r.Snapshot(); s.Estado != syncEstadoCompletado || s.Running {
		t.Fatalf("estado final: %+v", s)
	}
}
