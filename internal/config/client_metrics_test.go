package config_test

import (
	"io"
	"testing"

	"github.com/manasseh-fikadu/bield/internal/config"
)

func TestClientMetrics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		enabled, tags, interval string
		valid                   bool
	}{
		{"", "", "", true},
		{"true", "tag:monitor", "", true},
		{"true", "tag:monitor,tag:server", "5s", true},
		{"true", "", "", false},
		{"true", "tag:monitor", "4s", false},
		{"true", "tag:monitor", "25h", false},
		{"true", "wrong", "", false},
		{"bad", "", "", false},
	} {
		env := map[string]string{"BIELD_TAILSCALE_METRICS_ENABLED": tc.enabled, "BIELD_TAILSCALE_METRICS_TAGS": tc.tags, "BIELD_TAILSCALE_METRICS_INTERVAL": tc.interval}
		cfg, err := config.Parse(nil, func(k string) string { return env[k] }, io.Discard)
		if (err == nil) != tc.valid || tc.valid && (len(cfg.ClientMetrics.Tags) > 0) != (tc.enabled == "true") {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}
