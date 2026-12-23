// Package oidc implements browser sign-in and renewable server-side sessions.
package oidc

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/manasseh-fikadu/bield/internal/config"
)

const (
	SessionCookie     = "__Host-bield-oidc"
	transactionCookie = "__Host-bield-login"
	transactionTTL    = 5 * time.Minute
)

var (
	ErrLoginRequired = errors.New("login required")
	ErrTemporary     = errors.New("sign-in temporarily unavailable")
	ErrDenied        = errors.New("access denied")
	ErrConfiguration = errors.New("OIDC configuration error")
	errGrant         = errors.New("OIDC requires a refresh token and a bearer access token with an expiry")
)

type Identity struct {
	Login, Name, Role string
	SessionKey        string `json:"-"`
	Expires           time.Time
}

type Sessions interface {
	LoadOIDC(context.Context, string) ([]byte, error)
	SaveOIDC(context.Context, string, []byte, time.Time) error
	DeleteOIDC(context.Context, string) error
}

type transaction struct {
	browser, nonce, verifier, path string
	expires                        time.Time
}

type Service struct {
	cfg                   config.OIDC
	store                 Sessions
	oauth                 oauth2.Config
	verifier, mcpVerifier *oidc.IDTokenVerifier
	client                *http.Client
	aead                  cipher.AEAD
	now                   func() time.Time
	mu                    sync.Mutex
	ready                 chan struct{}
	pending               map[string]transaction
	locks                 [256]sync.Mutex
}

func New(ctx context.Context, cfg config.OIDC, store Sessions) (*Service, error) {
	return newService(ctx, cfg, store, &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
}

func newService(ctx context.Context, cfg config.OIDC, store Sessions, client *http.Client) (*Service, error) {
	block, err := aes.NewCipher(cfg.TokenEncryptionKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	s := &Service{cfg: cfg, store: store, client: client, aead: aead, now: time.Now, pending: make(map[string]transaction), ready: make(chan struct{})}
	go s.discover(oidc.ClientContext(ctx, client))
	return s, nil
}

// Publish the complete provider once. Discovery never blocks monitoring or
// creates a new retry loop for each browser request.
func (s *Service) discover(ctx context.Context) {
	for delay := time.Second; ctx.Err() == nil; delay = min(2*delay, time.Minute) {
		err := s.configure(ctx)
		if err == nil {
			close(s.ready)
			return
		}
		slog.WarnContext(ctx, "OIDC discovery unavailable", "error", err, "retry", delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (s *Service) available() bool {
	select {
	case <-s.ready:
		return true
	default:
		return false
	}
}

func (s *Service) configure(ctx context.Context) error {
	cfg := s.cfg
	p, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return errors.New("OIDC discovery failed")
	}
	endpoint := p.Endpoint()
	var metadata struct {
		Keys    string   `json:"jwks_uri"`
		Methods []string `json:"token_endpoint_auth_methods_supported"`
	}
	if p.Claims(&metadata) != nil {
		return errors.New("invalid provider metadata")
	}
	// Auto-detection retries failed requests, including rate limits, with
	// a second auth method. Discovery defaults to client_secret_basic.
	switch {
	case metadata.Methods == nil || slices.Contains(metadata.Methods, "client_secret_basic"):
		endpoint.AuthStyle = oauth2.AuthStyleInHeader
	case slices.Contains(metadata.Methods, "client_secret_post"):
		endpoint.AuthStyle = oauth2.AuthStyleInParams
	default:
		return errors.New("OIDC provider does not support client secret authentication")
	}
	for _, raw := range []string{endpoint.AuthURL, endpoint.TokenURL, metadata.Keys} {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || u.User != nil || u.Scheme != "https" {
			return errors.New("invalid OIDC endpoint")
		}
	}
	scopes := []string{oidc.ScopeOpenID, "profile", "email"}
	if cfg.OfflineAccessEnabled {
		scopes = append(scopes, oidc.ScopeOfflineAccess)
	}
	s.oauth = oauth2.Config{ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, RedirectURL: cfg.PublicURL + "/auth/oidc/callback", Endpoint: endpoint, Scopes: scopes}
	s.verifier = p.VerifierContext(ctx, &oidc.Config{ClientID: cfg.ClientID})
	s.mcpVerifier = p.VerifierContext(ctx, &oidc.Config{ClientID: cfg.PublicURL + MCPPath, SupportedSigningAlgs: []string{"RS256"}})
	return nil
}

func cookie(name, value string, expiry time.Time) *http.Cookie {
	c := &http.Cookie{Name: name, Value: value, Secure: true, HttpOnly: true, Path: "/", SameSite: http.SameSiteLaxMode, Expires: expiry}
	if value == "" {
		c.MaxAge = -1
	}
	return c
}

func local(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || !strings.HasPrefix(raw, "/") || strings.HasPrefix(u.Path, "//") || strings.ContainsAny(u.Path, "\\\r\n\t") || strings.HasPrefix(raw, "//") {
		return "/"
	}
	return raw
}

func (s *Service) Login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.available() {
		failure(w, ErrTemporary)
		return
	}
	state := rand.Text()
	now := s.now()
	tx := transaction{browser: rand.Text(), nonce: rand.Text(), verifier: oauth2.GenerateVerifier(), path: local(r.URL.Query().Get("return_to")), expires: now.Add(transactionTTL)}
	s.mu.Lock()
	for k, v := range s.pending {
		if !now.Before(v.expires) {
			delete(s.pending, k)
		}
	}
	if len(s.pending) >= 4096 {
		s.mu.Unlock()
		failure(w, ErrTemporary)
		return
	}
	s.pending[state] = tx
	s.mu.Unlock()
	http.SetCookie(w, cookie(transactionCookie, tx.browser, tx.expires))
	opts := []oauth2.AuthCodeOption{oidc.Nonce(tx.nonce), oauth2.S256ChallengeOption(tx.verifier)}
	if s.cfg.OfflineAccessEnabled {
		opts = append(opts, oauth2.SetAuthURLParam("prompt", "consent"))
	}
	http.Redirect(w, r, s.oauth.AuthCodeURL(state, opts...), http.StatusFound)
}

func failure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrDenied):
		http.Error(w, ErrDenied.Error(), http.StatusForbidden)
	case errors.Is(err, ErrTemporary):
		w.Header().Set("Retry-After", "5")
		http.Error(w, ErrTemporary.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, errGrant):
		http.Error(w, errGrant.Error(), http.StatusInternalServerError)
	case errors.Is(err, ErrConfiguration):
		http.Error(w, ErrConfiguration.Error(), http.StatusInternalServerError)
	default:
		http.Error(w, "Sign-in failed", http.StatusBadRequest)
	}
}

func (s *Service) Callback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	if !s.available() {
		failure(w, ErrTemporary)
		return
	}
	q := r.URL.Query()
	c, err := r.Cookie(transactionCookie)
	state := q.Get("state")
	s.mu.Lock()
	tx, ok := s.pending[state]
	valid := ok && err == nil && c.Value == tx.browser
	if valid {
		delete(s.pending, state)
	}
	s.mu.Unlock()
	if !valid {
		failure(w, ErrLoginRequired)
		return
	}
	http.SetCookie(w, cookie(transactionCookie, "", time.Time{}))
	if !s.now().Before(tx.expires) || q.Has("error") || q.Get("code") == "" {
		failure(w, ErrLoginRequired)
		return
	}
	ctx := oidc.ClientContext(r.Context(), s.client)
	tok, err := s.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(tx.verifier))
	if err != nil {
		failure(w, providerError(err))
		return
	}
	g := grant{Nonce: tx.nonce}
	if err := s.update(ctx, &g, tok); err != nil {
		failure(w, err)
		return
	}
	if s.cfg.Role(g.Subject, g.Claims) == "" {
		failure(w, ErrDenied)
		return
	}
	g.Created = s.now()
	g.Deadline = g.Created.Add(s.cfg.SessionTTL)
	id := rand.Text()
	if err := s.save(ctx, digest(id), g); err != nil {
		failure(w, err)
		return
	}
	http.SetCookie(w, cookie(SessionCookie, id, g.Deadline))
	http.Redirect(w, r, s.cfg.PublicURL+tx.path, http.StatusSeeOther)
}

func digest(value string) string {
	h := sha256.Sum256([]byte(value))
	return base64.RawURLEncoding.EncodeToString(h[:])
}
