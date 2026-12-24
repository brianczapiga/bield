package config_test

import (
	"encoding/base64"
	"io"
	"testing"
	"time"

	"github.com/manasseh-fikadu/bield/internal/config"
)

func TestOIDCConfig(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		"BIELD_AUTH_MODE":                 "oidc",
		"BIELD_CONTROL_URL":               "https://headscale.example.org",
		"BIELD_OIDC_ISSUER":               "https://login.example.net/realms/dashboard",
		"BIELD_OIDC_CLIENT_ID":            "bield",
		"BIELD_OIDC_CLIENT_SECRET":        "test",
		"BIELD_OIDC_PUBLIC_URL":           "https://dashboard.example.org",
		"BIELD_OIDC_TOKEN_ENCRYPTION_KEY": base64.StdEncoding.EncodeToString(make([]byte, 32)),
	}
	parse := func() (config.Config, error) {
		return config.Parse(nil, func(k string) string { return env[k] }, io.Discard)
	}
	cfg, err := parse()
	if err != nil || cfg.OIDC.Issuer != env["BIELD_OIDC_ISSUER"] || cfg.ControlURL != env["BIELD_CONTROL_URL"] || cfg.OIDC.SessionTTL != 24*time.Hour {
		t.Fatalf("independent issuer and defaults: %v", err)
	}
	if cfg.OIDC.DefaultRole != "deny" || cfg.OIDC.Role("abc", nil) != "" {
		t.Fatal("an unconfigured OIDC user should be denied")
	}
	if cfg.MCPEnabled || cfg.MCPAllowChanges {
		t.Fatal("MCP must default off")
	}
	env["BIELD_MCP_ALLOW_CHANGES"] = "true"
	if _, err := parse(); err == nil {
		t.Fatal("changes require MCP")
	}
	env["BIELD_MCP_ENABLED"] = "true"
	env["BIELD_AUTH_MODE"] = "tailscale"
	if _, err := parse(); err == nil {
		t.Fatal("MCP requires OIDC")
	}
	env["BIELD_AUTH_MODE"] = "both"
	if mixed, err := parse(); err != nil || !mixed.MCPEnabled || mixed.OIDC.Mode != "both" {
		t.Fatalf("MCP with both sign-in methods: %v", err)
	}
	env["BIELD_DEV_UI"] = "http://localhost:5173"
	if _, err := parse(); err == nil {
		t.Fatal("MCP must reject the development UI")
	}
	delete(env, "BIELD_DEV_UI")
	env["BIELD_AUTH_MODE"] = "oidc"
	if enabled, err := parse(); err != nil || !enabled.MCPAllowChanges {
		t.Fatalf("MCP admin config: %v", err)
	}
	delete(env, "BIELD_MCP_ALLOW_CHANGES")
	if viewer, err := parse(); err != nil || viewer.MCPAllowChanges || !viewer.MCPEnabled {
		t.Fatalf("MCP viewer config: %v", err)
	}
	delete(env, "BIELD_MCP_ENABLED")

	env["BIELD_OIDC_ADMIN_GROUPS"] = `["/operators"]`
	for _, tc := range []struct{ role, want string }{
		{"", ""}, {"deny", ""}, {"viewer", "viewer"}, {"admin", "admin"},
	} {
		env["BIELD_OIDC_DEFAULT_ROLE"] = tc.role
		cfg, err := parse()
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.OIDC.Role("abc", nil); got != tc.want {
			t.Errorf("default %q: unmatched role = %q, want %q", tc.role, got, tc.want)
		}
		if got := cfg.OIDC.Role("abc", map[string]any{"group": "/operators"}); got != "admin" {
			t.Errorf("default %q: operator role = %q, want admin", tc.role, got)
		}
	}
	delete(env, "BIELD_OIDC_DEFAULT_ROLE")
	delete(env, "BIELD_OIDC_ADMIN_GROUPS")
	for k, v := range map[string]string{
		"AUTH_MODE":                 "automatic",
		"OIDC_TRUSTED_PROXIES":      `["bad"]`,
		"OIDC_ISSUER":               "",
		"OIDC_SESSION_TTL":          "0",
		"OIDC_DEFAULT_ROLE":         "owner",
		"OIDC_VIEWER_GROUPS":        "null",
		"OIDC_PUBLIC_URL":           "http://dashboard.example.org",
		"OIDC_TOKEN_ENCRYPTION_KEY": "invalid",
		"OIDC_ADMIN_SUBJECTS":       "[\"\"]",
	} {
		key := "BIELD_" + k
		old := env[key]
		env[key] = v
		if _, err := parse(); err == nil {
			t.Errorf("accepted invalid %s", key)
		}
		env[key] = old
	}
}

func TestOIDCRoles(t *testing.T) {
	t.Parallel()
	cfg := config.OIDC{AdminGroups: []string{"/ops"}, AdminSubjects: []string{"owner"}, ViewerGroups: []string{"staff"}, ViewerSubjects: []string{"auditor"}, DefaultRole: "admin"}
	for _, tc := range []struct {
		name, sub string
		claims    map[string]any
		want      string
	}{
		{"explicit", "owner", nil, "admin"},
		{"one", "user", map[string]any{"group": "/ops"}, "admin"},
		{"both", "user", map[string]any{"groups": []any{"staff", "/ops"}}, "admin"},
		{"viewer", "auditor", nil, "viewer"},
		{"member", "user", map[string]any{"groups": "staff"}, "viewer"},
		{"malformed", "user", map[string]any{"groups": []any{"/ops", 3}}, ""},
		{"case", "user", map[string]any{"groups": "/OPS"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cfg.Role(tc.sub, tc.claims); got != tc.want {
				t.Errorf("role = %q, want %q", got, tc.want)
			}
		})
	}
	cfg.ViewerGroups = nil
	cfg.ViewerSubjects = nil
	if cfg.Role("user", nil) != "admin" {
		t.Error("default admin lost")
	}
}

func TestHTTPListen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		addr, mode, dev string
		valid           bool
	}{
		{"", "", "", true},
		{"127.0.0.1:8080", "oidc", "", true},
		{"[::1]:8080", "oidc", "", true},
		{"0.0.0.0:8080", "oidc", "", true},
		{"127.0.0.1:8080", "", "", false},
		{"127.0.0.1:8080", "both", "", true},
		{"127.0.0.1:8080", "oidc", "http://localhost:5173", false},
		{":8080", "oidc", "", false},
		{"localhost:8080", "oidc", "", false},
		{"127.0.0.1:0", "oidc", "", false},
	} {
		env := map[string]string{
			"BIELD_HTTP_LISTEN":               tc.addr,
			"BIELD_AUTH_MODE":                 tc.mode,
			"BIELD_DEV_UI":                    tc.dev,
			"BIELD_OIDC_ISSUER":               "https://login.example.org",
			"BIELD_OIDC_PUBLIC_URL":           "https://dashboard.example.org",
			"BIELD_OIDC_CLIENT_ID":            "bield",
			"BIELD_OIDC_CLIENT_SECRET":        "test",
			"BIELD_OIDC_TOKEN_ENCRYPTION_KEY": base64.StdEncoding.EncodeToString(make([]byte, 32)),
		}
		cfg, err := config.Parse(nil, func(k string) string { return env[k] }, io.Discard)
		if (err == nil) != tc.valid || tc.valid && cfg.HTTPListen != tc.addr {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}
