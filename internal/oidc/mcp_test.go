package oidc

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/manasseh-fikadu/bield/internal/config"
)

func TestMCPAccess(t *testing.T) {
	t.Parallel()
	const issuer = "https://issuer.test"
	const origin = "https://dashboard.test"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{
		cfg:         config.OIDC{Issuer: issuer, PublicURL: origin, AdminSubjects: []string{"ada"}, ViewerSubjects: []string{"bob"}},
		ready:       make(chan struct{}),
		mcpVerifier: gooidc.NewVerifier(issuer, &gooidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&key.PublicKey}}, &gooidc.Config{ClientID: origin + "/mcp"}),
	}
	close(s.ready)
	handler := s.ProtectMCP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := s.Authenticate(httptest.NewRequestWithContext(r.Context(), "GET", "/api/me", nil))
		if err != nil || id.Role != "viewer" || id.Login == "" || id.SessionKey != "" {
			t.Errorf("MCP identity: %+v, %v", id, err)
		}
		w.WriteHeader(http.StatusNoContent)
	}), nil)
	for _, tc := range []struct {
		name, header, claim string
		want                int
	}{
		{"Keycloak", "JWT", "Bearer", 204},
		{"RFC 9068", "at+jwt", "", 204},
		{"full media type", "application/at+jwt", "", 204},
		{"media type case", "at+JWT", "", 204},
		{"generic JWT", "JWT", "", 401},
		{"missing type", "", "", 401},
		{"ID token with access header", "at+jwt", "ID", 401},
		{"ID token header", "id+jwt", "Bearer", 401},
		{"access type in payload only", "JWT", "at+jwt", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := &jose.SignerOptions{}
			if tc.header != "" {
				opts.WithType(jose.ContentType(tc.header))
			}
			typed, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, opts)
			if err != nil {
				t.Fatal(err)
			}
			claims := map[string]any{"iss": issuer, "aud": origin + MCPPath, "sub": "ada", "exp": time.Now().Add(time.Hour).Unix(), "scope": mcpScope}
			if tc.claim != "" {
				claims["typ"] = tc.claim
			}
			token, err := jwt.Signed(typed).Claims(claims).Serialize()
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, origin+MCPPath, nil)
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("got %d, want %d", w.Code, tc.want)
			}
		})
	}

	for _, tc := range []struct {
		name, field string
		value       any
		want        int
	}{
		{"valid", "", "", 204},
		{"dashboard audience", "aud", "dashboard", 401},
		{"wrong issuer", "iss", "https://other.test", 401},
		{"ID token", "typ", "ID", 401},
		{"expired", "exp", 1, 401},
		{"no access", "sub", "denied", 403},
		{"wrong scope", "scope", "bield:readmore", 403},
		{"missing token", "", "", 401},
		{"wrong origin", "", "", 403},
		{"duplicate", "", "", 401},
		{"bad signature", "", "", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := map[string]any{"iss": issuer, "aud": origin + "/mcp", "sub": "ada", "exp": time.Now().Add(time.Hour).Unix(), "typ": "Bearer", "scope": "openid bield:read"}
			if tc.field != "" {
				claims[tc.field] = tc.value
			}
			token, err := jwt.Signed(signer).Claims(claims).Serialize()
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequestWithContext(t.Context(), "POST", origin+"/mcp", nil)
			if tc.name == "bad signature" {
				token += "bad"
			}
			if tc.name != "missing token" {
				r.Header.Set("Authorization", "Bearer "+token)
			} else {
				r.Header.Set("Cookie", SessionCookie+"=dashboard")
			}
			if tc.name == "duplicate" {
				r.Header.Add("Authorization", "Bearer "+token)
			}
			if tc.name == "wrong origin" {
				r.Header.Set("Origin", "https://other.test")
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("got %d, want %d", w.Code, tc.want)
			}
			if tc.want == 401 && !strings.Contains(w.Header().Get("WWW-Authenticate"), origin+"/.well-known/oauth-protected-resource/mcp") {
				t.Error("missing discovery challenge")
			}
		})
	}

	for _, tc := range []struct {
		name, sub, scope  string
		enabled, canWrite bool
	}{
		{"disabled", "ada", "bield:read bield:write", false, false},
		{"viewer", "bob", "bield:read bield:write", true, false},
		{"admin read", "ada", "bield:read", true, false},
		{"admin unrelated", "ada", "bield:read bield:write-other", true, false},
		{"admin write", "ada", "bield:read bield:write", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dispatch := func(write bool) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if write != tc.canWrite {
						t.Error("incorrect tool catalog")
					}
					id, err := s.Authenticate(httptest.NewRequestWithContext(r.Context(), http.MethodPut, "/api/alerts/1/ack", nil))
					if tc.canWrite && (err != nil || id.Role != "admin") || !tc.canWrite && err == nil {
						t.Error("incorrect write authorization")
					}
					w.WriteHeader(http.StatusNoContent)
				})
			}
			var admin http.Handler
			if tc.enabled {
				admin = dispatch(true)
			}
			h := s.ProtectMCP(dispatch(false), admin)
			token, err := jwt.Signed(signer).Claims(map[string]any{"iss": issuer, "aud": origin + MCPPath, "sub": tc.sub, "exp": time.Now().Add(time.Hour).Unix(), "typ": "Bearer", "scope": tc.scope}).Serialize()
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, origin+MCPPath, nil)
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusNoContent {
				t.Fatal(w.Code)
			}
			meta := httptest.NewRecorder()
			h.ServeHTTP(meta, httptest.NewRequestWithContext(t.Context(), http.MethodGet, origin+MCPMetadata, nil))
			if strings.Contains(meta.Body.String(), "bield:write") != tc.enabled {
				t.Error("wrong advertised scopes")
			}
		})
	}
}

type keySet func(context.Context) error

func (k keySet) VerifySignature(ctx context.Context, _ string) ([]byte, error) { return nil, k(ctx) }

// A provider that is down says nothing about the token, so the client must
// keep it.
func TestMCPAccess_keysUnavailable(t *testing.T) {
	t.Parallel()
	const issuer, origin = "https://issuer.test", "https://dashboard.test"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	token, err := jwt.Signed(signer).Claims(map[string]any{"iss": issuer, "aud": origin + MCPPath, "sub": "ada", "exp": time.Now().Add(time.Hour).Unix()}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	down := httptest.NewTestServer(t, http.NotFoundHandler())
	down.Close()
	for name, tc := range map[string]struct {
		keys gooidc.KeySet
		want int
	}{
		"down":          {gooidc.NewRemoteKeySet(t.Context(), down.URL), http.StatusServiceUnavailable},
		"bad signature": {keySet(func(context.Context) error { return errors.New("no key matches") }), http.StatusUnauthorized},
	} {
		s := &Service{
			cfg:         config.OIDC{Issuer: issuer, PublicURL: origin},
			ready:       make(chan struct{}),
			mcpVerifier: gooidc.NewVerifier(issuer, tc.keys, &gooidc.Config{ClientID: origin + MCPPath}),
		}
		close(s.ready)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, origin+MCPPath, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.ProtectMCP(http.NotFoundHandler(), nil).ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: got %d, want %d", name, w.Code, tc.want)
		}
		if down := tc.want == http.StatusServiceUnavailable; down != (w.Header().Get("Retry-After") != "") || down == (w.Header().Get("WWW-Authenticate") != "") {
			t.Errorf("%s: headers %v", name, w.Header())
		}
	}
}

// The tool's context lasts as long as the token, not as long as its check may.
func TestMCPAccess_deadlineAndOrigin(t *testing.T) {
	t.Parallel()
	const issuer, origin = "https://issuer.test", "https://dashboard.test:443"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().Add(time.Hour).Truncate(time.Second)
	token, err := jwt.Signed(signer).Claims(map[string]any{"iss": issuer, "aud": origin + MCPPath, "sub": "ada", "exp": expiry.Unix(), "typ": "Bearer", "scope": "bield:read"}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{
		cfg:         config.OIDC{Issuer: issuer, PublicURL: origin, ViewerSubjects: []string{"ada"}},
		ready:       make(chan struct{}),
		mcpVerifier: gooidc.NewVerifier(issuer, &gooidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&key.PublicKey}}, &gooidc.Config{ClientID: origin + MCPPath}),
	}
	close(s.ready)
	h := s.ProtectMCP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, ok := r.Context().Deadline(); !ok || !got.Equal(expiry) {
			t.Errorf("deadline %v, want %v", got, expiry)
		}
		w.WriteHeader(http.StatusNoContent)
	}), nil)
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, origin+MCPPath, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Origin", "https://dashboard.test")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Errorf("got %d", w.Code)
	}
}
