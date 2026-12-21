package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/manasseh-fikadu/bield/internal/api"
	"github.com/manasseh-fikadu/bield/internal/oidc"
	"github.com/manasseh-fikadu/bield/internal/store"
	"github.com/manasseh-fikadu/bield/internal/tailnet"
)

type testOIDC struct {
	id  oidc.Identity
	err error
}

func (*testOIDC) Login(w http.ResponseWriter, _ *http.Request)    { w.WriteHeader(http.StatusFound) }
func (*testOIDC) Callback(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusFound) }
func (*testOIDC) Logout(w http.ResponseWriter, _ *http.Request)   { w.WriteHeader(http.StatusNoContent) }
func (p *testOIDC) Authenticate(r *http.Request) (oidc.Identity, error) {
	if _, err := r.Cookie(oidc.SessionCookie); err != nil {
		return oidc.Identity{}, oidc.ErrLoginRequired
	}
	return p.id, p.err
}

func TestOIDCDashboard(t *testing.T) {
	t.Parallel()
	p := &testOIDC{id: oidc.Identity{Login: "oidc:user", Name: alice, Role: "viewer", Expires: time.Now().Add(time.Hour)}}
	opts := withTailnet(t, testTailnet(), api.Options{AuthMode: "oidc", OIDC: p, OIDCPublicURL: "https://ui.example.org"})
	opts.WhoIs = func(context.Context, string) (*tailnet.Identity, error) {
		t.Fatal("dashboard called WhoIs")
		return nil, nil
	}
	h := api.New(opts)
	req := func(method, path string) *http.Request {
		r := newRequest(t, method, path, laptopIP)
		r.Host = "ui.example.org"
		r.AddCookie(&http.Cookie{Name: oidc.SessionCookie, Value: "session", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		r.Header.Set(api.CSRFHeader, "1")
		return r
	}
	for _, path := range []string{"/api/me", "/api/stream", "/api/access", "/api/snapshot"} {
		r := newRequest(t, "GET", path, laptopIP)
		r.Header.Set("X-Forwarded-User", alice)
		if rec := serve(h, r); rec.Code != 401 || !strings.Contains(rec.Body.String(), "login_required") {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	for _, path := range []string{"/api/health", "/auth/oidc/login", "/auth/oidc/callback"} {
		r := req("GET", path)
		r.Header.Del("Cookie")
		if rec := serve(h, r); rec.Code >= 400 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
	r := req("GET", "/api/me")
	if me := getMe(t, h, r); me.AuthMethod != "oidc" || me.Login != p.id.Login || me.Role != api.RoleViewer {
		t.Fatal(me)
	}
	if rec := serve(h, req("GET", "/api/access")); rec.Code != 403 {
		t.Fatal(rec.Code)
	}
	for _, tt := range []struct {
		err    error
		status int
		code   string
	}{
		{oidc.ErrDenied, 403, "access_denied"}, {oidc.ErrTemporary, 503, "temporary"}, {oidc.ErrConfiguration, 500, "configuration_error"}, {oidc.ErrLoginRequired, 401, "login_required"},
	} {
		p.err = tt.err
		rec := serve(h, r)
		if rec.Code != tt.status || !strings.Contains(rec.Body.String(), tt.code) || (tt.status == 503 && rec.Header().Get("Retry-After") == "") {
			t.Fatalf("%v: %d %s", tt.err, rec.Code, rec.Body)
		}
	}
	p.err = nil
	p.id.Role = "admin"
	if rec := serve(h, req("GET", "/api/access")); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	for _, r := range []*http.Request{req("POST", "/api/tokens"), req("PATCH", "/api/access"), req("DELETE", "/api/access/users/alice")} {
		if rec := serve(h, r); rec.Code != 403 {
			t.Fatal(r.URL.Path, rec.Code)
		}
	}
	token, _, err := opts.Store.NewToken(t.Context(), "cli", store.Viewer, alice, time.Now(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	if me := getMe(t, h, r); me.Token != "cli" || me.Role != api.RoleViewer {
		t.Fatal(me)
	}
	for _, bad := range []string{"bad", token + "bad"} {
		r.Header.Set("Authorization", "Bearer "+bad)
		if rec := serve(h, r); rec.Code != 401 || strings.Contains(rec.Body.String(), "login_required") {
			t.Fatal(rec.Code, rec.Body)
		}
	}
	r = req("POST", "/auth/oidc/logout")
	r.Header.Del(api.CSRFHeader)
	if rec := serve(h, r); rec.Code != 403 {
		t.Fatal(rec.Code)
	}
	r.Header.Set(api.CSRFHeader, "1")
	r.Header.Set("Origin", "http://ui.example.org")
	if rec := serve(h, r); rec.Code != 403 {
		t.Fatal(rec.Code)
	}
	r.Header.Set("Origin", "https://ui.example.org")
	if rec := serve(h, r); rec.Code != 204 {
		t.Fatal(rec.Code)
	}
	p.id.Expires = time.Now().Add(250 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	rec := serve(h, req("GET", "/api/stream").WithContext(ctx))
	if rec.Code != 200 || ctx.Err() != nil || time.Now().Before(p.id.Expires) || rec.Body.Len() == 0 {
		t.Fatalf("stream ended at %s, deadline %s, status %d", time.Now(), p.id.Expires, rec.Code)
	}
}

func TestOIDCBoth(t *testing.T) {
	t.Parallel()
	opts := withTailnet(t, testTailnet(), api.Options{AuthMode: "both", OIDC: &testOIDC{}, OIDCPublicURL: "https://" + bieldHost})
	h := api.New(opts)
	r := newRequest(t, "GET", "/api/me", laptopIP)
	if me := getMe(t, h, r); me.AuthMethod != "tailscale" || me.Login != alice {
		t.Fatal(me)
	}
	r.Header.Set("Sec-Fetch-Mode", "cors")
	if rec := serve(h, r); rec.Code != 401 || !strings.Contains(rec.Body.String(), "choose_login") {
		t.Fatal(rec.Code, rec.Body)
	}
	for _, tt := range []struct{ method, path, code string }{
		{"GET", "/auth/oidc/login", "login_required"}, {"POST", "/auth/oidc/logout", "signed_out"}, {"POST", "/auth/tailscale/login", ""},
	} {
		rec := send(t, h, tt.method, tt.path, laptopIP, "")
		res := rec.Result()
		cookies := res.Cookies()
		_ = res.Body.Close()
		if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly {
			t.Fatal(rec.Code, cookies)
		}
		r.Header.Del("Cookie")
		r.AddCookie(cookies[0])
		if tt.code == "" {
			if me := getMe(t, h, r); me.Login != alice {
				t.Fatal(me)
			}
		} else if rec := serve(h, r); rec.Code != 401 || !strings.Contains(rec.Body.String(), tt.code) {
			t.Fatal(rec.Code, rec.Body)
		}
	}
}
