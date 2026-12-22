package oidc

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"

	"github.com/manasseh-fikadu/bield/internal/config"
)

type memory map[string][]byte

func (m memory) LoadOIDC(_ context.Context, k string) ([]byte, error) { return m[k], nil }
func (m memory) SaveOIDC(_ context.Context, k string, b []byte, _ time.Time) error {
	m[k] = b
	return nil
}
func (m memory) DeleteOIDC(_ context.Context, k string) error { delete(m, k); return nil }

func TestProvider(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var refresh atomic.Int32
	var auth atomic.Value
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		issuer := "https://" + r.Host
		out := map[string]any{}
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			out = map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys"}
		case "/keys":
			out["keys"] = []jose.JSONWebKey{{Key: &key.PublicKey}}
		case "/token":
			q, ok := auth.Load().(url.Values)
			if !ok {
				t.Error("unexpected exchange")
				return
			}
			nonce := q.Get("nonce")
			out["access_token"] = "access"
			out["expires_in"] = 30
			group := "staff"
			if r.FormValue("grant_type") == "refresh_token" {
				switch refresh.Add(1) {
				case 1:
					w.WriteHeader(http.StatusTooManyRequests)
					out = map[string]any{"error": "temporarily_unavailable"}
				case 2:
					if r.FormValue("refresh_token") != "original" {
						t.Error("wrong initial token")
					}
					group = "guest"
					out["refresh_token"] = "rotated"
					out["expires_in"] = 3600
				case 3:
					if r.FormValue("refresh_token") != "rotated" {
						t.Error("missing rotated credential")
					}
					out = map[string]any{"error": "invalid_grant"}
					w.WriteHeader(http.StatusBadRequest)
				default:
					t.Error("duplicate refresh")
				}
			} else {
				if oauth2.S256ChallengeFromVerifier(r.FormValue("code_verifier")) != q.Get("code_challenge") {
					t.Error("PKCE mismatch")
				}
				if r.FormValue("code") != "missing" {
					out["refresh_token"] = "original"
				}
				if r.FormValue("code") == "bad" {
					nonce = "invalid"
				}
			}
			signed, err := jwt.Signed(signer).Claims(map[string]any{"iss": issuer, "sub": "person", "name": "Ada", "aud": "client", "exp": time.Now().Add(time.Hour).Unix(), "nonce": nonce, "groups": []string{group}}).Serialize()
			if err != nil {
				t.Error(err)
			}
			out["id_token"] = signed
		default:
			t.Error("unexpected path")
		}
		if err := json.NewEncoder(w).Encode(out); err != nil {
			t.Error(err)
		}
	}))
	defer provider.Close()
	cfg := config.OIDC{Issuer: provider.URL, ClientID: "client", ClientSecret: "secret", PublicURL: "https://dashboard.test", SessionTTL: 8 * time.Hour, TokenEncryptionKey: make([]byte, 32), DefaultRole: "viewer", AdminGroups: []string{"staff"}, OfflineAccessEnabled: true}
	store := memory{}
	now := time.Now()
	start := func() *Service {
		t.Helper()
		s, err := newService(t.Context(), cfg, store, provider.Client())
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-s.ready:
		case <-time.After(5 * time.Second):
			t.Fatal("provider not ready")
		}
		s.now = func() time.Time { return now }
		return s
	}
	s := start()
	signin := func(code string, status int) *http.Request {
		t.Helper()
		w := httptest.NewRecorder()
		s.Login(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/oidc/login?return_to=/devices", nil))
		u, err := url.Parse(w.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		auth.Store(q)
		if q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" || !strings.Contains(q.Get("scope"), "offline_access") || q.Get("prompt") != "consent" {
			t.Fatal("missing authorization parameters")
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/oidc/callback?code="+code+"&state="+q.Get("state"), nil)
		submit := func(expected int) *httptest.ResponseRecorder {
			t.Helper()
			rec := httptest.NewRecorder()
			s.Callback(rec, r)
			if rec.Code != expected {
				t.Fatalf("callback %s got %d, want %d", code, rec.Code, expected)
			}
			return rec
		}
		submit(http.StatusBadRequest)
		r.AddCookie(w.Result().Cookies()[0])
		rec := submit(status)
		submit(http.StatusBadRequest)
		if status != http.StatusSeeOther {
			return nil
		}
		if rec.Header().Get("Location") != cfg.PublicURL+"/devices" {
			t.Fatal("return path")
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		for _, c := range rec.Result().Cookies() {
			if c.Name == SessionCookie {
				if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
					t.Fatal("cookie flags")
				}
				req.AddCookie(c)
				encrypted := store[digest(c.Value)]
				if len(encrypted) == 0 || bytes.Contains(encrypted, []byte("original")) || bytes.Contains(encrypted, []byte("person")) {
					t.Fatal("session encryption")
				}
			}
		}
		return req
	}
	signin("bad", http.StatusBadRequest)
	signin("missing", http.StatusInternalServerError)
	req := signin("ok", http.StatusSeeOther)
	cfg.SessionTTL = 3 * time.Hour
	s = start()
	id, err := s.Authenticate(req)
	if err != nil || id.Role != "admin" || id.Name != "Ada" || !id.Expires.Equal(now.Add(cfg.SessionTTL)) {
		t.Fatalf("restart: %+v %v", id, err)
	}
	cfg.SessionTTL = 8 * time.Hour
	s = start()
	now = now.Add(time.Minute)
	if _, err := s.Authenticate(req); !errors.Is(err, ErrTemporary) {
		t.Fatalf("rate limit: %v", err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			renewed, err := s.Authenticate(req)
			if err != nil || renewed.Role != "viewer" || renewed.Login != id.Login || !renewed.Expires.Equal(id.Expires) {
				t.Errorf("renewal: %+v %v", renewed, err)
			}
		})
	}
	wg.Wait()
	if refresh.Load() != 2 {
		t.Fatalf("refresh count %d", refresh.Load())
	}
	now = now.Add(time.Hour)
	if _, err := s.Authenticate(req); !errors.Is(err, ErrLoginRequired) || len(store) != 0 {
		t.Fatalf("revocation: %v", err)
	}
	now = time.Now()
	req = signin("ok", http.StatusSeeOther)
	maker, err := s.Authenticate(req)
	if err != nil || maker.SessionKey == "" {
		t.Fatal("no session key", err)
	}
	if delegated, err := s.Session(t.Context(), maker.SessionKey); err != nil || delegated.Login != maker.Login {
		t.Fatal("delegated identity", err)
	}
	w := httptest.NewRecorder()
	s.Logout(w, req)
	if _, err := s.Session(t.Context(), maker.SessionKey); !errors.Is(err, ErrLoginRequired) {
		t.Fatal("delegation survived logout")
	}

	if w.Code != http.StatusNoContent || len(store) != 0 {
		t.Fatal("logout")
	}
	if _, err := s.Authenticate(req); !errors.Is(err, ErrLoginRequired) {
		t.Fatal("session replay")
	}
	req = signin("ok", http.StatusSeeOther)
	now = now.Add(cfg.SessionTTL)
	if _, err := s.Authenticate(req); !errors.Is(err, ErrLoginRequired) || len(store) != 0 {
		t.Fatal("absolute expiry")
	}
}

func TestLocal(t *testing.T) {
	for _, path := range []string{"//external", "https://external", "/\\external", "/%2fexternal", "/%5cexternal"} {
		if local(path) != "/" {
			t.Errorf("accepted %q", path)
		}
	}
}

func TestProviderErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		want   error
	}{
		{http.StatusUnauthorized, "invalid_client", ErrConfiguration},
		{http.StatusBadRequest, "invalid_grant", ErrLoginRequired},
		{http.StatusBadGateway, "", ErrTemporary},
		{http.StatusTooManyRequests, "", ErrTemporary},
	} {
		err := providerError(&oauth2.RetrieveError{Response: &http.Response{StatusCode: tc.status}, ErrorCode: tc.code})
		if !errors.Is(err, tc.want) {
			t.Errorf("%d %s: %v", tc.status, tc.code, err)
		}
	}
}

func TestRefreshWithoutClaims(t *testing.T) {
	s := &Service{now: time.Now}
	g := grant{Subject: "person"}
	tok := &oauth2.Token{AccessToken: "access", RefreshToken: "refresh", Expiry: time.Now().Add(time.Hour)}
	if err := s.update(t.Context(), &g, tok); err != nil || !g.Stale {
		t.Fatalf("subject only: %v", err)
	}
	s.cfg.ViewerGroups = []string{"staff"}
	if err := s.update(t.Context(), &g, tok); !errors.Is(err, ErrLoginRequired) {
		t.Fatalf("groups: %v", err)
	}
}

type discoveryTransport func(*http.Request) (*http.Response, error)

func (f discoveryTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDiscoveryRecovery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		client := &http.Client{Transport: discoveryTransport(func(r *http.Request) (*http.Response, error) {
			if attempts.Add(1) <= 2 {
				return nil, ErrTemporary
			}
			w := httptest.NewRecorder()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.WriteString(`{"issuer":"https://id.test","authorization_endpoint":"https://id.test/auth","token_endpoint":"https://id.test/token","jwks_uri":"https://id.test/keys"}`)
			return w.Result(), nil
		})}
		s, err := newService(t.Context(), config.OIDC{Issuer: "https://id.test", TokenEncryptionKey: make([]byte, 32)}, memory{}, client)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			wait             time.Duration
			attempts, status int
		}{{0, 1, 503}, {time.Second, 2, 503}, {time.Second, 2, 503}, {time.Second, 3, 302}} {
			time.Sleep(tc.wait)
			synctest.Wait()
			w := httptest.NewRecorder()
			s.Login(w, httptest.NewRequestWithContext(t.Context(), "GET", "/", nil))
			if int(attempts.Load()) != tc.attempts || w.Code != tc.status || w.Code == 503 && w.Header().Get("Retry-After") == "" {
				t.Fatalf("attempts=%d status=%d", attempts.Load(), w.Code)
			}
		}
	})
}
