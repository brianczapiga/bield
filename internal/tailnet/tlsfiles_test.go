package tailnet

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
)

func writePair(t *testing.T, files TLSFiles, serial int64, expiry time.Time) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		DNSNames:     []string{"node.example.test"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour), NotAfter: expiry,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.CertFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.KeyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw}), 0600); err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestFileCertificate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := TLSFiles{CertFile: filepath.Join(dir, "cert.pem"), KeyFile: filepath.Join(dir, "key.pem")}
	synctest.Test(t, func(t *testing.T) {
		const name = "node.example.test"
		if _, err := f.source(name, nil); err == nil {
			t.Fatal("accepted missing files")
		}
		writePair(t, f, 1, time.Now().Add(-time.Minute))
		if _, err := f.source(name, nil); err == nil {
			t.Fatal("accepted expired certificate")
		}
		oldKey := f.KeyFile
		f.KeyFile = filepath.Join(dir, "new-key.pem")
		writePair(t, f, 2, time.Now().Add(5*time.Minute))
		mismatch := TLSFiles{CertFile: f.CertFile, KeyFile: oldKey}
		if _, err := mismatch.source(name, nil); err == nil {
			t.Fatal("accepted mismatched private key")
		}
		if _, err := f.source("other.example.test", nil); err == nil {
			t.Fatal("accepted wrong hostname")
		}
		get, err := f.source(name, nil)
		if err != nil {
			t.Fatal(err)
		}
		check := func(want int64) {
			t.Helper()
			c, err := get(nil)
			if err != nil || c.Leaf.SerialNumber.Int64() != want {
				t.Fatalf("want certificate %d, error = %v", want, err)
			}
		}
		check(2)
		writePair(t, f, 3, time.Now().Add(5*time.Minute))
		time.Sleep(time.Minute)
		check(3)
		if err := os.WriteFile(f.KeyFile, []byte("broken"), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		check(3)
		time.Sleep(5 * time.Minute)
		if _, err := get(nil); err == nil {
			t.Fatal("served an expired certificate")
		}
	})
}

// Exercise Host.Listen and the editor port against a local tailscaled stub.
func TestHostTLSFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	files := TLSFiles{CertFile: filepath.Join(dir, "cert"), KeyFile: filepath.Join(dir, "key")}
	roots := x509.NewCertPool()
	roots.AddCert(writePair(t, files, 1, time.Now().Add(time.Hour)))
	mux := http.NewServeMux()
	mux.HandleFunc("/localapi/v0/status", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"TailscaleIPs":["127.0.0.1"],"Self":{"DNSName":"node.example.test."},"CurrentTailnet":{"MagicDNSEnabled":true},"CertDomains":["other.example.test"]}`))
	})
	mux.HandleFunc("/localapi/v0/watch-ipn-bus", func(w http.ResponseWriter, _ *http.Request) {
		if err := json.NewEncoder(w).Encode(ipn.Notify{State: new(ipn.Running)}); err != nil {
			t.Error(err)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lc := &local.Client{Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}
	h := &Host{lc: lc, files: newFileSource(files)}
	defer func() { _ = h.Close() }()
	for _, tc := range []struct {
		name   string
		listen func(context.Context) (net.Listener, string, error)
	}{
		{"dashboard", h.Listen},
		{"editor", func(ctx context.Context) (net.Listener, string, error) { return h.ListenPort(ctx, 0) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A new editor must use the dashboard's last good pair even
			// when the key is being replaced.
			if tc.name == "editor" {
				if err := os.WriteFile(files.KeyFile, []byte("partial"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			l, url, err := tc.listen(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if url != "https://node.example.test:0" {
				t.Errorf("unexpected listener URL %q", url)
			}
			server := &http.Server{Handler: http.NotFoundHandler(), ReadHeaderTimeout: time.Second}
			go func() { _ = server.Serve(l) }()
			defer func() { _ = server.Close() }()
			client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
				RootCAs: roots, ServerName: "node.example.test", MinVersion: tls.VersionTLS12,
			}}}
			defer client.CloseIdleConnections()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+l.Addr().String(), nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.TLS == nil || resp.StatusCode != http.StatusNotFound {
				t.Errorf("expected HTTPS response, got %s", resp.Status)
			}
		})
	}
}
