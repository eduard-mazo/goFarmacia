package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/api/googleapi"
)

// ─────────────────────────────────────────────────────────────────────────────
// Shared engine for importing DIAN invoices from a mailbox (Gmail, Outlook).
//
// The sync runs on the SERVER, independent of any browser tab: closing the
// window, switching tabs or reloading the page does not stop it. The state of
// the current/last run lives here (and in app_settings), so any client can
// ask "what is happening?" at any time via GetSyncProgress and re-attach.
//
//   - mailSyncRunner: single-flight runs (one at a time per provider), live
//     progress, cancellation, last-run state persisted across restarts.
//   - autoSyncDaemon: periodic background sync that resumes from the last
//     successful run instead of only looking at "today".
// ─────────────────────────────────────────────────────────────────────────────

// ErrSyncEnCurso is returned when a sync is requested while one is running.
var ErrSyncEnCurso = errors.New("ya hay una sincronización en curso")

const (
	syncLiveLogLimit      = 300 // log lines kept in memory for the UI
	syncPersistedLogLimit = 100 // log lines persisted with the last run
	syncPersistEvery      = 50  // persist the running state every N messages
	// incrementalOverlap re-reads a little before the last successful run so
	// mail indexed late is not missed; duplicates are skipped by CUFE.
	incrementalOverlap = 2 * time.Hour
)

// Sync states (GmailSyncProgress.Estado).
const (
	syncEstadoEnCurso      = "en_curso"
	syncEstadoCompletado   = "completado"
	syncEstadoError        = "error"
	syncEstadoCancelado    = "cancelado"
	syncEstadoInterrumpido = "interrumpido"
)

// mailMessageRef is one candidate message found by the listing phase.
type mailMessageRef struct {
	ID      string
	Subject string
}

// mailSource is one authenticated mailbox connection, created per run.
type mailSource interface {
	ListMessages(ctx context.Context, opts SyncOptions, onFound func(n int)) ([]mailMessageRef, error)
	ProcessMessage(ctx context.Context, ref mailMessageRef) msgProcessResult
}

// mailSyncRunner owns the sync state of one provider.
type mailSyncRunner struct {
	provider string // "gmail" | "outlook" (event + setting prefix)
	label    string // "Gmail" | "Microsoft" (messages)
	db       *Db
	workers  int

	runMu sync.Mutex // held for the whole run; TryLock gives single-flight

	mu          sync.Mutex // guards everything below
	state       GmailSyncProgress
	cancel      context.CancelCauseFunc
	lastSuccess time.Time // start time of the last run that completed cleanly

	// onReauth is called when the refresh token is rejected (invalid_grant…).
	onReauth func(msg string)
}

func newMailSyncRunner(provider, label string, db *Db, workers int) *mailSyncRunner {
	return &mailSyncRunner{provider: provider, label: label, db: db, workers: workers}
}

func (r *mailSyncRunner) key(k string) string { return r.provider + ".sync." + k }

// restore loads the last run and the last successful sync from app_settings.
// A run that was still "en_curso" when the server stopped is reported as
// interrupted. Called from Startup (the DB is reachable there).
func (r *mailSyncRunner) restore() {
	var st GmailSyncProgress
	if raw, err := r.db.GetSetting(r.key("lastRun")); err == nil && raw != "" {
		if json.Unmarshal([]byte(raw), &st) == nil {
			if st.Running || st.Estado == syncEstadoEnCurso {
				st.Running = false
				st.Fase = ""
				st.Estado = syncEstadoInterrumpido
				if st.Error == "" {
					st.Error = "El servidor se detuvo durante la sincronización"
				}
			}
		}
	}
	var last time.Time
	if raw, err := r.db.GetSetting(r.key("lastSuccess")); err == nil && raw != "" {
		last, _ = time.Parse(time.RFC3339, raw)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state.Running { // a run started before restore — keep the live state
		return
	}
	st.Proveedor = r.provider
	if !last.IsZero() {
		st.UltimaExitosa = last.Format(time.RFC3339)
	}
	if st.Log == nil {
		st.Log = []SyncLogEntry{}
	}
	r.state = st
	r.lastSuccess = last
}

// Snapshot returns a copy of the current state, safe to serialise.
func (r *mailSyncRunner) Snapshot() GmailSyncProgress {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.state
	st.Log = append([]SyncLogEntry(nil), r.state.Log...)
	if st.Log == nil {
		st.Log = []SyncLogEntry{}
	}
	st.Proveedor = r.provider
	return st
}

// IsRunning reports whether a sync is in progress.
func (r *mailSyncRunner) IsRunning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.Running
}

// LastSuccess is the start time of the last cleanly completed run.
func (r *mailSyncRunner) LastSuccess() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastSuccess
}

// LastFinished is when the last run (any outcome) ended.
func (r *mailSyncRunner) LastFinished() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, _ := time.Parse(time.RFC3339, r.state.Fin)
	return t
}

// Cancel asks the running sync to stop. Returns false if nothing is running.
func (r *mailSyncRunner) Cancel() bool {
	r.mu.Lock()
	cancel := r.cancel
	running := r.state.Running
	r.mu.Unlock()
	if !running || cancel == nil {
		return false
	}
	cancel(errSyncCancelado)
	return true
}

var errSyncCancelado = errors.New("cancelada por el usuario")

// Start launches a sync in the background and returns its initial state, or
// ErrSyncEnCurso (with the running state) if one is already in progress.
func (r *mailSyncRunner) Start(opts SyncOptions, origen string, newSource func() (mailSource, error)) (GmailSyncProgress, error) {
	ctx, err := r.begin(opts, origen)
	if err != nil {
		return r.Snapshot(), err
	}
	go r.execute(ctx, opts, newSource)
	return r.Snapshot(), nil
}

// Run performs a sync synchronously (used by the auto-sync daemon).
func (r *mailSyncRunner) Run(opts SyncOptions, origen string, newSource func() (mailSource, error)) (SyncResult, error) {
	ctx, err := r.begin(opts, origen)
	if err != nil {
		return SyncResult{}, err
	}
	return r.execute(ctx, opts, newSource), nil
}

func (r *mailSyncRunner) begin(opts SyncOptions, origen string) (context.Context, error) {
	if !r.runMu.TryLock() {
		return nil, ErrSyncEnCurso
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	now := time.Now()
	r.mu.Lock()
	r.cancel = cancel
	ultima := ""
	if !r.lastSuccess.IsZero() {
		ultima = r.lastSuccess.Format(time.RFC3339)
	}
	r.state = GmailSyncProgress{
		Proveedor:     r.provider,
		RunID:         uuid.NewString(),
		Running:       true,
		Estado:        syncEstadoEnCurso,
		Fase:          "conectando",
		Modo:          opts.Modo,
		Desde:         opts.Desde,
		Hasta:         opts.Hasta,
		Origen:        origen,
		Inicio:        now.Format(time.RFC3339),
		UltimaExitosa: ultima,
		Log:           []SyncLogEntry{},
	}
	r.mu.Unlock()
	r.persist()
	EventBus.Emit(r.provider+":sync:start", r.Snapshot())
	return ctx, nil
}

func (r *mailSyncRunner) log(nivel, msg string) {
	entry := SyncLogEntry{Nivel: nivel, Mensaje: msg, Ts: time.Now().Format("15:04:05")}
	r.mu.Lock()
	r.state.Log = append(r.state.Log, entry)
	if len(r.state.Log) > syncLiveLogLimit {
		r.state.Log = r.state.Log[len(r.state.Log)-syncLiveLogLimit:]
	}
	r.mu.Unlock()
	EventBus.Emit(r.provider+":sync:log", entry)
	// Errors also go to the server log: the in-memory log keeps only the last
	// lines, so a long run would otherwise lose them.
	if nivel == "error" && r.db != nil && r.db.Log != nil {
		r.db.Log.Warnf("[%s sync] %s", r.label, msg)
	}
}

func (r *mailSyncRunner) update(fn func(st *GmailSyncProgress)) {
	r.mu.Lock()
	fn(&r.state)
	r.mu.Unlock()
}

// persist stores the current state (log trimmed) as the provider's last run.
func (r *mailSyncRunner) persist() {
	st := r.Snapshot()
	if len(st.Log) > syncPersistedLogLimit {
		st.Log = st.Log[len(st.Log)-syncPersistedLogLimit:]
	}
	data, err := json.Marshal(st)
	if err != nil {
		return
	}
	if err := r.db.SetSetting(r.key("lastRun"), string(data)); err != nil {
		r.db.Log.Warnf("[%s sync] no se pudo guardar el estado: %v", r.label, err)
	}
}

// execute runs the two-phase pipeline (list → parallel processing) and
// finalises the state. It always releases runMu.
func (r *mailSyncRunner) execute(ctx context.Context, opts SyncOptions, newSource func() (mailSource, error)) (result SyncResult) {
	result = SyncResult{Errores: []string{}, Log: []SyncLogEntry{}}
	startedAt := time.Now()
	var fatal error

	defer func() {
		if p := recover(); p != nil {
			fatal = fmt.Errorf("error interno: %v", p)
			r.db.Log.Errorf("[%s sync] panic: %v", r.label, p)
		}
		r.finish(ctx, startedAt, &result, fatal)
		r.runMu.Unlock()
	}()

	src, err := newSource()
	if err != nil {
		fatal = err
		return
	}

	r.update(func(st *GmailSyncProgress) { st.Fase = "recolectando" })
	if opts.Modo == "xml" {
		r.log("info", "Buscando documentos sin XML archivado o leídos con un lector anterior…")
	} else {
		r.log("info", fmt.Sprintf("Modo: %s — buscando correos con facturas en %s…", describeSyncModo(opts), r.label))
	}

	refs, err := src.ListMessages(ctx, opts, func(n int) {
		r.update(func(st *GmailSyncProgress) { st.Total = n })
	})
	if err != nil {
		fatal = err
		return
	}
	result.Total = len(refs)
	r.update(func(st *GmailSyncProgress) { st.Total = len(refs) })

	if len(refs) == 0 {
		if opts.Modo == "xml" {
			r.log("ok", "No hay documentos pendientes: todos tienen su XML archivado y están al día")
		} else {
			r.log("warn", "Sin correos con adjunto ZIP en el rango seleccionado")
		}
		return
	}

	if opts.Modo == "xml" {
		r.log("info", fmt.Sprintf("%d pendientes (correos por descargar y documentos por reprocesar) — %d workers…", len(refs), r.workers))
	} else {
		r.log("info", fmt.Sprintf("%d correos encontrados — procesando con %d workers…", len(refs), r.workers))
	}
	r.update(func(st *GmailSyncProgress) { st.Fase = "procesando" })

	// ── parallel worker pool ──────────────────────────────────────────────
	runCtx, stopWorkers := context.WithCancelCause(ctx)
	defer stopWorkers(nil)

	jobs := make(chan mailMessageRef)
	resultCh := make(chan msgProcessResult, r.workers*2)
	var wg sync.WaitGroup
	for i := 0; i < r.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ref := range jobs {
				mr := processSafely(runCtx, src, ref, r.db, r.label)
				resultCh <- mr
				if mr.fatal != nil {
					stopWorkers(mr.fatal) // e.g. refresh token revoked: stop everything
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, ref := range refs {
			select {
			case <-runCtx.Done():
				return
			case jobs <- ref:
			}
		}
	}()
	go func() { wg.Wait(); close(resultCh) }()

	for mr := range resultCh {
		result.Nuevas += mr.nuevas
		result.Duplicadas += mr.duplicadas
		result.XMLArchivados += mr.xmlArchivados
		result.Reprocesadas += mr.reprocesadas
		for _, l := range mr.logs {
			r.log(l.Nivel, l.Mensaje)
		}
		if mr.errMsg != "" && mr.fatal == nil {
			result.Errores = append(result.Errores, mr.errMsg)
			r.log("error", "✗ "+mr.errMsg)
		}
		if mr.fatal != nil && fatal == nil {
			fatal = mr.fatal
		}
		var procesados int
		r.update(func(st *GmailSyncProgress) {
			st.Procesados++
			procesados = st.Procesados
			st.Nuevas = result.Nuevas
			st.Duplicadas = result.Duplicadas
			st.XMLArchivados = result.XMLArchivados
			st.Reprocesadas = result.Reprocesadas
			st.Errores = len(result.Errores)
			if mr.ultimoNro != "" {
				st.UltimoNro = mr.ultimoNro
			}
		})
		// Persist the counters now and then, so a restart in the middle of a
		// long run still shows how far it got.
		if procesados%syncPersistEvery == 0 {
			r.persist()
		}
	}

	if result.Nuevas > 0 {
		if n, err := r.db.SincronizarProveedoresDesdeFacturas(); err == nil && n > 0 {
			r.log("info", fmt.Sprintf("Proveedores: %d registros actualizados", n))
		}
	}
	return
}

// processSafely runs one message and turns a panic (e.g. a malformed document
// hitting a parser bug) into a per-message error, so one bad email cannot
// bring the whole server down from a worker goroutine.
func processSafely(ctx context.Context, src mailSource, ref mailMessageRef, db *Db, label string) (mr msgProcessResult) {
	defer func() {
		if p := recover(); p != nil {
			db.Log.Errorf("[%s sync] panic procesando %s: %v\n%s", label, ref.ID, p, debug.Stack())
			mr = msgProcessResult{errMsg: fmt.Sprintf("error interno procesando %q: %v", ref.Subject, p)}
		}
	}()
	return src.ProcessMessage(ctx, ref)
}

// finish computes the final state, persists it and notifies listeners.
func (r *mailSyncRunner) finish(ctx context.Context, startedAt time.Time, result *SyncResult, fatal error) {
	estado := syncEstadoCompletado
	errMsg := ""
	reauth := false

	cause := context.Cause(ctx)
	switch {
	case errors.Is(cause, errSyncCancelado):
		estado = syncEstadoCancelado
		errMsg = "Sincronización cancelada"
		r.log("warn", "⏹ Sincronización cancelada — lo ya importado se conserva")
	case fatal != nil && isReauthError(fatal):
		estado = syncEstadoError
		reauth = true
		errMsg = reauthMessage(r.label, fatal)
		r.log("error", errMsg)
	case fatal != nil:
		estado = syncEstadoError
		errMsg = fatal.Error()
		r.log("error", "Error: "+errMsg)
	}
	if fatal != nil {
		result.Errores = append(result.Errores, errMsg)
	}

	if estado == syncEstadoCompletado {
		resumen := fmt.Sprintf("Listo — %d revisados · %d nuevas · %d duplicadas · %d errores",
			result.Total, result.Nuevas, result.Duplicadas, len(result.Errores))
		if result.XMLArchivados > 0 {
			resumen += fmt.Sprintf(" · %d XML archivados (%d reprocesados)", result.XMLArchivados, result.Reprocesadas)
		}
		r.log("ok", resumen)
	}

	// Advance the incremental watermark only on a clean run: if any message
	// failed, the next automatic run re-reads the same window and retries it.
	clean := estado == syncEstadoCompletado && len(result.Errores) == 0
	now := time.Now()
	r.mu.Lock()
	if r.cancel != nil {
		defer r.cancel(nil) // release the context's resources
	}
	r.cancel = nil
	if clean {
		r.lastSuccess = startedAt
		r.state.UltimaExitosa = startedAt.Format(time.RFC3339)
	}
	r.state.Running = false
	r.state.Fase = ""
	r.state.Estado = estado
	r.state.Error = errMsg
	r.state.ReautenticacionRequerida = reauth
	r.state.Fin = now.Format(time.RFC3339)
	r.state.Total = max(r.state.Total, result.Total)
	r.state.Nuevas = result.Nuevas
	r.state.Duplicadas = result.Duplicadas
	r.state.XMLArchivados = result.XMLArchivados
	r.state.Reprocesadas = result.Reprocesadas
	r.state.Errores = len(result.Errores)
	r.mu.Unlock()

	if clean {
		_ = r.db.SetSetting(r.key("lastSuccess"), startedAt.Format(time.RFC3339))
	}
	r.persist()

	if reauth && r.onReauth != nil {
		r.onReauth(errMsg)
	}

	result.Log = r.Snapshot().Log
	result.Estado = estado
	EventBus.Emit(r.provider+":sync:result", *result)
}

// describeSyncModo renders the sync window for the log.
func describeSyncModo(opts SyncOptions) string {
	switch opts.Modo {
	case "hoy":
		return "hoy"
	case "semana":
		return "últimos 7 días"
	case "mes":
		return "último mes"
	case "rango":
		return fmt.Sprintf("rango %s → %s", orDash(opts.Desde), orDash(opts.Hasta))
	case "xml":
		return "recuperar XML faltantes y reprocesar"
	case "incremental":
		if opts.Desde != "" {
			return "desde " + opts.Desde
		}
		return "incremental"
	default:
		return "historial completo"
	}
}

func orDash(s string) string {
	if s == "" {
		return "…"
	}
	return s
}

// ValidateSyncOptions checks a client-supplied SyncOptions.
func ValidateSyncOptions(opts SyncOptions) error {
	switch opts.Modo {
	case "hoy", "semana", "mes", "completo":
		return nil
	case "rango":
		var d, h time.Time
		var err error
		if opts.Desde == "" && opts.Hasta == "" {
			return fmt.Errorf("el rango requiere al menos una fecha")
		}
		if opts.Desde != "" {
			if d, err = time.ParseInLocation("2006-01-02", opts.Desde, time.Local); err != nil {
				return fmt.Errorf("fecha 'desde' inválida")
			}
		}
		if opts.Hasta != "" {
			if h, err = time.ParseInLocation("2006-01-02", opts.Hasta, time.Local); err != nil {
				return fmt.Errorf("fecha 'hasta' inválida")
			}
		}
		if !d.IsZero() && !h.IsZero() && h.Before(d) {
			return fmt.Errorf("la fecha 'hasta' es anterior a 'desde'")
		}
		return nil
	default:
		return fmt.Errorf("modo de sincronización desconocido: %q", opts.Modo)
	}
}

// syncWindow converts SyncOptions into an absolute [from, to) window in local
// time. Zero values mean "unbounded". Shared by Gmail and Outlook so both
// providers interpret the modes identically.
func syncWindow(opts SyncOptions, now time.Time) (from, to time.Time) {
	now = now.In(time.Local)
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	switch opts.Modo {
	case "hoy":
		return midnight, time.Time{}
	case "semana":
		return midnight.AddDate(0, 0, -7), time.Time{}
	case "mes":
		return midnight.AddDate(0, -1, 0), time.Time{}
	case "rango":
		if opts.Desde != "" {
			if t, err := time.ParseInLocation("2006-01-02", opts.Desde, time.Local); err == nil {
				from = t
			}
		}
		if opts.Hasta != "" {
			if t, err := time.ParseInLocation("2006-01-02", opts.Hasta, time.Local); err == nil {
				to = t.AddDate(0, 0, 1) // inclusive end day
			}
		}
		return from, to
	case "incremental":
		if opts.Desde != "" {
			if t, err := time.Parse(time.RFC3339, opts.Desde); err == nil {
				return t, time.Time{}
			}
		}
		return midnight.AddDate(0, 0, -7), time.Time{}
	default: // completo
		return time.Time{}, time.Time{}
	}
}

// incrementalOptions builds the auto-sync window: from the last clean run
// (minus a small overlap), or the last 7 days if there was none.
func incrementalOptions(lastSuccess time.Time) SyncOptions {
	if lastSuccess.IsZero() {
		return SyncOptions{Modo: "semana"}
	}
	return SyncOptions{Modo: "incremental", Desde: lastSuccess.Add(-incrementalOverlap).Format(time.RFC3339)}
}

// ── Retry helper ──────────────────────────────────────────────────────────────

// httpStatusError is a non-2xx response from a REST API (Microsoft Graph).
type httpStatusError struct {
	Status     int
	Body       string
	RetryAfter time.Duration
}

func (e *httpStatusError) Error() string {
	body := e.Body
	if len(body) > 300 {
		body = body[:300] + "…"
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, body)
}

// withRetry runs fn with exponential backoff on throttling and transient
// errors (429, 5xx, rate-limit 403, network timeouts). Auth errors and other
// 4xx are returned immediately.
func withRetry(ctx context.Context, fn func() error) error {
	const maxAttempts = 5
	backoff := time.Second
	for attempt := 1; ; attempt++ {
		err := fn()
		if err == nil || attempt >= maxAttempts || isReauthError(err) {
			return err
		}
		wait, retry := retryDelay(err, backoff)
		if !retry {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		backoff *= 2
	}
}

func retryDelay(err error, backoff time.Duration) (time.Duration, bool) {
	var ge *googleapi.Error
	if errors.As(err, &ge) {
		switch ge.Code {
		case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
			http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return backoff, true
		case http.StatusForbidden:
			for _, e := range ge.Errors {
				if e.Reason == "rateLimitExceeded" || e.Reason == "userRateLimitExceeded" {
					return backoff, true
				}
			}
		}
		return 0, false
	}
	var he *httpStatusError
	if errors.As(err, &he) {
		switch he.Status {
		case http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusGatewayTimeout,
			http.StatusInternalServerError, http.StatusBadGateway:
			if he.RetryAfter > 0 && he.RetryAfter < 2*time.Minute {
				return he.RetryAfter, true
			}
			return backoff, true
		}
		return 0, false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return backoff, true
	}
	if strings.Contains(err.Error(), "connection reset") || strings.Contains(err.Error(), "EOF") {
		return backoff, true
	}
	return 0, false
}

// ── Auto-sync daemon ──────────────────────────────────────────────────────────

// autoSyncDaemon runs one background sync every period while enabled.
// It owns its goroutine via a per-loop stop channel, so toggling it on/off
// repeatedly never leaks goroutines or races on shared fields.
type autoSyncDaemon struct {
	settingKey string
	period     time.Duration
	db         *Db
	canRun     func() bool // e.g. authenticated and no re-auth pending
	runOnce    func()      // blocking sync

	mu      sync.Mutex
	enabled bool
	stop    chan struct{}
	next    time.Time
}

// restore reads the persisted flag and starts the loop if enabled.
func (d *autoSyncDaemon) restore(firstDelay time.Duration) {
	if val, err := d.db.GetSetting(d.settingKey); err == nil && val == "true" {
		d.mu.Lock()
		d.enabled = true
		d.mu.Unlock()
		d.ensure(firstDelay)
	}
}

// setEnabled toggles and persists the flag.
func (d *autoSyncDaemon) setEnabled(enabled bool) {
	d.mu.Lock()
	d.enabled = enabled
	d.mu.Unlock()
	val := "false"
	if enabled {
		val = "true"
	}
	_ = d.db.SetSetting(d.settingKey, val)
	if enabled {
		d.ensure(10 * time.Second) // catch up soon after being enabled
	} else {
		d.halt()
	}
}

// ensure starts the loop if enabled, runnable and not already running.
func (d *autoSyncDaemon) ensure(firstDelay time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.enabled || d.stop != nil || !d.canRun() {
		return
	}
	stop := make(chan struct{})
	d.stop = stop
	d.next = time.Now().Add(firstDelay)
	go d.loop(stop, firstDelay)
}

// halt stops the loop (a sync already in progress finishes normally).
func (d *autoSyncDaemon) halt() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stop != nil {
		close(d.stop)
		d.stop = nil
	}
	d.next = time.Time{}
}

func (d *autoSyncDaemon) loop(stop chan struct{}, firstDelay time.Duration) {
	timer := time.NewTimer(firstDelay)
	defer timer.Stop()
	for {
		select {
		case <-stop:
			return
		case <-timer.C:
		}
		d.mu.Lock()
		enabled := d.enabled
		d.mu.Unlock()
		if enabled && d.canRun() {
			d.runOnce()
		}
		d.mu.Lock()
		if d.stop == stop {
			d.next = time.Now().Add(d.period)
		}
		d.mu.Unlock()
		timer.Reset(d.period) // period counts from the END of a run: no overlap
	}
}

// status returns (enabled, looping, next run).
func (d *autoSyncDaemon) status() (bool, bool, time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.enabled, d.stop != nil, d.next
}
