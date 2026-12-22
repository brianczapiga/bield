package config

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
)

// OIDC configures dashboard identity independently of tailnet enrollment.
// The zero value leaves the dashboard on Tailscale sign-in.
type OIDC struct {
	Mode                         string
	Issuer                       string
	ClientID                     string
	ClientSecret                 string
	PublicURL                    string
	GroupsClaim                  string
	TrustedProxies               []netip.Addr
	DefaultRole                  string
	SessionTTL                   time.Duration
	OfflineAccessEnabled         bool
	TokenEncryptionKey           []byte
	AdminGroups, AdminSubjects   []string
	ViewerGroups, ViewerSubjects []string
}

func parseOIDC(getenv func(string) string) (OIDC, error) {
	mode := getenv("BIELD_AUTH_MODE")
	switch mode {
	case "", "tailscale":
		return OIDC{}, nil
	case "oidc", "both":
	default:
		return OIDC{}, errors.New("BIELD_AUTH_MODE must be tailscale, oidc or both")
	}
	get := func(key string) string { return getenv("BIELD_OIDC_" + key) }
	c := OIDC{
		Mode:         mode,
		Issuer:       get("ISSUER"),
		ClientID:     get("CLIENT_ID"),
		ClientSecret: get("CLIENT_SECRET"),
		PublicURL:    strings.TrimSuffix(get("PUBLIC_URL"), "/"),
		GroupsClaim:  get("GROUPS_CLAIM"),
		DefaultRole:  envOr(getenv, "BIELD_OIDC_DEFAULT_ROLE", "deny"),
	}
	for name, raw := range map[string]string{"ISSUER": c.Issuer, "PUBLIC_URL": c.PublicURL} {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#") || (name == "PUBLIC_URL" && u.Path != "") {
			return OIDC{}, fmt.Errorf("BIELD_OIDC_%s needs an HTTPS URL without credentials, query or fragment (no path for PUBLIC_URL)", name)
		}
	}
	if strings.TrimSpace(c.ClientID) == "" || strings.TrimSpace(c.ClientSecret) == "" {
		return OIDC{}, errors.New("set BIELD_OIDC_CLIENT_ID and BIELD_OIDC_CLIENT_SECRET")
	}
	if raw := get("TRUSTED_PROXIES"); raw != "" {
		if json.Unmarshal([]byte(raw), &c.TrustedProxies) != nil || c.TrustedProxies == nil || slices.ContainsFunc(c.TrustedProxies, func(ip netip.Addr) bool { return !ip.IsValid() || ip.Zone() != "" || ip.Is4In6() }) {
			return OIDC{}, errors.New("BIELD_OIDC_TRUSTED_PROXIES must be a JSON array of IP addresses")
		}
	}
	var err error
	c.TokenEncryptionKey, err = base64.StdEncoding.DecodeString(get("TOKEN_ENCRYPTION_KEY"))
	if err != nil || len(c.TokenEncryptionKey) != 32 {
		return OIDC{}, errors.New("BIELD_OIDC_TOKEN_ENCRYPTION_KEY must encode 32 bytes in base64")
	}
	c.SessionTTL, err = time.ParseDuration(envOr(getenv, "BIELD_OIDC_SESSION_TTL", "24h"))
	if err != nil || c.SessionTTL <= 0 {
		return OIDC{}, errors.New("BIELD_OIDC_SESSION_TTL must be a positive duration, such as 24h")
	}
	c.OfflineAccessEnabled, err = envBool(getenv, "BIELD_OIDC_OFFLINE_ACCESS_ENABLED")
	if err != nil {
		return OIDC{}, err
	}
	if c.DefaultRole != "deny" && c.DefaultRole != "viewer" && c.DefaultRole != "admin" {
		return OIDC{}, errors.New("BIELD_OIDC_DEFAULT_ROLE must be deny, viewer or admin")
	}
	for name, list := range map[string]*[]string{"ADMIN_GROUPS": &c.AdminGroups, "ADMIN_SUBJECTS": &c.AdminSubjects, "VIEWER_GROUPS": &c.ViewerGroups, "VIEWER_SUBJECTS": &c.ViewerSubjects} {
		raw := get(name)
		if raw == "" {
			continue
		}
		if json.Unmarshal([]byte(raw), list) != nil || *list == nil || slices.ContainsFunc(*list, func(v string) bool { return strings.TrimSpace(v) == "" }) {
			return OIDC{}, fmt.Errorf("BIELD_OIDC_%s must be a JSON array of nonempty strings", name)
		}
	}
	return c, nil
}

// NeedsGroups reports whether renewal requires current group claims.
func (c OIDC) NeedsGroups() bool { return len(c.AdminGroups)+len(c.ViewerGroups) > 0 }

// Role maps verified claims to a dashboard role. An empty role denies access.
func (c OIDC) Role(subject string, claims map[string]any) string {
	if subject == "" {
		return ""
	}
	groups := c.groups(claims)
	matches := func(allowed []string) bool {
		return slices.ContainsFunc(allowed, func(g string) bool { return slices.Contains(groups, g) })
	}
	switch {
	case slices.Contains(c.AdminSubjects, subject) || matches(c.AdminGroups):
		return "admin"
	case slices.Contains(c.ViewerSubjects, subject) || matches(c.ViewerGroups):
		return "viewer"
	case len(c.ViewerSubjects)+len(c.ViewerGroups) > 0:
		return ""
	case c.DefaultRole == "viewer" || c.DefaultRole == "admin":
		return c.DefaultRole
	default:
		return ""
	}
}

func (c OIDC) groups(claims map[string]any) []string {
	key := c.GroupsClaim
	if key == "" {
		key = "groups"
		if _, ok := claims[key]; !ok {
			key = "group"
		}
	}
	switch v := claims[key].(type) {
	case string:
		return []string{v}
	case []string:
		return v
	case []any:
		groups := make([]string, 0, len(v))
		for _, item := range v {
			g, ok := item.(string)
			if !ok {
				return nil
			}
			groups = append(groups, g)
		}
		return groups
	default:
		return nil
	}
}
