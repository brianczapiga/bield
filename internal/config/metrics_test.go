package config_test

import (
	"encoding/base64"
	"io"
	"testing"

	"github.com/manasseh-fikadu/bield/internal/config"
)

func TestMetricsConfig(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		env   map[string]string
		valid bool
	}{
		{"disabled", nil, true},
		{"explicit public", map[string]string{"AUTH": "none", "LISTEN": "0.0.0.0:9090"}, true},
		{"CIDRs alone do not enable export", map[string]string{"ALLOW_CIDRS": "192.0.2.1"}, false},
		{"CIDRs without credentials", map[string]string{"AUTH": "none", "ALLOW_CIDRS": "192.0.2.1, 2001:db8::/64"}, true},
		{"empty entry", map[string]string{"AUTH": "none", "ALLOW_CIDRS": "192.0.2.1,"}, false},
		{"blank list", map[string]string{"AUTH": "none", "ALLOW_CIDRS": " "}, false},
		{"bad prefix", map[string]string{"AUTH": "none", "ALLOW_CIDRS": "192.0.2.1,10.0.0.0/33"}, false},
		{"non-network prefix", map[string]string{"AUTH": "none", "ALLOW_CIDRS": "192.0.2.1/24"}, false},
		{"zone", map[string]string{"AUTH": "none", "ALLOW_CIDRS": "fe80::1%en0"}, false},
		{"mapped prefix", map[string]string{"AUTH": "none", "ALLOW_CIDRS": "::ffff:192.0.2.0/120"}, false},
		{"CIDR cannot replace identity", map[string]string{"AUTH": "tailscale", "ALLOW_CIDRS": "100.64.0.1"}, false},
		{"login with CIDR", map[string]string{"AUTH": "tailscale", "ALLOW_CIDRS": "100.64.0.1", "AUTH_LOGINS": "alice@example.com"}, true},
		{"unused key", map[string]string{"AUTH": "none", "KEY": "secret"}, false},
		{"unused issuer", map[string]string{"AUTH": "none", "OIDC_ISSUER": "https://example.org"}, false},
		{"unused login", map[string]string{"AUTH": "none", "AUTH_LOGINS": "alice@example.com"}, false},
		{"missing auth", map[string]string{"LISTEN": "0.0.0.0:9090"}, false},
		{"missing key", map[string]string{"AUTH": "static"}, false},
		{"key", map[string]string{"AUTH": "static", "KEY": "example"}, true},
		{"typo", map[string]string{"AUTH": "stati"}, false},
		{"no peers", map[string]string{"AUTH": "tailscale"}, false},
		{"tag", map[string]string{"AUTH": "tailscale", "AUTH_TAGS": "tag:monitor", "PORT": "9012"}, true},
		{"local peer", map[string]string{"AUTH": "tailscale", "AUTH_LOGINS": "test", "LISTEN": "127.0.0.1:9020"}, false},
		{"editor port", map[string]string{"AUTH": "none", "PORT": "4710"}, false},
		{"dashboard port", map[string]string{"AUTH": "none", "PORT": "443"}, false},
		{"two listeners", map[string]string{"AUTH": "none", "PORT": "9080", "LISTEN": "127.0.0.1:9020"}, false},
		{"no subjects", map[string]string{"AUTH": "oidc", "OIDC_ISSUER": "https://login.example.org", "OIDC_AUDIENCE": "metrics"}, false},
		{"oidc", map[string]string{"AUTH": "oidc", "OIDC_ISSUER": "https://login.example.org", "OIDC_AUDIENCE": "metrics", "OIDC_SUBJECTS": "a,b"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{}
			for k, v := range tc.env {
				env["BIELD_METRICS_"+k] = v
			}
			cfg, err := config.Parse(nil, func(k string) string { return env[k] }, io.Discard)
			if (err == nil) != tc.valid || tc.valid && cfg.Metrics.Auth != tc.env["AUTH"] {
				t.Fatalf("auth=%q err=%v", cfg.Metrics.Auth, err)
			}
		})
	}
}

func TestMetricsPassthrough(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		enabled, tags, interval, pass, auth string
		valid                               bool
	}{
		{"true", "tag:monitor", "", "", "", true},
		{"true", "tag:monitor", "30s", "true", "none", true},
		{"true", "", "", "", "", false},
		{"true", "tag:monitor", "-1s", "", "", false},
		{"true", "wrong", "", "", "", false},
		{"true", "tag:monitor", "", "true", "", false},
		{"false", "", "", "true", "none", false},
	} {
		env := map[string]string{"BIELD_TAILSCALE_METRICS_ENABLED": tc.enabled, "BIELD_TAILSCALE_METRICS_TAGS": tc.tags, "BIELD_TAILSCALE_METRICS_INTERVAL": tc.interval, "BIELD_TAILSCALE_METRICS_PASSTHROUGH": tc.pass, "BIELD_METRICS_AUTH": tc.auth}
		_, err := config.Parse(nil, func(k string) string { return env[k] }, io.Discard)
		if (err == nil) != tc.valid {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestExternalMetrics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		auth, listen, port string
		valid              bool
	}{
		{"static", "127.0.0.1:8080", "", true},
		{"tailscale", "127.0.0.1:8080", "", false},
		{"none", "", "", false},
		{"none", "127.0.0.1:8080", "9090", false},
		{"", "127.0.0.1:8080", "", false},
	} {
		env := map[string]string{
			"BIELD_METRICS_AUTH":              tc.auth,
			"BIELD_HTTP_LISTEN":               tc.listen,
			"BIELD_METRICS_PORT":              tc.port,
			"BIELD_METRICS_EXTERNAL_ENABLED":  "true",
			"BIELD_AUTH_MODE":                 "both",
			"BIELD_OIDC_ISSUER":               "https://issuer.test",
			"BIELD_OIDC_PUBLIC_URL":           "https://dashboard.test",
			"BIELD_OIDC_CLIENT_ID":            "test",
			"BIELD_OIDC_CLIENT_SECRET":        "test",
			"BIELD_OIDC_TOKEN_ENCRYPTION_KEY": base64.StdEncoding.EncodeToString(make([]byte, 32)),
		}
		if tc.auth == "static" {
			env["BIELD_METRICS_KEY"] = "secret"
		}
		if tc.auth == "tailscale" {
			env["BIELD_METRICS_AUTH_TAGS"] = "tag:monitor"
		}
		cfg, err := config.Parse(nil, func(k string) string { return env[k] }, io.Discard)
		if (err == nil) != tc.valid || tc.valid && !cfg.Metrics.External {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}
