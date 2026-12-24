package api

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/manasseh-fikadu/bield/internal/oidc"
)

type proxyKey struct{}

// ProxyHandler marks requests accepted on the separate HTTP listener. A
// request header cannot opt into or out of this restriction.
func ProxyHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), proxyKey{}, true)))
	})
}

// OIDCProvider owns the browser session and all interactions with the issuer.
type OIDCProvider interface {
	Login(http.ResponseWriter, *http.Request)
	Callback(http.ResponseWriter, *http.Request)
	Logout(http.ResponseWriter, *http.Request)
	Authenticate(*http.Request) (oidc.Identity, error)
	Session(context.Context, string) (oidc.Identity, error)
}

type oidcSession struct {
	id oidc.Identity
	// Retain only the cookie needed to check this session on a live connection.
	request *http.Request
}

// Neither a proxy connection nor a tool call with a verified MCP identity
// should inherit a Tailscale identity from the request address.
func (h *handler) authMode(r *http.Request) string {
	if r.Context().Value(proxyKey{}) != nil || oidc.IsMCPRequest(r.Context()) {
		return "oidc"
	}
	return h.opts.AuthMode
}

func (h *handler) oidcEnabled() bool {
	return h.opts.AuthMode == "oidc" || h.opts.AuthMode == "both"
}

// Redirect only browser navigation and login initiation. In particular,
// never forward authorization codes, API requests or WebSocket upgrades.
func dashboardNavigation(r *http.Request) bool {
	if r.Method != http.MethodGet || isWebSocket(r) || r.Header.Get("Authorization") != "" {
		return false
	}
	if r.URL.Path == "/auth/oidc/login" {
		return true
	}
	for _, prefix := range []string{"/auth/", "/api/", "/v1/"} {
		if strings.HasPrefix(r.URL.Path, prefix) {
			return false
		}
	}
	return r.Header.Get("Sec-Fetch-Mode") == "navigate" || strings.Contains(r.Header.Get("Accept"), "text/html")
}

const choiceCookie = "__Host-bield-auth"

func (h *handler) authRoutes(mux *http.ServeMux) {
	route := func(pattern, choice string, serve http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if choice == "tailscale" && h.authMode(r) != "both" {
				http.NotFound(w, r)
				return
			}
			// On the native host, a mixed-mode browser can choose Tailscale
			// and sign out. The OIDC flow always uses its configured origin.
			localChoice := h.opts.HTTPListener && h.authMode(r) == "both" && (choice == "tailscale" || choice == "signed_out")
			if !localChoice && !publicHost(h.publicURL(r.Context()), r.Host) {
				h.deny(w, r, http.StatusMisdirectedRequest, "Open Bield at its configured public URL to sign in")
				return
			}
			if choice == "oidc" && h.loginLimited(w, r) {
				return
			}
			if choice != "" {
				http.SetCookie(w, &http.Cookie{Name: choiceCookie, Value: choice, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, Path: "/", MaxAge: 365 * 86400})
			}
			serve(w, r)
		})
	}
	route("GET /auth/oidc/login", "oidc", h.opts.OIDC.Login)
	route("GET /auth/oidc/callback", "", h.opts.OIDC.Callback)
	route("POST /auth/oidc/logout", "signed_out", h.opts.OIDC.Logout)
	if h.opts.AuthMode == "both" {
		route("POST /auth/tailscale/login", "tailscale", h.opts.OIDC.Logout)
	}
}

func (h *handler) loginLimited(w http.ResponseWriter, r *http.Request) bool {
	return h.tooMany(w, oidcClientRequest(r, h.opts.OIDCTrustedProxies), h.limits.login)
}

// Only a configured direct peer may supply one client IP. Require the
// proxy to overwrite incoming X-Forwarded-For rather than trusting a chain.
func oidcClientRequest(r *http.Request, trusted []netip.Addr) *http.Request {
	if peer, err := netip.ParseAddrPort(r.RemoteAddr); err == nil && slices.Contains(trusted, peer.Addr().Unmap()) {
		if values := r.Header.Values("X-Forwarded-For"); len(values) == 1 {
			if ip, err := netip.ParseAddr(strings.TrimSpace(values[0])); err == nil && ip.Zone() == "" {
				r = r.Clone(r.Context())
				r.RemoteAddr = netip.AddrPortFrom(ip.Unmap(), 0).String()
			}
		}
	}
	return r
}

func oidcLevel(id oidc.Identity) level {
	if id.Login != "" && time.Now().Before(id.Expires) {
		switch id.Role {
		case "admin":
			return admins
		case "viewer":
			return viewers
		}
	}
	return anyone
}

// Browser hints only govern whether to prompt for a method. Tailscale
// authorization still requires a verified peer on the actual connection.
func browserRequest(r *http.Request) bool {
	return r.Header.Get("Sec-Fetch-Mode") != "" || r.Header.Get("Origin") != "" ||
		strings.HasPrefix(r.UserAgent(), "Mozilla/") || strings.Contains(r.Header.Get("Accept"), "text/html") ||
		r.Header.Get(CSRFHeader) == "browser" || isWebSocket(r)
}

func (h *handler) dashboardCaller(w http.ResponseWriter, r *http.Request, selfID string) (caller, bool) {
	if !h.oidcEnabled() {
		return h.identify(r.Context(), r.RemoteAddr, selfID), true
	}
	fail := func(status int, code, msg string) (caller, bool) {
		if isOpenAIPath(r) {
			openAIError(w, status, code, msg)
		} else {
			h.writeJSON(w, r, status, ErrorBody{Error: msg, Code: code, AuthMode: h.authMode(r)})
		}
		return caller{}, false
	}
	if r.Header.Get("Authorization") != "" {
		return fail(http.StatusUnauthorized, "invalid_token", "Invalid API token")
	}
	choice := ""
	if cookie, err := r.Cookie(choiceCookie); err == nil {
		choice = cookie.Value
	}
	if choice == "signed_out" {
		return fail(http.StatusUnauthorized, "signed_out", "Signed out")
	}
	cookie, _ := r.Cookie(oidc.SessionCookie)
	if h.authMode(r) == "both" && cookie == nil {
		if choice == "tailscale" || (choice == "" && !browserRequest(r)) {
			return h.identify(r.Context(), r.RemoteAddr, selfID), true
		}
		if choice == "" {
			return fail(http.StatusUnauthorized, "choose_login", "Choose a sign-in method")
		}
	}
	id, err := h.opts.OIDC.Authenticate(r)
	switch {
	case errors.Is(err, oidc.ErrLoginRequired):
		return fail(http.StatusUnauthorized, "login_required", "Sign in to Bield")
	case errors.Is(err, oidc.ErrConfiguration):
		return fail(http.StatusInternalServerError, "configuration_error", "OIDC configuration error")
	case errors.Is(err, oidc.ErrDenied):
		return fail(http.StatusForbidden, "access_denied", "Access denied")
	case err != nil:
		w.Header().Set("Retry-After", "5")
		return fail(http.StatusServiceUnavailable, "temporary", "Sign-in is temporarily unavailable")
	}
	l := oidcLevel(id)
	if l == anyone {
		return fail(http.StatusUnauthorized, "login_required", "Sign in to Bield")
	}
	check := &http.Request{Header: make(http.Header)}
	if cookie != nil {
		check.AddCookie(cookie)
	}
	return caller{session: &oidcSession{id: id, request: check}, level: l}, true
}

// Agent credentials are bound to a Tailscale machine in every dashboard
// mode. Only the node identity matters here, never its owner's privileges.
func (h *handler) machineCaller(r *http.Request) *http.Request {
	c := callerOf(r)
	who, err := h.opts.WhoIs(r.Context(), r.RemoteAddr)
	if err != nil {
		c.reason = ReasonWhoIsFailed
	} else {
		c.node, c.device = who.NodeID, who.NodeName
	}
	return r.WithContext(context.WithValue(r.Context(), callerKey{}, c))
}
