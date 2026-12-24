package oidc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"

	"github.com/manasseh-fikadu/bield/internal/origin"
)

const (
	MCPPath       = "/mcp"
	MCPMetadata   = "/.well-known/oauth-protected-resource/mcp"
	mcpScope      = "bield:read"
	mcpWriteScope = "bield:write"
)

type mcpIdentityKey struct{}

// IsMCPRequest reports whether ProtectMCP verified an access token for this request.
func IsMCPRequest(ctx context.Context) bool {
	_, ok := ctx.Value(mcpIdentityKey{}).(Identity)
	return ok
}

// ProtectMCP authenticates each HTTP request independently. Only in-process
// API calls receive an identity. No bearer token becomes a browser session.
func (s *Service) ProtectMCP(viewer, admin http.Handler) http.Handler {
	base := s.cfg.PublicURL
	public, _ := url.Parse(base) // Config checked it. Nil matches no origin.
	scopes := []string{mcpScope}
	if admin != nil {
		scopes = append(scopes, mcpWriteScope)
	}
	challenge := `Bearer resource_metadata="` + base + MCPMetadata + `", scope="` + mcpScope + `"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !origin.SameHost(public, r.Host) || r.URL.RawPath != "" {
			http.NotFound(w, r)
			return
		}
		if origins := r.Header.Values("Origin"); len(origins) > 1 || len(origins) == 1 && !origin.Same(public, origins[0]) {
			http.Error(w, "Invalid origin", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case MCPMetadata, "/.well-known/oauth-protected-resource":
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":                 base + MCPPath,
				"authorization_servers":    []string{s.cfg.Issuer},
				"scopes_supported":         scopes,
				"bearer_methods_supported": []string{"header"},
			})
			return
		case MCPPath:
		default:
			http.NotFound(w, r)
			return
		}
		scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || len(token) > 16384 || len(r.Header.Values("Authorization")) != 1 {
			w.Header().Set("WWW-Authenticate", challenge)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if !s.available() {
			failure(w, ErrTemporary)
			return
		}
		access, err := s.verifyMCP(r.Context(), token)
		if keysUnavailable(err) {
			// A 401 would make clients drop a good token and sign in again.
			failure(w, ErrTemporary)
			return
		}
		var claims map[string]any
		if err != nil || access.Subject == "" || access.Claims(&claims) != nil || !mcpAccessTokenType(token, claims) {
			w.Header().Set("WWW-Authenticate", challenge+`, error="invalid_token"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		scope, _ := claims["scope"].(string)
		if !slices.Contains(strings.Fields(scope), mcpScope) {
			w.Header().Set("WWW-Authenticate", challenge+`, error="insufficient_scope"`)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		role := s.cfg.Role(access.Subject, claims)
		if role == "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		next := viewer
		if admin != nil && role == "admin" && slices.Contains(strings.Fields(scope), mcpWriteScope) {
			next = admin
		} else {
			role = "viewer"
		}
		name, _ := claims["name"].(string)
		id := Identity{Login: "oidc:" + digest(s.cfg.Issuer+"\x00"+access.Subject), Name: name, Role: role, Expires: access.Expiry}
		// A tool can run for minutes, but never longer than its token.
		ctx, stop := context.WithDeadline(r.Context(), access.Expiry)
		defer stop()
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, mcpIdentityKey{}, id)))
	})
}

// mcpAccessTokenType runs only after verification. The OIDC verifier
// returns the claims but doesn't expose the protected JOSE header.
// Reject conflicting types even when one would pass on its own.
func mcpAccessTokenType(token string, claims map[string]any) bool {
	signed, err := jose.ParseSignedCompact(token, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil || len(signed.Signatures) != 1 {
		return false
	}
	header, present := signed.Signatures[0].Protected.ExtraHeaders[jose.HeaderType]
	typ, ok := header.(string)
	if present && !ok {
		return false
	}
	claim, hasClaim := claims["typ"]
	if hasClaim && claim != "Bearer" {
		return false
	}
	// RFC 9068 sections 2.1 and 4 allow the full and abbreviated media type.
	if strings.EqualFold(typ, "at+jwt") || strings.EqualFold(typ, "application/at+jwt") {
		return true
	}
	// Keycloak uses a Bearer payload claim with a generic JWT header.
	return hasClaim && (!present || strings.EqualFold(typ, "JWT") || strings.EqualFold(typ, "application/jwt"))
}

// verifyMCP checks an access token. Only this, which can wait for the
// provider's keys, has the short limit, not the tool call after it.
func (s *Service) verifyMCP(ctx context.Context, token string) (*oidc.IDToken, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return s.mcpVerifier.Verify(ctx, token)
}
