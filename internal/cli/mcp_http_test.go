package cli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/manasseh-fikadu/bield/internal/api"
	"github.com/manasseh-fikadu/bield/internal/api/apitest"
	"github.com/manasseh-fikadu/bield/internal/cli"
)

func TestMCPHTTP(t *testing.T) {
	t.Parallel()
	type identity struct{}
	const origin = "https://example.test"
	h, err := cli.MCPHTTP("test", origin, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/me" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected API request %v %v", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"login": r.Context().Value(identity{}), "role": "viewer"})
	}), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, login := range []string{"alice", "bob"} {
		t.Run(login, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(context.WithValue(t.Context(), identity{}, login), "POST", origin+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept", "application/json, text/event-stream")
			r.Header.Set("Mcp-Protocol-Version", "2025-06-18")
			r.Header.Set("Authorization", "Bearer test")
			r.Header.Set("Cookie", "test=1")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 200 || !strings.Contains(w.Body.String(), login) {
				t.Errorf("%d %s", w.Code, w.Body)
			}
		})
	}
}

func TestMCPHTTPChange(t *testing.T) {
	t.Parallel()
	s := apitest.New(t)
	id := openAlert(t, s, "disk:bield", "Disk full")
	apiHandler := api.New(s.Options)
	for _, enabled := range []bool{false, true} {
		h, err := cli.MCPHTTP("test", apitest.URL, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !enabled {
				t.Error("viewer request reached write handler")
				return
			}
			r.RemoteAddr = apitest.LaptopIP.String() + ":1234"
			apiHandler.ServeHTTP(w, r)
		}), enabled)
		if err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"alerts_ack","arguments":{"id":%d}}}`, id)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, apitest.URL+"/mcp", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("Mcp-Protocol-Version", "2025-06-18")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if !enabled && !strings.Contains(w.Body.String(), `"error"`) {
			t.Fatal(w.Body.String())
		}
		if enabled && !strings.Contains(w.Body.String(), apitest.Alice) {
			t.Fatal(w.Body.String())
		}
	}
}

// callRemote calls a remote tool as an admin and returns the HTTP answer.
func callRemote(ctx context.Context, t *testing.T, h http.Handler, name, args string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, apitest.URL+"/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func adminMCP(t *testing.T, api http.HandlerFunc) http.Handler {
	t.Helper()
	h, err := cli.MCPHTTP("test", apitest.URL, api, true)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// A panic in a handler would end the whole process here, without net/http's
// server to recover from it.
func TestMCPHTTP_brokenAnswer(t *testing.T) {
	t.Parallel()
	for name, api := range map[string]http.HandlerFunc{
		"abort": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"bug":   func(http.ResponseWriter, *http.Request) { panic("bug") },
		"after a part": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"login":"half`)
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := callRemote(t.Context(), t, adminMCP(t, api), "whoami", `{}`)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"isError":true`) || !strings.Contains(w.Body.String(), "broke off") {
				t.Errorf("%d %s", w.Code, w.Body)
			}
		})
	}
}

// A file that is too big for a tool must stop being read, not be read whole.
func TestMCPHTTP_bigFile(t *testing.T) {
	t.Parallel()
	const limit = 64 << 20
	s := apitest.New(t)
	hub := api.New(s.Options)
	sent := make(chan int, 1)
	h := adminMCP(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/files/raw") {
			r.RemoteAddr = apitest.LaptopIP.String() + ":1234"
			hub.ServeHTTP(w, r)
			return
		}
		n, chunk := 0, []byte(strings.Repeat("x", 32<<10))
		for n < limit {
			m, err := w.Write(chunk)
			n += m
			if err != nil {
				break
			}
		}
		<-r.Context().Done()
		sent <- n
	})
	w := callRemote(t.Context(), t, h, "files_cat", `{"device":"laptop","path":"/big"}`)
	if !strings.Contains(w.Body.String(), "too long for a tool") {
		t.Fatal(w.Body.String())
	}
	if n := <-sent; n > 4<<20 {
		t.Errorf("the handler sent %d bytes", n)
	}
}

func TestMCPHTTP_ends(t *testing.T) {
	t.Parallel()
	// A handler that answers only once its caller is gone.
	hang := func(ended chan<- time.Duration) http.HandlerFunc {
		start := time.Now()
		return func(_ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
			ended <- time.Since(start)
		}
	}
	t.Run("token expires", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ended := make(chan time.Duration, 1)
			h := adminMCP(t, hang(ended))
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			w := callRemote(ctx, t, h, "whoami", `{}`)
			if got := <-ended; got != 10*time.Second {
				t.Errorf("the API call ended after %v", got)
			}
			if !strings.Contains(w.Body.String(), "access token expired") {
				t.Errorf("%d %q", w.Code, w.Body)
			}
		})
	})
	t.Run("client leaves", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ended := make(chan time.Duration, 1)
			h := adminMCP(t, hang(ended))
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(3*time.Second, cancel)
			callRemote(ctx, t, h, "whoami", `{}`)
			if got := <-ended; got != 3*time.Second {
				t.Errorf("the API call ended after %v", got)
			}
		})
	})
	t.Run("default limit", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ended := make(chan time.Duration, 1)
			w := callRemote(t.Context(), t, adminMCP(t, hang(ended)), "whoami", `{}`)
			if got := <-ended; got != 30*time.Second || !strings.Contains(w.Body.String(), "timed out") {
				t.Errorf("ended after %v: %s", got, w.Body)
			}
		})
	})
}

// An install has minutes, as it does on the command line.
func TestMCPHTTP_slowTool(t *testing.T) {
	t.Parallel()
	s := apitest.New(t)
	hub := api.New(s.Options)
	left := make(chan time.Duration, 1)
	h := adminMCP(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			r.RemoteAddr = apitest.LaptopIP.String() + ":1234"
			hub.ServeHTTP(w, r)
			return
		}
		end, _ := r.Context().Deadline()
		left <- time.Until(end)
		w.WriteHeader(http.StatusNoContent)
	})
	w := callRemote(t.Context(), t, h, "editor_install", `{"device":"laptop"}`)
	select {
	case got := <-left:
		if got < 19*time.Minute {
			t.Errorf("the install has %v", got)
		}
	default:
		t.Fatalf("no install: %s", w.Body)
	}
}

// A proxy can connect over loopback while preserving the public Host.
func TestMCPHTTP_loopback(t *testing.T) {
	t.Parallel()
	h := adminMCP(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"login":"alice","role":"viewer"}`)
	})
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080}
	w := callRemote(context.WithValue(t.Context(), http.LocalAddrContextKey, addr), t, h, "whoami", `{}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "alice") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
