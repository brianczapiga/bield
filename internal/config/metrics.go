package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
)

// Metrics is independent of dashboard authentication. Empty Auth disables scraping.
type Metrics struct {
	AllowCIDRs            []netip.Prefix
	Passthrough, External bool
	Port                  int
	Auth, Listen, Key     string
	Tags, Logins          []string
	Issuer, Audience      string
	Subjects              []string
}

func parseMetrics(getenv func(string) string, demo, clients bool) (Metrics, error) {
	m := Metrics{
		Auth: getenv("BIELD_METRICS_AUTH"), Listen: getenv("BIELD_METRICS_LISTEN"),
		Key:  getenv("BIELD_METRICS_KEY"),
		Tags: splitList(getenv("BIELD_METRICS_AUTH_TAGS")), Logins: splitList(getenv("BIELD_METRICS_AUTH_LOGINS")),
		Issuer: getenv("BIELD_METRICS_OIDC_ISSUER"), Audience: getenv("BIELD_METRICS_OIDC_AUDIENCE"),
		Subjects: splitList(getenv("BIELD_METRICS_OIDC_SUBJECTS")),
	}
	port, err := envInt(getenv, "BIELD_METRICS_PORT", 0)
	if err != nil || port < 0 || port > 65535 || port != 0 && (demo || m.Listen != "") {
		return Metrics{}, errors.New("BIELD_METRICS_PORT requires a separate tailnet port and no BIELD_METRICS_LISTEN")
	}
	m.Port = port
	m.External, err = envBool(getenv, "BIELD_METRICS_EXTERNAL_ENABLED")
	if err != nil {
		return Metrics{}, err
	}
	if m.Listen != "" {
		addr, err := netip.ParseAddrPort(m.Listen)
		if err != nil || addr.Port() == 0 {
			return Metrics{}, errors.New("BIELD_METRICS_LISTEN requires an IP and nonzero port")
		}
	}
	if raw := getenv("BIELD_METRICS_ALLOW_CIDRS"); raw != "" {
		for entry := range strings.SplitSeq(raw, ",") {
			prefix, err := metricsPrefix(strings.TrimSpace(entry))
			if err != nil {
				return Metrics{}, err
			}
			m.AllowCIDRs = append(m.AllowCIDRs, prefix)
		}
	}
	if m.Auth != "tailscale" && len(m.Tags)+len(m.Logins) > 0 {
		return Metrics{}, errors.New("BIELD_METRICS_AUTH_TAGS and BIELD_METRICS_AUTH_LOGINS require BIELD_METRICS_AUTH=tailscale")
	}
	if m.Auth != "static" && m.Key != "" {
		return Metrics{}, errors.New("BIELD_METRICS_KEY requires BIELD_METRICS_AUTH=static")
	}
	if m.Auth != "oidc" && (m.Issuer != "" || m.Audience != "" || len(m.Subjects) > 0) {
		return Metrics{}, errors.New("metrics OIDC settings require BIELD_METRICS_AUTH=oidc")
	}
	switch m.Auth {
	case "":
		if m.Port != 0 || m.Listen != "" || len(m.AllowCIDRs) > 0 {
			return Metrics{}, errors.New("set BIELD_METRICS_AUTH to enable metrics")
		}
	case "none":
	case "static":
		if m.Key == "" || strings.ContainsAny(m.Key, " \t\r\n") {
			return Metrics{}, errors.New("static metrics need a nonempty BIELD_METRICS_KEY without whitespace")
		}
	case "tailscale":
		if demo || m.Listen != "" || len(m.Tags)+len(m.Logins) == 0 {
			return Metrics{}, errors.New("tailscale metrics need the tailnet listener and allowed tags or logins")
		}
		for _, tag := range m.Tags {
			if !strings.HasPrefix(tag, "tag:") || tag == "tag:" {
				return Metrics{}, errors.New("BIELD_METRICS_AUTH_TAGS entries must start with 'tag:'")
			}
		}
	case "oidc":
		u, err := url.Parse(m.Issuer)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.TrimSpace(m.Audience) == "" || len(m.Subjects) == 0 {
			return Metrics{}, errors.New("oidc metrics need an HTTPS issuer, audience and allowed subjects")
		}
	default:
		return Metrics{}, errors.New("BIELD_METRICS_AUTH must be none, static, tailscale or oidc")
	}
	m.Passthrough, err = envBool(getenv, "BIELD_TAILSCALE_METRICS_PASSTHROUGH")
	if err != nil {
		return Metrics{}, err
	}
	if m.Passthrough && (!clients || m.Auth == "") {
		return Metrics{}, errors.New("metrics passthrough requires client collection and BIELD_METRICS_AUTH")
	}
	return m, nil
}

// metricsPrefix accepts a single host or a network. Reject host bits instead
// of silently granting a wider range than a caller may have intended.
func metricsPrefix(entry string) (netip.Prefix, error) {
	if ip, err := netip.ParseAddr(entry); err == nil && ip.Zone() == "" && !ip.Is4In6() {
		return netip.PrefixFrom(ip, ip.BitLen()), nil
	}
	p, err := netip.ParsePrefix(entry)
	if err != nil || p.Addr().Is4In6() || p != p.Masked() {
		return netip.Prefix{}, fmt.Errorf("BIELD_METRICS_ALLOW_CIDRS: expected an IP address or network prefix, got %q", entry)
	}
	return p, nil
}
