package backend

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

// ── Token store ───────────────────────────────────────────────────────────────

// tokenStore owns one OAuth2 token file (gmail_token.json, outlook_token.json…)
// and hands out ONE shared, auto-refreshing TokenSource per account.
//
// Why it exists (refresh-token problems it fixes):
//   - Every sync used to build its own TokenSource from the file. A manual sync,
//     the auto-sync ticker and a second admin could each refresh the access
//     token at the same time and each rewrite the file.
//   - The file was written with O_TRUNC + encode, so a crash or two concurrent
//     writers could leave it empty/corrupt → "token inválido" until re-auth.
//   - Refresh HTTP calls used http.DefaultClient (no timeout) and could hang a
//     sync forever.
//
// Writes are atomic (temp file + rename, 0600) and serialised by mu. A refreshed
// token that comes back without a refresh_token keeps the previous one (Google
// and Microsoft usually omit it on refresh).
type tokenStore struct {
	path string

	mu     sync.Mutex
	src    oauth2.TokenSource // cached shared source; nil until first use / after Reset
	srcCfg *oauth2.Config     // config the cached source was built with
}

func newTokenStore(path string) *tokenStore { return &tokenStore{path: path} }

// Exists reports whether a token file is present.
func (s *tokenStore) Exists() bool {
	_, err := os.Stat(s.path)
	return err == nil
}

// Load reads the token file.
func (s *tokenStore) Load() (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

func (s *tokenStore) loadLocked() (*oauth2.Token, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no autenticado — conecta la cuenta primero")
		}
		return nil, err
	}
	tok := &oauth2.Token{}
	if err := json.Unmarshal(data, tok); err != nil {
		return nil, fmt.Errorf("token inválido (%s): %w — vuelve a conectar la cuenta", filepath.Base(s.path), err)
	}
	return tok, nil
}

// Save stores a NEW token (from an OAuth callback) and drops the cached source
// so the next caller starts from it.
func (s *tokenStore) Save(tok *oauth2.Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.src, s.srcCfg = nil, nil
	return writeJSONAtomic(s.path, tok)
}

// persistRefreshed writes a refreshed token without resetting the cached source.
func (s *tokenStore) persistRefreshed(tok *oauth2.Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return writeJSONAtomic(s.path, tok)
}

// Remove deletes the token file (revocation) and drops the cached source.
func (s *tokenStore) Remove() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.src, s.srcCfg = nil, nil
	err := os.Remove(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Reset drops the cached source (e.g. after the client credentials changed).
func (s *tokenStore) Reset() {
	s.mu.Lock()
	s.src, s.srcCfg = nil, nil
	s.mu.Unlock()
}

// oauthHTTPContext carries an HTTP client with a timeout for token refreshes.
func oauthHTTPContext() context.Context {
	return context.WithValue(context.Background(), oauth2.HTTPClient, &http.Client{Timeout: 30 * time.Second})
}

// TokenSource returns the shared TokenSource for this account. Concurrent
// callers share one refresh (oauth2.ReuseTokenSource is mutex-guarded), and
// every refreshed token is persisted.
func (s *tokenStore) TokenSource(cfg *oauth2.Config) (oauth2.TokenSource, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.src != nil && sameOAuthConfig(s.srcCfg, cfg) {
		return s.src, nil
	}
	tok, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	if tok.RefreshToken == "" && !tok.Valid() {
		return nil, &reauthError{msg: "el token guardado no tiene refresh_token y ya expiró"}
	}
	saving := &savingTokenSource{
		inner:   cfg.TokenSource(oauthHTTPContext(), tok),
		last:    tok.AccessToken,
		refresh: tok.RefreshToken,
		save:    s.persistRefreshed,
	}
	s.src = oauth2.ReuseTokenSource(tok, saving)
	s.srcCfg = cfg
	return s.src, nil
}

// HTTPClient returns an *http.Client authorised with the shared TokenSource.
func (s *tokenStore) HTTPClient(cfg *oauth2.Config, timeout time.Duration) (*http.Client, error) {
	src, err := s.TokenSource(cfg)
	if err != nil {
		return nil, err
	}
	client := oauth2.NewClient(context.Background(), src)
	client.Timeout = timeout
	return client, nil
}

func sameOAuthConfig(a, b *oauth2.Config) bool {
	if a == nil || b == nil {
		return false
	}
	return a.ClientID == b.ClientID && a.ClientSecret == b.ClientSecret &&
		a.Endpoint.TokenURL == b.Endpoint.TokenURL
}

// savingTokenSource wraps an oauth2.TokenSource and persists the token every
// time the access token changes (i.e. after an automatic refresh), so a restart
// does not start from an expired access token. If the provider omits the
// refresh_token on refresh, the previous one is kept.
type savingTokenSource struct {
	mu      sync.Mutex
	inner   oauth2.TokenSource
	last    string
	refresh string
	save    func(*oauth2.Token) error
}

func (s *savingTokenSource) Token() (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok, err := s.inner.Token()
	if err != nil {
		return nil, err
	}
	if tok.RefreshToken == "" {
		tok.RefreshToken = s.refresh
	} else {
		s.refresh = tok.RefreshToken // rotated by the provider
	}
	if tok.AccessToken != s.last {
		s.last = tok.AccessToken
		if err := s.save(tok); err != nil {
			GetDbInstance().Log.Warnf("[OAuth] no se pudo guardar el token renovado: %v", err)
		}
	}
	return tok, nil
}

// writeJSONAtomic writes v as JSON to path via a temp file + rename (0600).
func writeJSONAtomic(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

// ── Re-authentication errors ──────────────────────────────────────────────────

// reauthError marks a failure that only a new OAuth consent can fix.
type reauthError struct{ msg string }

func (e *reauthError) Error() string { return e.msg }

// isReauthError reports whether err means the refresh token is no longer
// usable (revoked, expired, password changed, app in Google "Testing" mode
// where refresh tokens last 7 days…). Retrying cannot fix these.
func isReauthError(err error) bool {
	if err == nil {
		return false
	}
	var ra *reauthError
	if errors.As(err, &ra) {
		return true
	}
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		switch re.ErrorCode {
		case "invalid_grant", "invalid_client", "unauthorized_client", "interaction_required", "consent_required":
			return true
		}
		if re.Response != nil && (re.Response.StatusCode == http.StatusBadRequest || re.Response.StatusCode == http.StatusUnauthorized) &&
			strings.Contains(string(re.Body), "invalid_grant") {
			return true
		}
	}
	s := err.Error()
	return strings.Contains(s, "invalid_grant") ||
		strings.Contains(s, "token expired and refresh token is not set")
}

// reauthMessage is the user-facing message for a refresh failure.
func reauthMessage(provider string, err error) string {
	return fmt.Sprintf("La sesión de %s expiró o fue revocada — vuelve a conectar la cuenta (%v)", provider, err)
}

// ── OAuth callback server ────────────────────────────────────────────────────

const oauthCallbackTimeout = 10 * time.Minute

var (
	oauthCallbackMu      sync.Mutex
	oauthCallbackServers = map[int]*http.Server{}
)

// newOAuthState returns a random value for the OAuth "state" parameter
// (CSRF protection: the callback only accepts the state it issued).
func newOAuthState() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// serveOAuthCallback runs a one-shot local callback server on port. Starting
// a new flow replaces a previous server still waiting on that port (the user
// clicked "Conectar" twice), and an abandoned flow shuts down after
// oauthCallbackTimeout instead of holding the port forever.
//
// onCode exchanges the code and stores the token; its error is shown to the user.
func serveOAuthCallback(port int, path, state, successHTML string, onCode func(code string) error) error {
	oauthCallbackMu.Lock()
	if old := oauthCallbackServers[port]; old != nil {
		_ = old.Close()
		delete(oauthCallbackServers, port)
	}
	mux := http.NewServeMux()
	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	oauthCallbackServers[port] = srv
	oauthCallbackMu.Unlock()

	shutdown := func() {
		oauthCallbackMu.Lock()
		if oauthCallbackServers[port] == srv {
			delete(oauthCallbackServers, port)
		}
		oauthCallbackMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}

	var once sync.Once
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if e := q.Get("error"); e != "" {
			http.Error(w, "Autorización cancelada o rechazada: "+e+" "+q.Get("error_description"), http.StatusBadRequest)
			return
		}
		if q.Get("state") != state {
			http.Error(w, "Estado OAuth inválido — inicia la conexión de nuevo desde la aplicación", http.StatusBadRequest)
			return
		}
		code := q.Get("code")
		if code == "" {
			http.Error(w, "Código de autorización no recibido", http.StatusBadRequest)
			return
		}
		if err := onCode(code); err != nil {
			http.Error(w, "Error al completar la autenticación: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, successHTML)
		once.Do(func() {
			go func() {
				time.Sleep(500 * time.Millisecond)
				shutdown()
			}()
		})
	})

	timer := time.AfterFunc(oauthCallbackTimeout, shutdown)
	err := srv.ListenAndServe()
	timer.Stop()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// oauthSuccessPage renders the small "you can close this window" page.
func oauthSuccessPage(title, body string) string {
	return `<!doctype html><html><head><meta charset="utf-8">
<style>body{font-family:system-ui,sans-serif;display:flex;align-items:center;justify-content:center;min-height:100vh;margin:0;background:#f8fafc}
.card{background:#fff;border-radius:12px;padding:48px;text-align:center;box-shadow:0 4px 24px rgba(0,0,0,.08);max-width:400px}
h2{color:#16a34a;margin-bottom:8px}p{color:#64748b}</style></head>
<body><div class="card"><h2>✅ ` + title + `</h2><p>` + body + `</p></div>
<script>setTimeout(function(){window.close()},2500)</script></body></html>`
}
