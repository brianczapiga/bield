package config_test

import (
	"io"
	"testing"

	"github.com/manasseh-fikadu/bield/internal/config"
)

func TestTLSFiles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		args      []string
		cert, key string
		valid     bool
	}{
		{"neither", nil, "", "", true},
		{"certificate alone", nil, "cert", "", false},
		{"key alone", nil, "", "key", false},
		{"demo", []string{"--demo"}, "cert", "key", false},
		{"embedded", nil, "cert", "key", true},
		{"host", []string{"--tailscale=host"}, "cert", "key", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"BIELD_TLS_CERT_FILE": tc.cert, "BIELD_TLS_KEY_FILE": tc.key}
			cfg, err := config.Parse(tc.args, func(k string) string { return env[k] }, io.Discard)
			if (err == nil) != tc.valid {
				t.Fatalf("valid = %v, error = %v", tc.valid, err)
			}
			if tc.valid && (cfg.TLSCertFile != tc.cert || cfg.TLSKeyFile != tc.key) {
				t.Fatal("wrong TLS file paths")
			}
		})
	}
}
