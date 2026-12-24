// Package config reads Bield's settings from flags and environment variables.
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/manasseh-fikadu/bield/internal/release"
)

// The ways Bield can join the tailnet, set with --tailscale.
const (
	// Embedded runs a Tailscale node inside Bield, so Bield is its own
	// machine on the tailnet.
	Embedded = "embedded"
	// Host uses the Tailscale already running on this machine.
	Host = "host"
)

// The ways Bield can be installed, set with --installed, which decide how it
// offers a newer release.
const (
	// InstalledScript means install.sh installed Bield, with the
	// bield-upgrade service that installs a newer release when Bield asks.
	InstalledScript = "script"
	// InstalledDocker means Bield runs from its Docker image.
	InstalledDocker = "docker"
)

// Defaults for the settings that have one.
const (
	DefaultTailscale   = Embedded
	DefaultHostname    = "bield"
	DefaultSetupListen = "127.0.0.1:4700"
	DefaultPort        = 4700
	DefaultHostRoot    = "/"
	DefaultDemoListen  = "127.0.0.1:4700"
	DefaultDemoDevices = 12
	DefaultDemoDays    = 7.0
	// DefaultEditorPorts are the ports devices' editors are served on: one
	// port each, for 90 devices.
	DefaultEditorPorts = "4710-4799"
)

// The most a demo can have: devices, and days of history.
const (
	MaxDemoDevices = 1000
	MaxDemoDays    = 90
)

// Config holds the hub's settings.
type Config struct {
	Metrics                     Metrics
	ClientMetrics               ClientMetrics
	OIDC                        OIDC
	MCPEnabled, MCPAllowChanges bool
	// Tailscale is how Bield joins the tailnet: Embedded or Host.
	Tailscale string
	// Hostname is the embedded node's name on the tailnet.
	Hostname string
	// ControlURL is the URL of the control server the embedded node logs in
	// to, such as a Headscale server's. It's empty for Tailscale's own. Host
	// mode uses whatever control server the machine's Tailscale is logged in
	// to, so it has none.
	ControlURL string
	// TLSCertFile and TLSKeyFile override automatic HTTPS on tailnet listeners.
	TLSCertFile, TLSKeyFile string
	// SetupListen is the local TCP address of the first-run page, which
	// embedded mode serves until Bield is logged in to the tailnet.
	SetupListen string
	// HTTPListen is an optional plain HTTP address for a TLS-terminating proxy.
	HTTPListen string
	// Port is the port the app is served on in host mode, on each of the
	// machine's tailnet IPs. Embedded mode always uses 443, or 80 without
	// HTTPS.
	Port int
	// DataDir is the directory that holds the database and the embedded
	// node's state.
	DataDir string
	// HostRoot is the directory whose proc/ and sys/ Bield measures the machine
	// from. It is "/" unless Bield runs in a container that has the host's
	// /proc and /sys mounted somewhere else, such as /host.
	HostRoot string
	// DevUI, if set, is the URL of a Vite dev server to proxy the web UI to,
	// instead of serving the embedded build.
	DevUI string
	// Admins are the Tailscale logins to make Bield's first admins, along with
	// the owner of Bield's node. They're only used while Bield has no admins.
	Admins []string
	// Demo runs Bield against a made-up tailnet, with no Tailscale and none
	// of the machine's own data, so it needs nothing to show off. It keeps
	// its data in a temporary directory, and the Tailscale flags above don't
	// apply.
	Demo bool
	// EditorPorts are the ports of Bield's node that devices' editors are
	// served on, one each (see package editor).
	EditorPorts PortRange
	// Guacd is the address of guacd, Apache Guacamole's proxy, such as
	// 127.0.0.1:4822, which Bield opens the desktops of Windows machines
	// through, or "" for none. It has to run on Bield's machine, since it
	// connects to Remote Desktop through Bield on 127.0.0.1.
	Guacd string
	// DemoListen is the local TCP address the demo is served on.
	DemoListen string
	// DemoDevices is how many devices the demo's tailnet has, Bield's own
	// node included.
	DemoDevices int
	// DemoDays is how many days of history the demo starts with. It can be a
	// fraction, such as in a test that has no time to seed a day.
	DemoDays float64
	// Installed is how Bield was installed: InstalledScript,
	// InstalledDocker, or "" for neither.
	Installed string
	// ReleasesURL is the page of Bield's releases, where it looks for a
	// newer one. install.sh downloads from the same place.
	ReleasesURL string
}

// Parse reads the serve command's flags from args. A flag that isn't given falls
// back to its BIELD_* environment variable, looked up with getenv, and then to
// its default. Usage and errors are written to output.
func Parse(args []string, getenv func(string) string, output io.Writer) (Config, error) {
	fs := flag.NewFlagSet("bield serve", flag.ContinueOnError)
	fs.SetOutput(output)

	// A bad BIELD_PORT only matters if --port doesn't replace it.
	port, portErr := envInt(getenv, "BIELD_PORT", DefaultPort)
	var cfg Config
	cfg.HTTPListen = getenv("BIELD_HTTP_LISTEN")
	cfg.TLSCertFile = getenv("BIELD_TLS_CERT_FILE")
	cfg.TLSKeyFile = getenv("BIELD_TLS_KEY_FILE")
	fs.StringVar(&cfg.Tailscale, "tailscale", envOr(getenv, "BIELD_TAILSCALE", DefaultTailscale),
		"`mode`: \"embedded\" joins the tailnet as its own machine, \"host\" uses this machine's Tailscale (env BIELD_TAILSCALE)")
	fs.StringVar(&cfg.Hostname, "hostname", envOr(getenv, "BIELD_HOSTNAME", DefaultHostname),
		"`name` of Bield's machine on the tailnet in embedded mode (env BIELD_HOSTNAME)")
	fs.StringVar(&cfg.ControlURL, "control-url", envOr(getenv, "BIELD_CONTROL_URL", ""),
		"`URL` of the control server for the embedded node to log in to, such as a Headscale server's; Tailscale's by default (env BIELD_CONTROL_URL)")
	fs.StringVar(&cfg.SetupListen, "setup-listen", envOr(getenv, "BIELD_SETUP_LISTEN", DefaultSetupListen),
		"local `address` of the page for logging in to Tailscale in embedded mode (env BIELD_SETUP_LISTEN)")
	fs.IntVar(&cfg.Port, "port", port,
		"`port` to serve on in host mode, on this machine's tailnet IPs (env BIELD_PORT)")
	fs.StringVar(&cfg.DataDir, "data-dir", envOr(getenv, "BIELD_DATA_DIR", DefaultDataDir()),
		"`directory` to keep the database and Tailscale state in (env BIELD_DATA_DIR)")
	fs.StringVar(&cfg.HostRoot, "host-root", envOr(getenv, "BIELD_HOST_ROOT", DefaultHostRoot),
		"`directory` whose proc/ and sys/ are the host's, for Bield in a container that mounts them there (env BIELD_HOST_ROOT)")
	fs.StringVar(&cfg.DevUI, "dev-ui", envOr(getenv, "BIELD_DEV_UI", ""),
		"`URL` of a Vite dev server to proxy the web UI to, for development (env BIELD_DEV_UI)")
	editorPorts := fs.String("editor-ports", envOr(getenv, "BIELD_EDITOR_PORTS", DefaultEditorPorts),
		"`range` of ports, such as 4710-4799, to serve each device's VS Code on, one port each (env BIELD_EDITOR_PORTS)")
	fs.StringVar(&cfg.Guacd, "guacd", envOr(getenv, "BIELD_GUACD", ""),
		"`address` of guacd on this machine, such as 127.0.0.1:4822, to open Windows machines' desktops through (env BIELD_GUACD)")
	admins := fs.String("admins", getenv("BIELD_ADMINS"),
		"comma-separated Tailscale `logins` to make admins while Bield has none (env BIELD_ADMINS)")
	demo, demoErr := envBool(getenv, "BIELD_DEMO")
	fs.BoolVar(&cfg.Demo, "demo", demo,
		"run against a made-up tailnet with seeded data, for screenshots and trying Bield out; needs no Tailscale (env BIELD_DEMO)")
	fs.StringVar(&cfg.DemoListen, "demo-listen", envOr(getenv, "BIELD_DEMO_LISTEN", DefaultDemoListen),
		"local `address` to serve the demo on (env BIELD_DEMO_LISTEN)")
	devices, devicesErr := envInt(getenv, "BIELD_DEMO_DEVICES", DefaultDemoDevices)
	fs.IntVar(&cfg.DemoDevices, "demo-devices", devices,
		"`number` of devices in the demo's tailnet, Bield's own included (env BIELD_DEMO_DEVICES)")
	days, daysErr := envFloat(getenv, "BIELD_DEMO_DAYS", DefaultDemoDays)
	fs.Float64Var(&cfg.DemoDays, "demo-days", days,
		"`number` of days of history the demo starts with (env BIELD_DEMO_DAYS)")
	fs.StringVar(&cfg.Installed, "installed", envOr(getenv, "BIELD_INSTALLED", ""),
		"`how` Bield was installed: \"script\" by install.sh, whose upgrade service installs newer releases, or \"docker\" (env BIELD_INSTALLED)")
	fs.StringVar(&cfg.ReleasesURL, "releases-url", envOr(getenv, "BIELD_RELEASES_URL", release.DefaultURL),
		"`URL` of the page of Bield's releases, to look for a newer one at (env BIELD_RELEASES_URL)")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if portErr != nil && !isSet(fs, "port") {
		return Config{}, portErr
	}
	if demoErr != nil && !isSet(fs, "demo") {
		return Config{}, demoErr
	}
	if devicesErr != nil && !isSet(fs, "demo-devices") {
		return Config{}, devicesErr
	}
	if daysErr != nil && !isSet(fs, "demo-days") {
		return Config{}, daysErr
	}
	cfg.Admins = splitList(*admins)
	ports, err := ParsePortRange(*editorPorts)
	if err != nil {
		return Config{}, fmt.Errorf("editor ports: %w", err)
	}
	cfg.EditorPorts = ports
	cfg.ClientMetrics, err = parseClientMetrics(getenv, cfg.Demo)
	if err != nil {
		return Config{}, err
	}
	cfg.Metrics, err = parseMetrics(getenv, cfg.Demo, len(cfg.ClientMetrics.Tags) > 0)
	if err != nil {
		return Config{}, err
	}
	cfg.OIDC, err = parseOIDC(getenv)
	if err != nil {
		return Config{}, err
	}
	cfg.MCPEnabled, err = envBool(getenv, "BIELD_MCP_ENABLED")
	if err != nil {
		return Config{}, err
	}
	cfg.MCPAllowChanges, err = envBool(getenv, "BIELD_MCP_ALLOW_CHANGES")
	if err != nil {
		return Config{}, err
	}
	if cfg.MCPAllowChanges && !cfg.MCPEnabled {
		return Config{}, errors.New("BIELD_MCP_ALLOW_CHANGES requires BIELD_MCP_ENABLED")
	}
	if cfg.MCPEnabled && (cfg.OIDC.Mode == "" || cfg.DevUI != "") {
		return Config{}, errors.New("BIELD_MCP_ENABLED requires BIELD_AUTH_MODE=oidc or both and cannot use the development UI")
	}
	if cfg.Demo && cfg.OIDC.Mode != "" {
		return Config{}, errors.New("demo mode cannot use OIDC")
	}

	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (cfg Config) validate() error {
	if m := cfg.Metrics; m.External && (cfg.HTTPListen == "" || m.Port != 0 || m.Listen != "" || m.Auth == "" || m.Auth == "tailscale") {
		return errors.New("BIELD_METRICS_EXTERNAL_ENABLED requires BIELD_HTTP_LISTEN and shared metrics with static, oidc or none authentication")
	}
	if cfg.HTTPListen != "" {
		if (cfg.OIDC.Mode != "oidc" && cfg.OIDC.Mode != "both") || cfg.DevUI != "" {
			return errors.New("BIELD_HTTP_LISTEN requires BIELD_AUTH_MODE=oidc or both and cannot use the development UI")
		}
		addr, err := netip.ParseAddrPort(cfg.HTTPListen)
		if err != nil || addr.Port() == 0 {
			return errors.New("BIELD_HTTP_LISTEN needs an IP address and port, such as 127.0.0.1:8080")
		}
	}
	if (cfg.TLSCertFile == "") != (cfg.TLSKeyFile == "") {
		return errors.New("set BIELD_TLS_CERT_FILE and BIELD_TLS_KEY_FILE together")
	}
	if cfg.Demo && cfg.TLSCertFile != "" {
		return errors.New("TLS certificate files are for tailnet listeners only")
	}
	if err := cfg.validateMode(); err != nil {
		return err
	}
	switch cfg.Installed {
	case "", InstalledScript, InstalledDocker:
	default:
		return fmt.Errorf("--installed is %q, but it has to be %q, %q or empty", cfg.Installed, InstalledScript, InstalledDocker)
	}
	if u, err := url.Parse(cfg.ReleasesURL); cfg.ReleasesURL != "" && (err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "") {
		return fmt.Errorf("releases URL %q isn't an http:// or https:// URL", cfg.ReleasesURL)
	}
	if cfg.Guacd != "" {
		if _, port, err := net.SplitHostPort(cfg.Guacd); err != nil || port == "" {
			return fmt.Errorf("guacd %q isn't a host and port, such as 127.0.0.1:4822", cfg.Guacd)
		}
	}
	if cfg.DevUI != "" {
		u, err := url.Parse(cfg.DevUI)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("dev UI %q isn't an http:// URL", cfg.DevUI)
		}
		// The URL shows up in error pages that anyone on the tailnet can see.
		if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("the dev UI URL can't have a user, a query or a fragment")
		}
	}
	// The same rule as store.CleanLogin, which config can't import.
	for _, login := range cfg.Admins {
		if strings.ContainsFunc(login, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return fmt.Errorf("admin %q isn't a login, such as alice@example.com (or alice on a Headscale tailnet)", login)
		}
	}
	return nil
}

// validateMode checks the settings for the way Bield runs: a demo, whose
// tailnet is made up, or else a real one.
func (cfg Config) validateMode() error {
	if cfg.Demo {
		switch {
		case cfg.DemoListen == "":
			return errors.New("no demo address: set --demo-listen or BIELD_DEMO_LISTEN")
		case cfg.DemoDevices < 2 || cfg.DemoDevices > MaxDemoDevices:
			return fmt.Errorf("a demo needs from 2 to %d devices, not %d", MaxDemoDevices, cfg.DemoDevices)
		case !(cfg.DemoDays > 0 && cfg.DemoDays <= MaxDemoDays):
			return fmt.Errorf("a demo starts with up to %d days of history, not %v", MaxDemoDays, cfg.DemoDays)
		}
		return nil
	}
	switch {
	case cfg.Tailscale != Embedded && cfg.Tailscale != Host:
		return fmt.Errorf("unknown Tailscale mode %q: use %q or %q", cfg.Tailscale, Embedded, Host)
	case cfg.Hostname == "":
		return errors.New("no hostname: set --hostname or BIELD_HOSTNAME")
	case cfg.ControlURL != "" && cfg.Tailscale == Host:
		return errors.New("--control-url is for embedded mode: in host mode Bield uses the control server " +
			"this machine's Tailscale is logged in to, which `tailscale up --login-server` sets")
	case cfg.Port < 1 || cfg.Port > 65535:
		return fmt.Errorf("port %d is out of range", cfg.Port)
	case cfg.DataDir == "":
		return errors.New("no data directory: set --data-dir or BIELD_DATA_DIR")
	case !validControlURL(cfg.ControlURL):
		return fmt.Errorf("control URL %q isn't an http:// or https:// URL, such as https://headscale.example.com", cfg.ControlURL)
	case !filepath.IsAbs(cfg.HostRoot):
		return fmt.Errorf("host root %q isn't an absolute path", cfg.HostRoot)
	case cfg.Metrics.Port != 0 && cfg.EditorPorts.Has(cfg.Metrics.Port):
		return fmt.Errorf("the editor ports %v include BIELD_METRICS_PORT %d", cfg.EditorPorts, cfg.Metrics.Port)
	case cfg.Tailscale == Host && cfg.Metrics.Port == cfg.Port, cfg.Tailscale == Embedded && (cfg.Metrics.Port == 80 || cfg.Metrics.Port == 443):
		return errors.New("BIELD_METRICS_PORT must differ from the dashboard port")
	case cfg.Tailscale == Host && cfg.EditorPorts.Has(cfg.Port):
		return fmt.Errorf("the editor ports %v include port %d, which Bield is served on", cfg.EditorPorts, cfg.Port)
	case cfg.Tailscale == Embedded && (cfg.EditorPorts.Has(80) || cfg.EditorPorts.Has(443)):
		return fmt.Errorf("the editor ports %v include 80 or 443, which Bield is served on in embedded mode", cfg.EditorPorts)
	}
	return nil
}

// PortRange is a range of ports, both included.
type PortRange struct{ First, Last int }

// ParsePortRange reads a range such as 4710-4799, or a single port.
func ParsePortRange(s string) (PortRange, error) {
	first, last, ok := strings.Cut(s, "-")
	if !ok {
		last = first
	}
	a, errA := strconv.Atoi(strings.TrimSpace(first))
	b, errB := strconv.Atoi(strings.TrimSpace(last))
	if errA != nil || errB != nil || a < 1 || b > 65535 || a > b {
		return PortRange{}, fmt.Errorf("%q isn't a port or a range of ports such as %s", s, DefaultEditorPorts)
	}
	return PortRange{First: a, Last: b}, nil
}

// Has reports whether port is in the range.
func (p PortRange) Has(port int) bool { return port >= p.First && port <= p.Last }

func (p PortRange) String() string {
	if p.First == p.Last {
		return strconv.Itoa(p.First)
	}
	return strconv.Itoa(p.First) + "-" + strconv.Itoa(p.Last)
}

// validControlURL reports whether raw is empty, which means Tailscale's own
// control server, or the address of another: a web address with nothing but
// the host and maybe a port.
func validControlURL(raw string) bool {
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return false
	}
	return u.User == nil && u.RawQuery == "" && u.Fragment == "" && (u.Path == "" || u.Path == "/")
}

// splitList splits a comma-separated list, dropping empty items.
func splitList(s string) []string {
	var items []string
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// isSet reports whether the flag called name was given.
func isSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// DefaultDataDir returns the data directory used when none is set: bield in the
// user's config directory, such as ~/.config/bield on Linux. It returns "" if
// there's no such directory.
func DefaultDataDir() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "bield")
}

func envOr(getenv func(string) string, key, fallback string) string {
	if v := getenv(key); v != "" {
		return v
	}
	return fallback
}

// envBool reads a true or false from an environment variable, which counts as
// false if it's unset or empty.
func envBool(getenv func(string) string, key string) (bool, error) {
	v := getenv(key)
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s=%q isn't true or false", key, v)
	}
	return b, nil
}

func envFloat(getenv func(string) string, key string, fallback float64) (float64, error) {
	v := getenv(key)
	if v == "" {
		return fallback, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("%s=%q isn't a number", key, v)
	}
	return f, nil
}

func envInt(getenv func(string) string, key string, fallback int) (int, error) {
	v := getenv(key)
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s=%q isn't a number", key, v)
	}
	return n, nil
}
