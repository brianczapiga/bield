package tailnet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"syscall"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/net/netns"
)

// Host uses the tailscaled that runs on the machine, through its local
// socket. Bield listens on the machine's tailnet IPs, so tailscaled has to use
// a TUN device (the default) rather than userspace networking.
type Host struct {
	localAPI
	files *fileSource
	port  int
	log   *slog.Logger

	mu sync.Mutex
	ln net.Listener
	// domain is the name the app's certificate is for, if Listen chose
	// HTTPS, so other ports serve HTTPS too.
	domain string
}

// HostOptions configures NewHost.
type HostOptions struct {
	TLS TLSFiles
	// Port is the port to serve the app on, on each of the machine's tailnet
	// IPs.
	Port int
	// Socket is tailscaled's LocalAPI socket. If it's empty, the platform's
	// default is used.
	Socket string
	// Logger receives progress while Listen waits for Tailscale. Nil discards
	// it.
	Logger *slog.Logger
}

// NewHost connects to the machine's tailscaled. It fails if tailscaled isn't
// running, but not if it's logged out: Listen waits for that.
func NewHost(ctx context.Context, opts HostOptions) (*Host, error) {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	lc := &local.Client{Socket: opts.Socket}
	if _, err := lc.StatusWithoutPeers(ctx); err != nil {
		return nil, fmt.Errorf("connect to Tailscale on this machine: %w", err)
	}
	return &Host{lc: lc, files: newFileSource(opts.TLS), port: opts.Port, log: log}, nil
}

// Connectivity runs the netcheck over the machine's own routes, unless
// tailscaled uses an exit node.
//
// Bield may not set SO_MARK, so netns binds the probes to the default
// interface. That skips an exit node, which is right: the check is about this
// machine's uplink. But it also loses replies from a DERP/STUN server on this
// machine that is reached through NAT, such as a published container port, so
// without an exit node netns is turned off. The switch is process-wide, and
// nothing else in host mode uses netns.
func (h *Host) Connectivity(ctx context.Context) (*Connectivity, error) {
	st, err := h.lc.StatusWithoutPeers(ctx)
	if err != nil {
		return nil, err
	}
	netns.SetEnabled(st.ExitNodeStatus != nil)
	return h.localAPI.Connectivity(ctx)
}

// Dial connects to addr through the machine's network stack, which routes
// tailnet addresses to tailscaled.
func (h *Host) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

// Listen waits until the machine is on the tailnet and listens on its tailnet
// IPs. Supplied certificate files take precedence. Otherwise the app uses
// the machine's certificate if tailscaled makes one available, or plain HTTP.
func (h *Host) Listen(ctx context.Context) (net.Listener, string, error) {
	st, err := waitRunning(ctx, h.lc, func(s ipn.State) {
		if s == ipn.NeedsLogin || s == ipn.Stopped {
			h.log.Warn("waiting for Tailscale on this machine to connect; run `tailscale up`", "state", s.String())
		}
	})
	if err != nil {
		return nil, "", err
	}

	ln, err := listenOn(ctx, st.TailscaleIPs, h.port, h.log)
	if err != nil {
		return nil, "", err
	}

	url := appURL("http", hostForURL(st), h.port)
	if h.files != nil {
		ln, url, err = h.files.wrap(ln, hostForURL(st), h.port, h.log)
		if err != nil {
			return nil, "", err
		}
	} else if domain, ok := certDomain(st); ok {
		err := h.fetchCert(ctx, domain)
		switch {
		case local.IsAccessDeniedError(err):
			h.log.Warn("tailscaled won't give Bield this machine's HTTPS certificate, so Bield is served over plain HTTP; "+
				"run Bield as root, or make its user the Tailscale operator with `sudo tailscale set --operator=$USER`",
				"domain", domain)
		case err != nil:
			// The tailnet has HTTPS on, so keep to it, as embedded mode does:
			// each TLS handshake asks for the certificate again, and a failed
			// fetch from Let's Encrypt shouldn't move the app to another URL.
			h.log.Warn("couldn't get this machine's HTTPS certificate yet; Bield serves HTTPS anyway "+
				"and asks again on each connection", "domain", domain, "error", err)
			fallthrough
		default:
			ln = tlsListener(ln, h.lc.GetCertificate)
			url = appURL("https", domain, h.port)
			h.mu.Lock()
			h.domain = domain
			h.mu.Unlock()
		}
	}

	h.mu.Lock()
	h.ln = ln
	h.mu.Unlock()
	return ln, url, nil
}

// ListenPort listens on port of each of the machine's tailnet IPs, over HTTPS
// if Listen chose it.
func (h *Host) ListenPort(ctx context.Context, port int) (net.Listener, string, error) {
	st, err := waitRunning(ctx, h.lc, func(ipn.State) {})
	if err != nil {
		return nil, "", err
	}
	ln, err := listenOn(ctx, st.TailscaleIPs, port, h.log)
	if err != nil {
		return nil, "", err
	}
	if h.files != nil {
		return h.files.wrap(ln, hostForURL(st), port, h.log)
	}
	h.mu.Lock()
	domain := h.domain
	h.mu.Unlock()
	if domain != "" {
		return tlsListener(ln, h.lc.GetCertificate), appURL("https", domain, port), nil
	}
	return ln, appURL("http", hostForURL(st), port), nil
}

// listenOn listens on port of each of ips, as one listener. An IP it can't
// listen on is skipped, unless it can't listen on any.
func listenOn(ctx context.Context, ips []netip.Addr, port int, log *slog.Logger) (net.Listener, error) {
	var (
		lns     []net.Listener
		lc      net.ListenConfig
		lastErr error
	)
	for _, ip := range ips {
		addr := netip.AddrPortFrom(ip, uint16(port)) //nolint:gosec // G115: the callers check the port is in range.
		ln, err := lc.Listen(ctx, "tcp", addr.String())
		if err != nil {
			// An IPv6 address can fail on a machine with IPv6 turned off.
			log.Warn("listen on a tailnet address", "address", addr.String(), "error", err)
			lastErr = err
			continue
		}
		lns = append(lns, ln)
	}
	if len(lns) == 0 {
		if errors.Is(lastErr, syscall.EADDRINUSE) {
			return nil, fmt.Errorf("port %d of this machine's tailnet IPs is in use: %w", port, lastErr)
		}
		return nil, fmt.Errorf("can't listen on any of this machine's tailnet IPs on port %d; "+
			"Bield's host mode needs tailscaled to use a TUN device, not userspace networking", port)
	}
	return newMultiListener(lns), nil
}

// fetchCert gets the certificate for domain now, which also finds out whether
// tailscaled lets Bield have it.
func (h *Host) fetchCert(ctx context.Context, domain string) error {
	ctx, cancel := context.WithTimeout(ctx, certTimeout)
	defer cancel()
	_, _, err := h.lc.CertPair(ctx, domain)
	return err
}

// Close closes the listener. It leaves the machine's Tailscale alone.
func (h *Host) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ln == nil {
		return nil
	}
	return h.ln.Close()
}
