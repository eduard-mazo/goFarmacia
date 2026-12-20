package backend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"goFarmacia/internal/processor"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

const (
	gmailCallbackPort    = 8094
	gmailCallbackPath    = "/gmail/oauth2/callback"
	gmailSyncWorkers     = 5 // concurrent message-processing goroutines
	gmailAutoSyncPeriod  = 30 * time.Minute
	gmailAutoSyncSetting = "gmail.autoSync"
	gmailAuthErrSetting  = "gmail.authError"
	// maxMailAttachmentSize skips oversized "ZIP" attachments (a DIAN invoice
	// ZIP is a few hundred KB; providers cap attachments at ~25-35 MB anyway).
	maxMailAttachmentSize = 30 << 20
)

// GmailService handles Gmail OAuth2 auth and DIAN electronic invoice synchronization.
type GmailService struct {
	db        *Db
	configDir string
	tokens    *tokenStore
	sync      *mailSyncRunner
	auto      *autoSyncDaemon

	authMu  sync.Mutex
	authErr string // non-empty when the refresh token was rejected (needs re-auth)
}

// GmailAutoSyncState reports the auto-sync daemon state to the frontend.
type GmailAutoSyncState struct {
	Enabled       bool   `json:"enabled"`
	Running       bool   `json:"running"`
	Authenticated bool   `json:"authenticated"`
	NextSync      string `json:"nextSync"`
	LastSync      string `json:"lastSync"`
	SyncEnCurso   bool   `json:"syncEnCurso"`
}

// GmailAuthStatus reports the current authentication state to the frontend.
type GmailAuthStatus struct {
	Authenticated bool   `json:"authenticated"`
	CredPresent   bool   `json:"credPresent"`
	TokenPresent  bool   `json:"tokenPresent"`
	ConfigDir     string `json:"configDir"`
	// AuthError is set when the stored refresh token was rejected (revoked,
	// expired, password changed…). The account must be connected again.
	AuthError string `json:"authError"`
}

// CredencialesInfo holds the safe-to-display fields of credentials.json.
type CredencialesInfo struct {
	Exists    bool   `json:"Exists"`
	Path      string `json:"Path"`
	ProjectID string `json:"ProjectID"`
	ClientID  string `json:"ClientID"`
}

// SyncOptions controls the scope of a mailbox synchronization run.
type SyncOptions struct {
	// Modo: "hoy" | "semana" | "mes" | "rango" | "completo"
	// ("incremental" is used internally by the auto-sync daemon).
	Modo  string `json:"modo"`
	Desde string `json:"desde"` // YYYY-MM-DD for "rango"; RFC3339 for "incremental"
	Hasta string `json:"hasta"` // YYYY-MM-DD (only used when Modo == "rango")
}

// SyncLogEntry is one line in the real-time sync log sent to the frontend.
type SyncLogEntry struct {
	Nivel   string `json:"nivel"` // "info" | "ok" | "warn" | "error"
	Mensaje string `json:"mensaje"`
	Ts      string `json:"ts"`
}

// SyncResult summarizes one synchronization run.
type SyncResult struct {
	Total      int            `json:"total"`
	Nuevas     int            `json:"nuevas"`
	Duplicadas int            `json:"duplicadas"`
	// XML archived for documents imported before the XML was kept, and those
	// documents reprocessed with the current parser.
	XMLArchivados int      `json:"xmlArchivados"`
	Reprocesadas  int      `json:"reprocesadas"`
	Errores    []string       `json:"errores"`
	Log        []SyncLogEntry `json:"log"`
	Estado     string         `json:"estado"` // completado | error | cancelado
}

// GmailSyncProgress is the state of the current — or, when Running is false,
// the last — sync run of a provider. It is kept on the server (and persisted
// in app_settings), so the UI can be closed and reopened at any time and still
// show the real state. Shared by Gmail and Outlook.
type GmailSyncProgress struct {
	Proveedor  string `json:"proveedor"` // "gmail" | "outlook"
	RunID      string `json:"runId"`
	Running    bool   `json:"running"`
	Estado     string `json:"estado"` // "" | en_curso | completado | error | cancelado | interrumpido
	Fase       string `json:"fase"`   // conectando | recolectando | procesando | ""
	Modo       string `json:"modo"`
	Desde      string `json:"desde"`
	Hasta      string `json:"hasta"`
	Origen     string `json:"origen"`     // manual | auto
	Inicio     string `json:"inicio"`     // RFC3339
	Fin        string `json:"fin"`        // RFC3339 ("" while running)
	Total      int    `json:"total"`      // messages found
	Procesados int    `json:"procesados"` // messages fully processed
	Nuevas     int    `json:"nuevas"`
	Duplicadas int    `json:"duplicadas"`
	Errores    int    `json:"errores"`
	// XMLArchivados / Reprocesadas: see SyncResult.
	XMLArchivados int `json:"xmlArchivados"`
	Reprocesadas  int `json:"reprocesadas"`
	UltimoNro  string `json:"ultimoNro"` // last invoice number imported
	Error      string `json:"error"`     // fatal error / cancel reason
	// ReautenticacionRequerida is true when the run failed because the refresh
	// token was rejected: the user must connect the account again.
	ReautenticacionRequerida bool `json:"reauth"`
	// UltimaExitosa is the start of the last run that completed without errors
	// (the auto-sync resumes from there).
	UltimaExitosa string         `json:"ultimaExitosa"`
	Log           []SyncLogEntry `json:"log"` // recent log entries
}

// msgProcessResult is the per-message output of a mailSource.
// Designed for safe concurrent use in the worker pool.
type msgProcessResult struct {
	nuevas     int
	duplicadas int
	ultimoNro  string
	logs       []SyncLogEntry
	errMsg     string // non-empty on a per-message error (the run continues)

	xmlArchivados int // XML archived for documents that already existed
	reprocesadas  int // existing documents reprocessed with the current parser
	fatal      error  // stops the whole run (e.g. refresh token revoked)
}

// NewGmailService creates the service. Credentials and token are stored in
// ~/.config/goFarmacia/ so they survive app updates.
func NewGmailService(db *Db) *GmailService {
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".config", "goFarmacia")
	g := &GmailService{
		db:        db,
		configDir: dir,
		tokens:    newTokenStore(filepath.Join(dir, "gmail_token.json")),
		sync:      newMailSyncRunner("gmail", "Gmail", db, gmailSyncWorkers),
	}
	g.sync.onReauth = g.setAuthError
	g.auto = &autoSyncDaemon{
		settingKey: gmailAutoSyncSetting,
		period:     gmailAutoSyncPeriod,
		db:         db,
		canRun:     func() bool { return g.EstadoAuth().Authenticated },
		runOnce:    g.runAutoSync,
	}
	return g
}

// GetGmailSyncProgress returns the state of the current (or last) sync run.
func (g *GmailService) GetGmailSyncProgress() GmailSyncProgress {
	return g.sync.Snapshot()
}

// Startup initialises the service.
func (g *GmailService) Startup(_ context.Context) {
	_ = os.MkdirAll(g.configDir, 0o700)
	// Retroactively populate the proveedors table from any existing invoices.
	// This is idempotent and runs in the background so it does not block startup.
	go func() { _, _ = g.db.SincronizarProveedoresDesdeFacturas() }()

	if v, err := g.db.GetSetting(gmailAuthErrSetting); err == nil {
		g.authMu.Lock()
		g.authErr = v
		g.authMu.Unlock()
	}
	g.sync.restore()
	// Catch up shortly after start: anything received while the server was
	// down is picked up from the last successful sync.
	g.auto.restore(1 * time.Minute)
}

// Shutdown stops the background daemon and cancels a running sync.
func (g *GmailService) Shutdown() {
	g.auto.halt()
	g.sync.Cancel()
}

// GetAutoSync returns the current auto-sync daemon state.
func (g *GmailService) GetAutoSync() GmailAutoSyncState {
	enabled, looping, next := g.auto.status()
	state := GmailAutoSyncState{
		Enabled:       enabled,
		Running:       looping,
		Authenticated: g.EstadoAuth().Authenticated,
		SyncEnCurso:   g.sync.IsRunning(),
	}
	if enabled && !next.IsZero() {
		state.NextSync = next.Format(time.RFC3339)
	}
	if t := g.sync.LastFinished(); !t.IsZero() {
		state.LastSync = t.Format(time.RFC3339)
	}
	return state
}

// SetAutoSync enables or disables the background sync and persists it.
func (g *GmailService) SetAutoSync(enabled bool) {
	g.auto.setEnabled(enabled)
}

// runAutoSync is one tick of the daemon: an incremental sync from the last
// successful run. Skipped silently if a manual sync is already running.
func (g *GmailService) runAutoSync() {
	opts := incrementalOptions(g.sync.LastSuccess())
	if _, err := g.sync.Run(opts, "auto", g.newSource); err != nil && !errors.Is(err, ErrSyncEnCurso) {
		g.db.Log.Warnf("[Gmail auto-sync] %v", err)
	}
}

func (g *GmailService) credPath() string  { return filepath.Join(g.configDir, "credentials.json") }
func (g *GmailService) tokenPath() string { return g.tokens.path }

// ConfigDir returns the directory path where credentials.json must be placed.
func (g *GmailService) ConfigDir() string { return g.configDir }

// EstadoAuth reports whether OAuth2 credentials and a usable token are present.
func (g *GmailService) EstadoAuth() GmailAuthStatus {
	_, credErr := os.Stat(g.credPath())
	tokOK := g.tokens.Exists()
	g.authMu.Lock()
	authErr := g.authErr
	g.authMu.Unlock()
	return GmailAuthStatus{
		Authenticated: credErr == nil && tokOK && authErr == "",
		CredPresent:   credErr == nil,
		TokenPresent:  tokOK,
		ConfigDir:     g.configDir,
		AuthError:     authErr,
	}
}

// setAuthError records (and persists) that the refresh token was rejected.
// The auto-sync daemon pauses until the account is connected again.
func (g *GmailService) setAuthError(msg string) {
	g.authMu.Lock()
	g.authErr = msg
	g.authMu.Unlock()
	_ = g.db.SetSetting(gmailAuthErrSetting, msg)
	g.tokens.Reset()
	if msg != "" {
		g.auto.halt()
		g.db.Log.Warnf("[Gmail] re-autenticación requerida: %s", msg)
		EventBus.Emit("gmail:auth:error", msg)
	}
}

func (g *GmailService) loadOAuth2Config() (*oauth2.Config, error) {
	b, err := os.ReadFile(g.credPath())
	if err != nil {
		return nil, fmt.Errorf("credentials.json no encontrado en %s", g.credPath())
	}
	cfg, err := google.ConfigFromJSON(b, gmail.GmailReadonlyScope)
	if err != nil {
		return nil, fmt.Errorf("credentials.json inválido: %w", err)
	}
	cfg.RedirectURL = fmt.Sprintf("http://localhost:%d%s", gmailCallbackPort, gmailCallbackPath)
	return cfg, nil
}

// IniciarOAuth2 builds the Google auth URL and starts a local callback server
// on port 8094 to capture the auth code automatically. Returns the auth URL
// so the frontend can open it.
//
// AccessTypeOffline + ApprovalForce make Google always return a refresh token
// (it omits it on repeat consents otherwise), so the connection survives
// access-token expiry and restarts.
func (g *GmailService) IniciarOAuth2() (string, error) {
	cfg, err := g.loadOAuth2Config()
	if err != nil {
		return "", err
	}
	state := newOAuthState()
	authURL := cfg.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.ApprovalForce)
	go func() {
		err := serveOAuthCallback(gmailCallbackPort, gmailCallbackPath, state,
			oauthSuccessPage("Autenticación exitosa", "Gmail conectado correctamente. Puedes cerrar esta ventana."),
			func(code string) error { return g.completarOAuth(cfg, code) })
		if err != nil {
			g.db.Log.Errorf("[Gmail OAuth] servidor de callback: %v", err)
		}
	}()
	return authURL, nil
}

// completarOAuth exchanges the code, stores the token and clears any re-auth flag.
func (g *GmailService) completarOAuth(cfg *oauth2.Config, code string) error {
	ctx, cancel := context.WithTimeout(oauthHTTPContext(), 30*time.Second)
	defer cancel()
	tok, err := cfg.Exchange(ctx, code)
	if err != nil {
		return fmt.Errorf("intercambio de código: %w", err)
	}
	if tok.RefreshToken == "" {
		// Without a refresh token the connection would die in ~1 hour.
		if old, err := g.tokens.Load(); err == nil && old.RefreshToken != "" {
			tok.RefreshToken = old.RefreshToken
		} else {
			return fmt.Errorf("Google no devolvió un refresh_token — quita el acceso de la app en myaccount.google.com/permissions y conecta de nuevo")
		}
	}
	if err := g.tokens.Save(tok); err != nil {
		return fmt.Errorf("guardar token: %w", err)
	}
	g.setAuthError("")
	g.auto.ensure(10 * time.Second) // auto-sync was enabled before the token existed / re-auth
	EventBus.Emit("gmail:auth:ok", nil)
	return nil
}

// RevocarAuth deletes the saved token, forcing re-authentication.
func (g *GmailService) RevocarAuth() error {
	g.auto.halt()
	g.sync.Cancel()
	if err := g.tokens.Remove(); err != nil {
		return err
	}
	g.setAuthError("")
	return nil
}

func (g *GmailService) newGmailSvc() (*gmail.Service, error) {
	cfg, err := g.loadOAuth2Config()
	if err != nil {
		return nil, err
	}
	client, err := g.tokens.HTTPClient(cfg, 90*time.Second)
	if err != nil {
		return nil, err
	}
	return gmail.NewService(context.Background(), option.WithHTTPClient(client))
}

// newSource connects to Gmail for one sync run. It forces a token refresh up
// front so an expired/revoked refresh token is reported immediately and
// clearly instead of as N per-message failures.
func (g *GmailService) newSource() (mailSource, error) {
	cfg, err := g.loadOAuth2Config()
	if err != nil {
		return nil, err
	}
	src, err := g.tokens.TokenSource(cfg)
	if err != nil {
		return nil, err
	}
	if _, err := src.Token(); err != nil {
		return nil, err
	}
	svc, err := g.newGmailSvc()
	if err != nil {
		return nil, err
	}
	return &gmailSource{g: g, svc: svc}, nil
}

// SincronizarFacturas runs a full historical sync. Kept for backward compat.
func (g *GmailService) SincronizarFacturas() (GmailSyncProgress, error) {
	return g.SincronizarConOpciones(SyncOptions{Modo: "completo"})
}

// SincronizarConOpciones starts a sync in the background and returns its
// initial state immediately. It keeps running on the server if the browser is
// closed; the UI re-attaches through GetGmailSyncProgress. Returns
// ErrSyncEnCurso (plus the running state) if a sync is already in progress.
//
// Events: "gmail:sync:start", "gmail:sync:log" (per line), "gmail:sync:result" (once).
func (g *GmailService) SincronizarConOpciones(opts SyncOptions) (GmailSyncProgress, error) {
	if err := ValidateSyncOptions(opts); err != nil {
		return g.sync.Snapshot(), err
	}
	if st := g.EstadoAuth(); !st.Authenticated {
		if st.AuthError != "" {
			return g.sync.Snapshot(), errors.New(st.AuthError)
		}
		return g.sync.Snapshot(), fmt.Errorf("Gmail no está conectado")
	}
	return g.sync.Start(opts, "manual", g.newSource)
}

// CancelarSync stops the running sync (invoices already imported are kept).
func (g *GmailService) CancelarSync() bool { return g.sync.Cancel() }

// buildGmailQuery converts SyncOptions into a Gmail search query string.
// Dates use epoch seconds: Gmail interprets "after:YYYY/MM/DD" in Pacific
// time, while epoch values are exact, so local-day windows are not shifted.
func (g *GmailService) buildGmailQuery(opts SyncOptions) string {
	q := "has:attachment filename:zip"
	from, to := syncWindow(opts, time.Now())
	if !from.IsZero() {
		q += fmt.Sprintf(" after:%d", from.Unix()-1) // after: is exclusive
	}
	if !to.IsZero() {
		q += fmt.Sprintf(" before:%d", to.Unix())
	}
	return q
}

// ── Gmail mail source ─────────────────────────────────────────────────────────

type gmailSource struct {
	g   *GmailService
	svc *gmail.Service
}

func (s *gmailSource) ListMessages(ctx context.Context, opts SyncOptions, onFound func(int)) ([]mailMessageRef, error) {
	query := s.g.buildGmailQuery(opts)
	var refs []mailMessageRef
	seen := map[string]bool{}
	pageToken := ""
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var resp *gmail.ListMessagesResponse
		err := withRetry(ctx, func() error {
			call := s.svc.Users.Messages.List("me").Q(query).MaxResults(500).Context(ctx)
			if pageToken != "" {
				call = call.PageToken(pageToken)
			}
			var e error
			resp, e = call.Do()
			return e
		})
		if err != nil {
			return nil, fmt.Errorf("listando mensajes: %w", err)
		}
		for _, m := range resp.Messages {
			if !seen[m.Id] {
				seen[m.Id] = true
				refs = append(refs, mailMessageRef{ID: m.Id})
			}
		}
		onFound(len(refs))
		if resp.NextPageToken == "" {
			return refs, nil
		}
		pageToken = resp.NextPageToken
	}
}

// ProcessMessage fetches one message, downloads EVERY .zip attachment (also
// those nested in multipart/alternative or forwarded parts) and imports the
// DIAN documents they contain.
func (s *gmailSource) ProcessMessage(ctx context.Context, ref mailMessageRef) (mr msgProcessResult) {
	var msg *gmail.Message
	err := withRetry(ctx, func() error {
		var e error
		msg, e = s.svc.Users.Messages.Get("me", ref.ID).Format("full").Context(ctx).Do()
		return e
	})
	if err != nil {
		if isReauthError(err) {
			mr.fatal = err
			return
		}
		if isNotFound(err) { // deleted between listing and fetching
			return
		}
		if ctx.Err() != nil {
			return
		}
		mr.errMsg = fmt.Sprintf("leer mensaje %s: %v", ref.ID, err)
		return
	}

	subject := ""
	if msg.Payload != nil {
		for _, h := range msg.Payload.Headers {
			if strings.EqualFold(h.Name, "Subject") {
				subject = h.Value
				break
			}
		}
	}

	parts := collectZipParts(msg.Payload)
	if len(parts) == 0 {
		return // not a DIAN invoice email — silently skip
	}

	emit := func(nivel, m string) {
		mr.logs = append(mr.logs, SyncLogEntry{Nivel: nivel, Mensaje: m, Ts: time.Now().Format("15:04:05")})
	}
	var errs []string
	for _, part := range parts {
		data, err := s.downloadPart(ctx, msg.Id, part)
		if err != nil {
			if isReauthError(err) {
				mr.fatal = err
				return
			}
			if ctx.Err() != nil {
				return
			}
			errs = append(errs, fmt.Sprintf("descargar %s (%s): %v", part.Filename, subject, err))
			continue
		}
		r := procesarZipContenido(s.g.db, data, "gmail:"+msg.Id, subject, emit)
		mr.nuevas += r.nuevas
		mr.duplicadas += r.duplicadas
		mr.xmlArchivados += r.xmlArchivados
		mr.reprocesadas += r.reprocesadas
		if r.ultimoNro != "" {
			mr.ultimoNro = r.ultimoNro
		}
		if r.errMsg != "" {
			errs = append(errs, r.errMsg)
		}
	}
	mr.errMsg = strings.Join(errs, "; ")
	return
}

// downloadPart downloads one attachment part (inline data or attachment ID).
func (s *gmailSource) downloadPart(ctx context.Context, messageID string, part *gmail.MessagePart) ([]byte, error) {
	if part.Body == nil {
		return nil, fmt.Errorf("adjunto sin contenido")
	}
	if part.Body.Size > maxMailAttachmentSize {
		return nil, fmt.Errorf("adjunto demasiado grande (%d MB)", part.Body.Size>>20)
	}
	if part.Body.Data != "" {
		return decodeBase64URL(part.Body.Data)
	}
	if part.Body.AttachmentId == "" {
		return nil, fmt.Errorf("adjunto sin datos ni ID")
	}
	var att *gmail.MessagePartBody
	err := withRetry(ctx, func() error {
		var e error
		att, e = s.svc.Users.Messages.Attachments.Get("me", messageID, part.Body.AttachmentId).Context(ctx).Do()
		return e
	})
	if err != nil {
		return nil, err
	}
	return decodeBase64URL(att.Data)
}

// downloadAttachmentPart downloads one attachment part (used by the PDF
// enrichment job).
func (g *GmailService) downloadAttachmentPart(svc *gmail.Service, messageID string, part *gmail.MessagePart) ([]byte, error) {
	return (&gmailSource{g: g, svc: svc}).downloadPart(context.Background(), messageID, part)
}

// collectZipParts walks the MIME tree and returns every .zip attachment part.
func collectZipParts(p *gmail.MessagePart) []*gmail.MessagePart {
	if p == nil {
		return nil
	}
	var out []*gmail.MessagePart
	name := strings.ToLower(p.Filename)
	isZip := strings.HasSuffix(name, ".zip") ||
		(name == "" && strings.Contains(strings.ToLower(p.MimeType), "zip"))
	if isZip && p.Body != nil && (p.Body.AttachmentId != "" || p.Body.Data != "") {
		out = append(out, p)
	}
	for _, child := range p.Parts {
		out = append(out, collectZipParts(child)...)
	}
	return out
}

// decodeBase64URL decodes Gmail's base64url data (padded or not).
func decodeBase64URL(s string) ([]byte, error) {
	if b, err := base64.URLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

func isNotFound(err error) bool {
	var ge *googleapi.Error
	if errors.As(err, &ge) && ge.Code == http.StatusNotFound {
		return true
	}
	var he *httpStatusError
	return errors.As(err, &he) && he.Status == http.StatusNotFound
}

// procesarZipContenido processes a ZIP attachment containing DIAN electronic
// invoices (XML + optional PDF). It unzips, parses, deduplicates, and saves
// each invoice to the database. Provider-agnostic — used by both Gmail and
// Outlook sync services.
func procesarZipContenido(
	db *Db,
	zipData []byte,
	messageID string,
	subject string,
	emit func(nivel, msg string),
) (mr msgProcessResult) {
	emit("info", fmt.Sprintf("→ ZIP: %s", subject))

	unzipped, err := processor.UnzipInMemoryAll(zipData)
	if err != nil {
		emit("warn", fmt.Sprintf("  ZIP inválido (%v): %s", err, subject))
		return
	}
	if len(unzipped.XMLFiles) == 0 {
		emit("warn", fmt.Sprintf("  ZIP sin XML válido: %s", subject))
		return
	}

	// Parse PDF (if present) in parallel with XML processing.
	var (
		pdfData processor.PDFInvoiceData
		pdfWg   sync.WaitGroup
	)
	if len(unzipped.PDFFiles) > 0 {
		pdfWg.Add(1)
		go func() {
			defer pdfWg.Done()
			if d, e := processor.ParsePDFBytes(unzipped.PDFFiles[0], nil); e == nil {
				pdfData = d
			}
		}()
	}

	for _, xmlData := range unzipped.XMLFiles {
		products, err := processor.ParseDocumentXMLBytes(xmlData)
		if err != nil || len(products) == 0 {
			emit("warn", fmt.Sprintf("  XML no parseable: %v", err))
			continue
		}

		pdfWg.Wait()
		if pdfData.RawText != "" {
			codes := make([]string, 0, len(products))
			for _, p := range products {
				if p.Code != "" {
					codes = append(codes, p.Code)
				}
			}
			if refined, e := processor.ParsePDFBytes(unzipped.PDFFiles[0], codes); e == nil {
				pdfData = refined
			}
			products = processor.EnrichProductsFromPDF(products, pdfData)
		}

		sample := products[0]
		cufe := sample.DocumentUUID
		tipoLabel := tipoDocumentoLabel(sample.DocumentType)

		emit("info", fmt.Sprintf("  ↳ %s [%s] cufe=%.16s… msg=%.16s…",
			sample.InvoiceID, tipoLabel, cufe, messageID))

		existingUUID, dupInfo, err := db.BuscarFacturaCompraExistente(messageID, cufe, sample.InvoiceID, sample.SupplierNIT, sample.DocumentType)
		if err != nil {
			msg := fmt.Sprintf("verificar duplicado %s: %v", sample.InvoiceID, err)
			if mr.errMsg != "" {
				mr.errMsg += "; "
			}
			mr.errMsg += msg
			continue
		}
		if existingUUID != "" {
			mr.duplicadas++
			// Already imported: archive its XML if it has none yet and bring
			// its data up to the current parser (documents imported before
			// the XML was kept).
			stored, rep, err := db.AdjuntarXMLFactura(existingUUID, xmlData, "backfill")
			switch {
			case err != nil:
				msg := fmt.Sprintf("archivar XML de %s: %v", sample.InvoiceID, err)
				if mr.errMsg != "" {
					mr.errMsg += "; "
				}
				mr.errMsg += msg
			case stored || rep != nil:
				accion := "XML archivado"
				if stored {
					mr.xmlArchivados++
				} else {
					accion = "reprocesado"
				}
				detalle := ""
				if rep != nil {
					mr.reprocesadas++
					detalle = fmt.Sprintf(" — %d/%d líneas emparejadas, %d códigos corregidos",
						rep.Emparejadas, rep.Lineas, rep.CodigosCorregid)
				}
				emit("info", fmt.Sprintf("  ⤓ %s %s%s", accion, sample.InvoiceID, detalle))
			default:
				emit("warn", fmt.Sprintf("  ⚑ duplicado %s — %s", sample.InvoiceID, dupInfo))
			}
			continue
		}

		factura := facturaDesdeProductos(products, messageID, xmlData)

		if err := db.GuardarFacturaCompra(factura); err != nil {
			if errors.Is(err, ErrFacturaCompraDuplicada) {
				// Saved concurrently by another run/worker between the check and the insert.
				mr.duplicadas++
				emit("warn", fmt.Sprintf("  ⚑ duplicado %s (guardado en paralelo)", sample.InvoiceID))
				continue
			}
			// Keep going: one bad document must not hide the others in the ZIP.
			msg := fmt.Sprintf("guardar factura %s: %v", sample.InvoiceID, err)
			if mr.errMsg != "" {
				mr.errMsg += "; "
			}
			mr.errMsg += msg
			continue
		}
		_ = db.UpsertProveedorPorNIT(sample.SupplierNIT, sample.SupplierName)
		mr.nuevas++
		mr.ultimoNro = sample.InvoiceID
		emit("ok", fmt.Sprintf(
			"  ✓ %s [%s] — %s — %d líneas",
			sample.InvoiceID, tipoLabel, sample.SupplierName, len(products),
		))
	}
	return
}

// emitSyncLog emits a single log entry on the "gmail:sync:log" Wails event.
// Used by background jobs (enrichment, backfill) to report progress to the UI.
func (g *GmailService) emitSyncLog(nivel, msg string) {
	entry := SyncLogEntry{
		Nivel:   nivel,
		Mensaje: msg,
		Ts:      time.Now().Format("15:04:05"),
	}
	EventBus.Emit("gmail:sync:log", entry)
}

// tipoDocumentoLabel returns a human-readable short label for DIAN document types.
func tipoDocumentoLabel(tipo string) string {
	switch tipo {
	case "01", "02":
		return "Factura"
	case "91":
		return "Nota Crédito"
	case "92":
		return "Nota Débito"
	default:
		if tipo == "" {
			return "Factura"
		}
		return tipo
	}
}

// ObtenerFacturasCompra returns a paginated list of purchase invoices for the frontend.
func (g *GmailService) ObtenerFacturasCompra(page, pageSize int, busqueda, sortField, sortDir string) (FacturasCompraResponse, error) {
	return g.db.ObtenerFacturasCompraPaginado(page, pageSize, busqueda, sortField, sortDir)
}

// ObtenerDetalleFacturaCompra returns one purchase invoice with all line items.
func (g *GmailService) ObtenerDetalleFacturaCompra(facturaUUID string) (FacturaCompra, error) {
	return g.db.ObtenerDetalleFacturaCompra(facturaUUID)
}

// ActualizarEstadoFacturaCompra updates the processing estado of a purchase invoice.
func (g *GmailService) ActualizarEstadoFacturaCompra(facturaUUID, estado string) error {
	return g.db.ActualizarEstadoFacturaCompra(facturaUUID, estado)
}

// ObtenerProveedoresConEstadisticas returns paginated suppliers enriched with purchase stats.
func (g *GmailService) ObtenerProveedoresConEstadisticas(page, pageSize int, busqueda string) (ProveedoresStatsResponse, error) {
	return g.db.ObtenerProveedoresConEstadisticas(page, pageSize, busqueda)
}

// ObtenerTopProductosDeProveedor returns the top purchased products for a given supplier NIT.
func (g *GmailService) ObtenerTopProductosDeProveedor(nit string, limit int) ([]ProductoComprado, error) {
	return g.db.ObtenerTopProductosDeProveedor(nit, limit)
}

// ObtenerResumenCompras returns aggregate purchase KPIs for the dashboard.
func (g *GmailService) ObtenerResumenCompras(desde, hasta string) (ResumenCompras, error) {
	return g.db.ObtenerResumenCompras(desde, hasta)
}

// SincronizarProveedoresDesdeFacturas bridges existing purchase invoices into
// the proveedors table. Returns the number of rows upserted.
func (g *GmailService) SincronizarProveedoresDesdeFacturas() (int, error) {
	return g.db.SincronizarProveedoresDesdeFacturas()
}

// ObtenerCredenciales reads credentials.json and returns its safe-to-display fields.
func (g *GmailService) ObtenerCredenciales() CredencialesInfo {
	path := g.credPath()
	info := CredencialesInfo{Path: path}
	data, err := os.ReadFile(path)
	if err != nil {
		return info
	}
	info.Exists = true
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return info
	}
	for _, key := range []string{"installed", "web"} {
		obj, ok := raw[key].(map[string]any)
		if !ok {
			continue
		}
		if v, ok := obj["project_id"].(string); ok {
			info.ProjectID = v
		}
		if v, ok := obj["client_id"].(string); ok {
			info.ClientID = v
		}
		break
	}
	return info
}

// GuardarCredenciales validates and writes new credentials.json content.
func (g *GmailService) GuardarCredenciales(jsonContent string) error {
	var raw map[string]any
	if err := json.Unmarshal([]byte(jsonContent), &raw); err != nil {
		return fmt.Errorf("JSON inválido: %w", err)
	}
	hasKey := false
	for _, key := range []string{"installed", "web"} {
		if _, ok := raw[key]; ok {
			hasKey = true
			break
		}
	}
	if !hasKey {
		return fmt.Errorf("el JSON debe tener la clave 'installed' o 'web'")
	}
	if err := os.MkdirAll(g.configDir, 0o700); err != nil {
		return fmt.Errorf("crear directorio de configuración: %w", err)
	}
	if err := os.WriteFile(g.credPath(), []byte(jsonContent), 0o600); err != nil {
		return err
	}
	g.tokens.Reset() // the cached token source was built with the old client
	return nil
}
