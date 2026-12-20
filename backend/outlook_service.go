package backend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

const (
	outlookCallbackPort    = 8097
	outlookCallbackPath    = "/outlook/oauth2/callback"
	outlookSyncWorkers     = 5
	graphBaseURL           = "https://graph.microsoft.com/v1.0"
	outlookAutoSyncPeriod  = 30 * time.Minute
	outlookAutoSyncSetting = "outlook.autoSync"
	outlookAuthErrSetting  = "outlook.authError"
)

// OutlookService handles Microsoft OAuth2 auth and DIAN electronic invoice
// synchronization via Microsoft Graph API (Outlook mail). The sync engine
// (runner, auto-sync daemon, dedup) is shared with Gmail — see mail_sync.go.
type OutlookService struct {
	db        *Db
	configDir string
	tokens    *tokenStore
	sync      *mailSyncRunner
	auto      *autoSyncDaemon

	authMu  sync.Mutex
	authErr string
}

// OutlookCredentials holds Azure AD app registration fields.
type OutlookCredentials struct {
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
	TenantID     string `json:"tenantId"` // "common", "consumers", or a specific tenant
}

// OutlookCredencialesInfo holds safe-to-display fields of the credentials.
type OutlookCredencialesInfo struct {
	Exists   bool   `json:"Exists"`
	Path     string `json:"Path"`
	ClientID string `json:"ClientID"`
	TenantID string `json:"TenantID"`
}

// OutlookAutoSyncState reports the auto-sync daemon state to the frontend.
type OutlookAutoSyncState = GmailAutoSyncState

// NewOutlookService creates the service.
func NewOutlookService(db *Db) *OutlookService {
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".config", "goFarmacia")
	o := &OutlookService{
		db:        db,
		configDir: dir,
		tokens:    newTokenStore(filepath.Join(dir, "outlook_token.json")),
		sync:      newMailSyncRunner("outlook", "Microsoft", db, outlookSyncWorkers),
	}
	o.sync.onReauth = o.setAuthError
	o.auto = &autoSyncDaemon{
		settingKey: outlookAutoSyncSetting,
		period:     outlookAutoSyncPeriod,
		db:         db,
		canRun:     func() bool { return o.EstadoAuth().Authenticated },
		runOnce:    o.runAutoSync,
	}
	return o
}

// Startup initialises the service (idempotent).
func (o *OutlookService) Startup(_ context.Context) {
	_ = os.MkdirAll(o.configDir, 0o700)
	if v, err := o.db.GetSetting(outlookAuthErrSetting); err == nil {
		o.authMu.Lock()
		o.authErr = v
		o.authMu.Unlock()
	}
	o.sync.restore()
	o.auto.restore(90 * time.Second) // staggered from Gmail's catch-up
}

// Shutdown stops the background daemon and cancels a running sync.
func (o *OutlookService) Shutdown() {
	o.auto.halt()
	o.sync.Cancel()
}

// GetAutoSync returns the current auto-sync daemon state.
func (o *OutlookService) GetAutoSync() OutlookAutoSyncState {
	enabled, looping, next := o.auto.status()
	state := OutlookAutoSyncState{
		Enabled:       enabled,
		Running:       looping,
		Authenticated: o.EstadoAuth().Authenticated,
		SyncEnCurso:   o.sync.IsRunning(),
	}
	if enabled && !next.IsZero() {
		state.NextSync = next.Format(time.RFC3339)
	}
	if t := o.sync.LastFinished(); !t.IsZero() {
		state.LastSync = t.Format(time.RFC3339)
	}
	return state
}

// SetAutoSync enables or disables the background sync and persists it.
func (o *OutlookService) SetAutoSync(enabled bool) { o.auto.setEnabled(enabled) }

func (o *OutlookService) runAutoSync() {
	opts := incrementalOptions(o.sync.LastSuccess())
	if _, err := o.sync.Run(opts, "auto", o.newSource); err != nil && !errors.Is(err, ErrSyncEnCurso) {
		o.db.Log.Warnf("[Outlook auto-sync] %v", err)
	}
}

func (o *OutlookService) credPath() string {
	return filepath.Join(o.configDir, "outlook_credentials.json")
}
func (o *OutlookService) tokenPath() string { return o.tokens.path }

// ─── Credentials management ─────────────────────────────────────────────────

func (o *OutlookService) loadCredentials() (OutlookCredentials, error) {
	var creds OutlookCredentials
	data, err := os.ReadFile(o.credPath())
	if err != nil {
		return creds, fmt.Errorf("outlook_credentials.json no encontrado en %s", o.credPath())
	}
	if err := json.Unmarshal(data, &creds); err != nil {
		return creds, fmt.Errorf("outlook_credentials.json inválido: %w", err)
	}
	if creds.ClientID == "" {
		return creds, fmt.Errorf("clientId vacío en outlook_credentials.json")
	}
	if creds.TenantID == "" {
		creds.TenantID = "common"
	}
	return creds, nil
}

// ObtenerCredenciales returns safe-to-display credential fields.
func (o *OutlookService) ObtenerCredenciales() OutlookCredencialesInfo {
	info := OutlookCredencialesInfo{Path: o.credPath()}
	creds, err := o.loadCredentials()
	if err != nil {
		return info
	}
	info.Exists = true
	info.ClientID = creds.ClientID
	info.TenantID = creds.TenantID
	return info
}

// GuardarCredenciales validates and saves credentials JSON.
func (o *OutlookService) GuardarCredenciales(jsonContent string) error {
	var creds OutlookCredentials
	if err := json.Unmarshal([]byte(jsonContent), &creds); err != nil {
		return fmt.Errorf("JSON inválido: %w", err)
	}
	if creds.ClientID == "" {
		return fmt.Errorf("clientId es requerido")
	}
	if creds.TenantID == "" {
		creds.TenantID = "common"
	}
	if err := writeJSONAtomic(o.credPath(), creds); err != nil {
		return err
	}
	o.tokens.Reset()
	return nil
}

// ─── OAuth2 ──────────────────────────────────────────────────────────────────

func (o *OutlookService) oauth2Config() (*oauth2.Config, error) {
	creds, err := o.loadCredentials()
	if err != nil {
		return nil, err
	}
	tenant := creds.TenantID
	if tenant == "" {
		tenant = "common"
	}
	return &oauth2.Config{
		ClientID:     creds.ClientID,
		ClientSecret: creds.ClientSecret,
		Endpoint: oauth2.Endpoint{
			AuthURL:  fmt.Sprintf("https://login.microsoftonline.com/%s/oauth2/v2.0/authorize", tenant),
			TokenURL: fmt.Sprintf("https://login.microsoftonline.com/%s/oauth2/v2.0/token", tenant),
		},
		// offline_access is what makes Microsoft return a refresh token.
		Scopes:      []string{"https://graph.microsoft.com/Mail.Read", "offline_access"},
		RedirectURL: fmt.Sprintf("http://localhost:%d%s", outlookCallbackPort, outlookCallbackPath),
	}, nil
}

// EstadoAuth reports whether credentials and a usable token are present.
func (o *OutlookService) EstadoAuth() GmailAuthStatus {
	_, credErr := os.Stat(o.credPath())
	tokOK := o.tokens.Exists()
	o.authMu.Lock()
	authErr := o.authErr
	o.authMu.Unlock()
	return GmailAuthStatus{
		Authenticated: credErr == nil && tokOK && authErr == "",
		CredPresent:   credErr == nil,
		TokenPresent:  tokOK,
		ConfigDir:     o.configDir,
		AuthError:     authErr,
	}
}

func (o *OutlookService) setAuthError(msg string) {
	o.authMu.Lock()
	o.authErr = msg
	o.authMu.Unlock()
	_ = o.db.SetSetting(outlookAuthErrSetting, msg)
	o.tokens.Reset()
	if msg != "" {
		o.auto.halt()
		o.db.Log.Warnf("[Outlook] re-autenticación requerida: %s", msg)
		EventBus.Emit("outlook:auth:error", msg)
	}
}

// IniciarOAuth2 starts the Microsoft OAuth2 flow.
func (o *OutlookService) IniciarOAuth2() (string, error) {
	cfg, err := o.oauth2Config()
	if err != nil {
		return "", err
	}
	state := newOAuthState()
	authURL := cfg.AuthCodeURL(state,
		oauth2.AccessTypeOffline,
		oauth2.SetAuthURLParam("prompt", "select_account"),
	)
	go func() {
		err := serveOAuthCallback(outlookCallbackPort, outlookCallbackPath, state,
			oauthSuccessPage("Microsoft autenticado correctamente", "Puedes cerrar esta pestaña y volver a la aplicación."),
			func(code string) error { return o.completarOAuth(cfg, code) })
		if err != nil {
			o.db.Log.Errorf("[Outlook OAuth] servidor de callback: %v", err)
		}
	}()
	return authURL, nil
}

func (o *OutlookService) completarOAuth(cfg *oauth2.Config, code string) error {
	ctx, cancel := context.WithTimeout(oauthHTTPContext(), 30*time.Second)
	defer cancel()
	tok, err := cfg.Exchange(ctx, code)
	if err != nil {
		return fmt.Errorf("intercambio de código: %w", err)
	}
	if tok.RefreshToken == "" {
		return fmt.Errorf("Microsoft no devolvió un refresh_token — verifica que la app tenga el permiso offline_access")
	}
	if err := o.tokens.Save(tok); err != nil {
		return fmt.Errorf("guardar token: %w", err)
	}
	o.setAuthError("")
	o.auto.ensure(10 * time.Second)
	EventBus.Emit("outlook:auth:ok", nil)
	return nil
}

// RevocarAuth deletes the saved token.
func (o *OutlookService) RevocarAuth() error {
	o.auto.halt()
	o.sync.Cancel()
	if err := o.tokens.Remove(); err != nil {
		return err
	}
	o.setAuthError("")
	return nil
}

// ─── Sync ────────────────────────────────────────────────────────────────────

// GetOutlookSyncProgress returns the state of the current (or last) sync run.
func (o *OutlookService) GetOutlookSyncProgress() GmailSyncProgress { return o.sync.Snapshot() }

// SincronizarConOpciones starts a sync in the background (see the Gmail
// equivalent): it survives the browser being closed; ErrSyncEnCurso if busy.
func (o *OutlookService) SincronizarConOpciones(opts SyncOptions) (GmailSyncProgress, error) {
	if err := ValidateSyncOptions(opts); err != nil {
		return o.sync.Snapshot(), err
	}
	if st := o.EstadoAuth(); !st.Authenticated {
		if st.AuthError != "" {
			return o.sync.Snapshot(), errors.New(st.AuthError)
		}
		return o.sync.Snapshot(), fmt.Errorf("Microsoft no está conectado")
	}
	return o.sync.Start(opts, "manual", o.newSource)
}

// CancelarSync stops the running sync (invoices already imported are kept).
func (o *OutlookService) CancelarSync() bool { return o.sync.Cancel() }

// newSource connects to Graph for one run, refreshing the token up front so a
// revoked/expired refresh token is reported once and clearly.
func (o *OutlookService) newSource() (mailSource, error) {
	cfg, err := o.oauth2Config()
	if err != nil {
		return nil, err
	}
	src, err := o.tokens.TokenSource(cfg)
	if err != nil {
		return nil, err
	}
	if _, err := src.Token(); err != nil {
		return nil, err
	}
	client, err := o.tokens.HTTPClient(cfg, 90*time.Second)
	if err != nil {
		return nil, err
	}
	return &graphSource{client: client, db: o.db}, nil
}

// ─── Microsoft Graph mail source ─────────────────────────────────────────────

type graphMessage struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
}

type graphMessageList struct {
	Value    []graphMessage `json:"value"`
	NextLink string         `json:"@odata.nextLink"`
}

type graphAttachment struct {
	ODataType    string `json:"@odata.type"`
	Name         string `json:"name"`
	ContentType  string `json:"contentType"`
	Size         int64  `json:"size"`
	ContentBytes string `json:"contentBytes"` // base64 (file attachments only)
}

type graphAttachmentList struct {
	Value    []graphAttachment `json:"value"`
	NextLink string            `json:"@odata.nextLink"`
}

type graphSource struct {
	client *http.Client
	db     *Db
}

// graphGetJSON performs a GET with retries (429/5xx honour Retry-After) and
// decodes the JSON body into out.
func (s *graphSource) graphGetJSON(ctx context.Context, endpoint string, out any) error {
	return withRetry(ctx, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := s.client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			he := &httpStatusError{Status: resp.StatusCode, Body: string(body)}
			if ra := resp.Header.Get("Retry-After"); ra != "" {
				if secs, err := strconv.Atoi(ra); err == nil {
					he.RetryAfter = time.Duration(secs) * time.Second
				}
			}
			if resp.StatusCode == http.StatusUnauthorized {
				// Access token rejected after a successful refresh: the grant
				// was revoked or the account lost access.
				return &reauthError{msg: "Microsoft rechazó el token (401): " + he.Error()}
			}
			return he
		}
		return json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(out)
	})
}

// graphMessagesFilter builds the $filter for a sync window.
//
// Graph requires every $orderby property to appear in $filter, FIRST and in
// the same order — otherwise it answers 400 "InefficientFilter". So the
// receivedDateTime clause always leads (with a 1900 lower bound when the
// window is unbounded) and hasAttachments comes last. Times are sent in UTC:
// formatting local (UTC-5) time with a literal "Z" shifted every window by 5 h.
func graphMessagesFilter(opts SyncOptions, now time.Time) string {
	from, to := syncWindow(opts, now)
	if from.IsZero() {
		from = time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	f := "receivedDateTime ge " + from.UTC().Format(time.RFC3339)
	if !to.IsZero() {
		f += " and receivedDateTime lt " + to.UTC().Format(time.RFC3339)
	}
	return f + " and hasAttachments eq true"
}

func (s *graphSource) ListMessages(ctx context.Context, opts SyncOptions, onFound func(int)) ([]mailMessageRef, error) {
	q := url.Values{}
	q.Set("$filter", graphMessagesFilter(opts, time.Now()))
	q.Set("$orderby", "receivedDateTime desc")
	q.Set("$select", "id,subject")
	q.Set("$top", "100")
	endpoint := graphBaseURL + "/me/messages?" + q.Encode()

	var refs []mailMessageRef
	seen := map[string]bool{}
	for endpoint != "" {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var list graphMessageList
		if err := s.graphGetJSON(ctx, endpoint, &list); err != nil {
			return nil, fmt.Errorf("listando mensajes: %w", err)
		}
		for _, m := range list.Value {
			if !seen[m.ID] {
				seen[m.ID] = true
				refs = append(refs, mailMessageRef{ID: m.ID, Subject: m.Subject})
			}
		}
		onFound(len(refs))
		endpoint = list.NextLink
	}
	return refs, nil
}

func (s *graphSource) ProcessMessage(ctx context.Context, ref mailMessageRef) (mr msgProcessResult) {
	zips, err := s.zipAttachments(ctx, ref.ID)
	if err != nil {
		if isReauthError(err) {
			mr.fatal = err
			return
		}
		if isNotFound(err) || ctx.Err() != nil {
			return
		}
		mr.errMsg = fmt.Sprintf("adjuntos de %q: %v", ref.Subject, err)
		return
	}
	if len(zips) == 0 {
		return // not a DIAN invoice email — silently skip
	}
	emit := func(nivel, m string) {
		mr.logs = append(mr.logs, SyncLogEntry{Nivel: nivel, Mensaje: m, Ts: time.Now().Format("15:04:05")})
	}
	var errs []string
	for _, data := range zips {
		r := procesarZipContenido(s.db, data, "outlook:"+ref.ID, ref.Subject, emit)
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

// zipAttachments returns the decoded content of every .zip file attachment.
func (s *graphSource) zipAttachments(ctx context.Context, messageID string) ([][]byte, error) {
	endpoint := fmt.Sprintf("%s/me/messages/%s/attachments", graphBaseURL, url.PathEscape(messageID))
	var out [][]byte
	for endpoint != "" {
		var list graphAttachmentList
		if err := s.graphGetJSON(ctx, endpoint, &list); err != nil {
			return nil, err
		}
		for _, att := range list.Value {
			name := strings.ToLower(att.Name)
			isZip := strings.HasSuffix(name, ".zip") || strings.Contains(strings.ToLower(att.ContentType), "zip")
			if !isZip || att.ContentBytes == "" {
				continue // not a zip, or an item/reference attachment
			}
			if att.Size > maxMailAttachmentSize {
				continue
			}
			data, err := base64.StdEncoding.DecodeString(att.ContentBytes)
			if err != nil {
				return nil, fmt.Errorf("decodificando %s: %w", att.Name, err)
			}
			if len(data) > 0 {
				out = append(out, data)
			}
		}
		endpoint = list.NextLink
	}
	return out, nil
}
