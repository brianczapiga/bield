package tailnet

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"
)

// TLSFiles overrides the tailnet's automatic certificate on the node's HTTPS
// listeners. Leave both paths empty to keep the tailnet's defaults.
type TLSFiles struct {
	CertFile, KeyFile string
}

func (f TLSFiles) load(host string) (*tls.Certificate, error) {
	pair, err := tls.LoadX509KeyPair(f.CertFile, f.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("load TLS certificate and key: %w", err)
	}
	if pair.Leaf == nil {
		pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return nil, err
		}
	}
	if err := pair.Leaf.VerifyHostname(strings.Trim(host, "[]")); err != nil {
		return nil, fmt.Errorf("TLS certificate for %s: %w", host, err)
	}
	now := time.Now()
	if now.Before(pair.Leaf.NotBefore) || !now.Before(pair.Leaf.NotAfter) {
		return nil, errors.New("TLS certificate is expired or not yet valid")
	}
	return &pair, nil
}

// source validates the initial pair before listening. On new handshakes,
// check for renewal at most once a minute. A partial file update shouldn't
// interrupt service while the previous certificate is valid.
func (f TLSFiles) source(host string, log *slog.Logger) (func(*tls.ClientHelloInfo) (*tls.Certificate, error), error) {
	cert, err := f.load(host)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	next := time.Now().Add(time.Minute)
	return func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		mu.Lock()
		defer mu.Unlock()
		now := time.Now()
		if !now.Before(next) {
			next = now.Add(time.Minute)
			if fresh, err := f.load(host); err == nil {
				cert = fresh
			} else if log != nil {
				log.Warn("reload TLS certificate", "error", err)
			}
		}
		if !now.Before(cert.Leaf.NotAfter) {
			return nil, errors.New("TLS certificate expired")
		}
		return cert, nil
	}, nil
}

// A node shares one renewal check and last good pair across the dashboard
// and its editor ports. The node's name is known only after it connects.
type fileSource struct {
	files TLSFiles
	mu    sync.Mutex
	host  string
	get   func(*tls.ClientHelloInfo) (*tls.Certificate, error)
}

func newFileSource(files TLSFiles) *fileSource {
	if files == (TLSFiles{}) {
		return nil
	}
	return &fileSource{files: files}
}

func (f *fileSource) source(host string, log *slog.Logger) (func(*tls.ClientHelloInfo) (*tls.Certificate, error), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.get == nil || f.host != host {
		get, err := f.files.source(host, log)
		if err != nil {
			return nil, err
		}
		f.host, f.get = host, get
	}
	return f.get, nil
}

func (f *fileSource) wrap(ln net.Listener, host string, port int, log *slog.Logger) (net.Listener, string, error) {
	get, err := f.source(host, log)
	if err != nil {
		return nil, "", errors.Join(err, ln.Close())
	}
	return tlsListener(ln, get), appURL("https", host, port), nil
}
