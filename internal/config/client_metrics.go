package config

import (
	"errors"
	"strings"
	"time"
)

// ClientMetrics selects the Tailscale peers to poll. Empty Tags disables collection.
type ClientMetrics struct {
	Tags     []string
	Interval time.Duration
}

func parseClientMetrics(getenv func(string) string, demo bool) (ClientMetrics, error) {
	var m ClientMetrics
	const prefix = "BIELD_TAILSCALE_METRICS_"
	enabled, err := envBool(getenv, prefix+"ENABLED")
	if err != nil {
		return ClientMetrics{}, err
	}
	if enabled {
		m.Tags = splitList(getenv(prefix + "TAGS"))
		if demo || len(m.Tags) == 0 {
			return ClientMetrics{}, errors.New("client collection requires a live tailnet and BIELD_TAILSCALE_METRICS_TAGS")
		}
		for _, tag := range m.Tags {
			if !strings.HasPrefix(tag, "tag:") || tag == "tag:" {
				return ClientMetrics{}, errors.New("BIELD_TAILSCALE_METRICS_TAGS entries must start with 'tag:'")
			}
		}
		m.Interval, err = time.ParseDuration(envOr(getenv, prefix+"INTERVAL", "30s"))
		if err != nil || m.Interval < 5*time.Second || m.Interval > 24*time.Hour {
			return ClientMetrics{}, errors.New("BIELD_TAILSCALE_METRICS_INTERVAL must be between 5s and 24h")
		}
	}
	return m, nil
}
