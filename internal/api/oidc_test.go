package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/manasseh-fikadu/bield/internal/api"
	"github.com/manasseh-fikadu/bield/internal/oidc"
	"github.com/manasseh-fikadu/bield/internal/settings"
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
func (p *testOIDC) Session(_ context.Context, key string) (oidc.Identity, error) {
	if key == "" || key != p.id.SessionKey {
		return oidc.Identity{}, oidc.ErrLoginRequired
	}
	return p.id, p.err
}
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
	for _, r := range []*http.Request{req("PATCH", "/api/access"), req("DELETE", "/api/access/users/alice")} {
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

func TestOIDCNativeNavigation(t *testing.T) {
	t.Parallel()
	const public = "https://ui.example.org:9443"
	h := api.New(withTailnet(t, testTailnet(), api.Options{AuthMode: "oidc", OIDC: &testOIDC{}, OIDCPublicURL: public}))
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/alerts?alert=3", 302}, {"/auth/oidc/login?return_to=%2Fdevices", 302}, {"/auth/oidc/callback?code=test", 421}, {"/api/me", 401}, {"/api/health", 200},
	} {
		r := newRequest(t, "GET", tc.path, laptopIP)
		r.Header.Set("Accept", "text/html")
		rec := serve(h, r)
		if rec.Code != tc.status || tc.status == 302 && rec.Header().Get("Location") != public+tc.path {
			t.Errorf("%s: %d %s", tc.path, rec.Code, rec.Header().Get("Location"))
		}
	}
	r := newRequest(t, "GET", "/", laptopIP)
	r.Host = "untrusted.example.org"
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	if rec := serve(h, r); rec.Code != 421 {
		t.Fatal(rec.Code)
	}
}

func TestOIDCLoginLimits(t *testing.T) {
	t.Parallel()
	h := api.ProxyHandler(api.New(withTailnet(t, testTailnet(), api.Options{AuthMode: "oidc", OIDC: &testOIDC{}, OIDCPublicURL: "https://" + bieldHost, OIDCTrustedProxies: []netip.Addr{phoneIP}})))
	login := func(peer netip.Addr, ip string, want int) {
		t.Helper()
		r := newRequest(t, "GET", "/auth/oidc/login", peer)
		r.Header.Set("X-Forwarded-For", ip)
		rec := serve(h, r)
		if rec.Code != want || want == 429 && (rec.Header().Get("Retry-After") == "" || rec.Header().Get("Set-Cookie") != "") {
			t.Fatalf("%s %s: %d", peer, ip, rec.Code)
		}
	}
	for i := range 10 {
		login(laptopIP, "192.0.2."+strconv.Itoa(i), 302)
		login(phoneIP, "192.0.2.40", 302)
	}
	login(laptopIP, "192.0.2.99", 429)
	login(phoneIP, "192.0.2.40", 429)
	login(phoneIP, "192.0.2.41", 302)
}

func TestOIDCTokenAndActivity(t *testing.T) {
	t.Parallel()
	p := &testOIDC{id: oidc.Identity{Login: "oidc:user", Name: "Ada", Role: "viewer", SessionKey: "digest", Expires: time.Now().Add(time.Hour)}}
	h := api.New(withTailnet(t, testTailnet(), api.Options{AuthMode: "oidc", OIDC: p, OIDCPublicURL: "https://" + bieldHost}))
	browser := func(method, path, body string) *http.Request {
		r := newRequestBody(t, method, path, laptopIP, strings.NewReader(body))
		r.Header.Set("Cookie", oidc.SessionCookie+"=session")
		return r
	}
	const body = `{"name":"cli","role":"admin","days":90}`
	if rec := serve(h, browser("POST", "/api/tokens", body)); rec.Code != 403 {
		t.Fatal(rec.Code)
	}
	p.id.Role = "admin"
	rec := serve(h, browser("POST", "/api/tokens", body))
	var made api.NewAPITokenResult
	if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &made) != nil || made.Secret == "" || !made.Token.FixedRole || made.Token.MakerName != "Ada" || !made.Token.ExpiresAt.Equal(made.Token.CreatedAt.AddDate(0, 0, 90)) || strings.Contains(rec.Body.String(), "digest") {
		t.Fatalf("make token: %d", rec.Code)
	}
	p.id.Name = "Grace"
	rec = serve(h, browser("GET", "/api/events", ""))
	var events api.EventList
	if json.Unmarshal(rec.Body.Bytes(), &events) != nil || len(events.Events) == 0 || events.Events[0].Actor != p.id.Login || events.Events[0].ActorName != "Ada" {
		t.Fatalf("events: %s", rec.Body)
	}
	check := func(path string, want int) {
		t.Helper()
		rec := withToken(t, h, "GET", path, laptopIP, made.Secret, "")
		if rec.Code != want {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	check("/api/access", 200)
	check("/api/tokens", 403)
	path := "/api/tokens/" + jsonInt(made.Token.ID)
	if rec := withToken(t, h, "DELETE", path, laptopIP, made.Secret, ""); rec.Code != 403 {
		t.Fatal("token revoked itself", rec.Code)
	}
	p.id.Role = "viewer"
	if rec := serve(h, browser("DELETE", path, "")); rec.Code != 403 {
		t.Fatal("viewer revoked a token", rec.Code)
	}
	check("/api/access", 200)
	p.id.Expires = time.Now().Add(-time.Minute)
	p.err = oidc.ErrTemporary
	check("/api/access", 200)
	p.err = oidc.ErrLoginRequired
	check("/api/snapshot", 200)
	p.err = nil
	p.id = oidc.Identity{Login: "oidc:other", Name: "Grace", Role: "admin", Expires: time.Now().Add(time.Hour)}
	rec = serve(h, browser("GET", "/api/tokens", ""))
	var tokens []api.APIToken
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &tokens) != nil || len(tokens) != 1 || tokens[0].ActsAs != api.RoleAdmin || !tokens[0].FixedRole || tokens[0].MakerName != "Ada" || strings.Contains(rec.Body.String(), made.Secret) {
		t.Fatal("second admin could not safely list tokens")
	}
	if rec := serve(h, browser("DELETE", path, "")); rec.Code != 204 {
		t.Fatal(rec.Code)
	}
	check("/api/snapshot", 401)
	rec = serve(h, browser("GET", "/api/tokens", ""))
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &tokens) != nil || len(tokens) != 1 || tokens[0].RevokedBy != p.id.Login || tokens[0].RevokedAt == nil || tokens[0].CreatedBy != made.Token.CreatedBy {
		t.Fatal("revocation must retain the original creator and identify the revoking admin")
	}
}

func TestOIDCProxyEditor(t *testing.T) {
	t.Parallel()
	e := newEditorEnv(t)
	p := &testOIDC{id: oidc.Identity{Login: "oidc:user", Role: "admin", Expires: time.Now().Add(time.Hour)}}
	e.opts.AuthMode, e.opts.OIDC, e.opts.OIDCPublicURL = "oidc", p, "https://ui.example.org"
	// Keep the fixture handler for installing the fake editor only.
	dashboard := api.New(e.opts)
	if !e.install(t).OK {
		t.Fatal("install")
	}
	const cookie = oidc.SessionCookie + "=session"
	for _, method := range []string{"GET", "POST"} {
		path := "/api/devices/laptop/editor"
		if method == "POST" {
			path += "/start"
		}
		r := newRequestBody(t, method, path, laptopIP, strings.NewReader(""))
		r.Host = "ui.example.org"
		r.Header.Set("Cookie", cookie)
		rec := serve(dashboard, r)
		var open api.EditorOpen
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &open) != nil || open.URL != "https://ui.example.org:4710" {
			t.Fatalf("%s: %d %s", method, rec.Code, rec.Body)
		}
	}
	for _, tc := range []struct {
		host, origin string
		want         int
	}{
		{"ui.example.org:4710", "", 200}, {"ui.example.org:4711", "", 421}, {"other.example.org:4710", "", 421}, {"ui.example.org:4710", "https://ui.example.org", 403},
	} {
		r := portRequest(t, "GET", "http://bield.example.ts.net:4710/", map[string]string{"Cookie": cookie})
		r.Host = tc.host
		if tc.origin != "" {
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "websocket")
			r.Header.Set("Origin", tc.origin)
		}
		if code, b := e.doPort(t, laptopIP, r); code != tc.want || code == 200 && !strings.Contains(b, `cookie ""`) {
			t.Fatalf("%s %d %s", tc.host, code, b)
		}
	}
}

func TestProxyListener(t *testing.T) {
	t.Parallel()
	p := &testOIDC{id: oidc.Identity{Login: "oidc:user", Role: "viewer", Expires: time.Now().Add(time.Hour)}}
	opts := withTailnet(t, testTailnet(), api.Options{AuthMode: "oidc", OIDC: p, OIDCPublicURL: "https://ui.example.org"})
	opts.WhoIs = func(context.Context, string) (*tailnet.Identity, error) {
		t.Fatal("the proxy must never supply a machine identity")
		return nil, nil
	}
	h := api.ProxyHandler(api.New(opts))
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/api/me", 401},
		{"GET", "/api/agent/install/code", 404},
		{"POST", "/api/%61gent/enroll", 404},
		{"POST", "/api/agent/heartbeat", 404},
		{"POST", "/api/agent/codes", 401},
		{"GET", "/auth/oidc/login", 302},
	} {
		r := newRequest(t, tc.method, tc.path, laptopIP)
		r.Host = "ui.example.org"
		r.Header.Set("X-Forwarded-User", alice)
		r.Header.Set(api.CSRFHeader, "1")
		if rec := serve(h, r); rec.Code != tc.want {
			t.Errorf("%s: got %d, want %d", tc.path, rec.Code, tc.want)
		}
	}
	r := newRequest(t, "GET", "/api/me", laptopIP)
	r.Host = "ui.example.org"
	r.AddCookie(&http.Cookie{Name: oidc.SessionCookie, Value: "session", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	if me := getMe(t, h, r); me.Login != p.id.Login || me.Role != api.RoleViewer {
		t.Fatal(me)
	}
}

func TestBothListeners(t *testing.T) {
	t.Parallel()
	const host = "dashboard.example.org"
	p := &testOIDC{id: oidc.Identity{Login: "oidc:user", Role: "admin", Expires: time.Now().Add(time.Hour)}}
	opts := withTailnet(t, testTailnet(), api.Options{AuthMode: "both", OIDC: p, OIDCPublicURL: "https://" + host, AppURL: "https://" + bieldHost, HTTPListener: true})
	_, _, err := opts.Settings.Update(t.Context(), func(s *settings.Settings) error {
		s.General.PublicURL = "https://" + host
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	direct := api.New(opts)
	proxy := api.ProxyHandler(direct)
	// Same address, Host and explicit choice. Only the listener differs.
	r := newRequest(t, "GET", "/api/me", laptopIP)
	r.Host = host
	r.AddCookie(&http.Cookie{Name: "__Host-bield-auth", Value: "tailscale", Secure: true, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
	if me := getMe(t, direct, r); me.Login != alice || me.AuthMode != "both" {
		t.Fatal(me)
	}
	for _, request := range []*http.Request{r, newRequest(t, "GET", "/api/me", laptopIP)} {
		request.Host = host
		rec := serve(proxy, request)
		var body api.ErrorBody
		if rec.Code != 401 || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.AuthMode != "oidc" || body.Code != "login_required" {
			t.Fatalf("proxy: %d %s", rec.Code, rec.Body)
		}
	}
	r.AddCookie(&http.Cookie{Name: oidc.SessionCookie, Value: "session", Secure: true, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
	if me := getMe(t, proxy, r); me.Login != p.id.Login || me.AuthMode != "oidc" {
		t.Fatal(me)
	}
	choose := newRequestBody(t, "POST", "/auth/tailscale/login", laptopIP, strings.NewReader(""))
	choose.Host = host
	if rec := serve(proxy, choose); rec.Code != 404 || rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("proxy offered Tailscale: %d", rec.Code)
	}
	native := newRequest(t, "GET", "/", laptopIP)
	native.Header.Set("Accept", "text/html")
	if rec := serve(direct, native); rec.Code == 302 {
		t.Fatal("native browser redirected off the tailnet")
	}
	login := newRequest(t, "GET", "/auth/oidc/login", laptopIP)
	if rec := serve(direct, login); rec.Code != 302 || rec.Header().Get("Location") != "https://"+host+"/auth/oidc/login" {
		t.Fatalf("OIDC login: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	choose.Host = bieldHost
	if rec := serve(direct, choose); rec.Code != 204 {
		t.Fatalf("native choice: %d", rec.Code)
	}
	codes := newRequestBody(t, "POST", "/api/agent/codes", laptopIP, strings.NewReader(""))
	codes.Host = host
	codes.Header.Set("Cookie", oidc.SessionCookie+"=session")
	if rec := serve(proxy, codes); rec.Code != 201 || !strings.Contains(rec.Body.String(), bieldHost) || strings.Contains(rec.Body.String(), host) {
		t.Fatalf("agent command: %d %s", rec.Code, rec.Body)
	}
	code := newCode(t, opts.Store, time.Now())
	script := serve(direct, newRequest(t, http.MethodGet, "/api/agent/install/"+code, serverIP))
	if script.Code != 200 || !strings.Contains(script.Body.String(), "SERVER_URL='https://"+bieldHost+"'") {
		t.Fatal("agent script must use the direct tailnet address for enrollment and reports")
	}
}

func TestMixedEditorOrigins(t *testing.T) {
	t.Parallel()
	e := newEditorEnv(t)
	e.opts.AuthMode, e.opts.HTTPListener = "both", true
	e.opts.OIDCPublicURL = "https://ui.example.org"
	e.opts.OIDC = &testOIDC{id: oidc.Identity{Login: "oidc:user", Role: "admin", Expires: time.Now().Add(time.Hour)}}
	api.New(e.opts)
	if !e.install(t).OK {
		t.Fatal("install")
	}
	if rec := send(t, e.h, http.MethodPost, "/api/devices/laptop/editor/start", laptopIP, ""); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	const choice = "__Host-bield-auth=tailscale"
	for _, tc := range []struct {
		host, cookie string
		want         int
	}{
		{"ui.example.org:4710", "", 401},
		{"ui.example.org:4710", choice, 401},
		{"ui.example.org:4710", oidc.SessionCookie + "=session", 200},
		{"bield.example.ts.net:4710", choice, 200},
	} {
		r := portRequest(t, "GET", "http://bield.example.ts.net:4710/", map[string]string{"Cookie": tc.cookie})
		r.Host = tc.host
		if code, _ := e.doPort(t, laptopIP, r); code != tc.want {
			t.Errorf("editor on %s: got %d, want %d", tc.host, code, tc.want)
		}
	}
}
