package oidc_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/manasseh-fikadu/bield/internal/api"
	"github.com/manasseh-fikadu/bield/internal/api/apitest"
	"github.com/manasseh-fikadu/bield/internal/cli"
	"github.com/manasseh-fikadu/bield/internal/oidc"
	"github.com/manasseh-fikadu/bield/internal/tailnet"
)

func TestMCPMixedMode(t *testing.T) {
	t.Parallel()
	const base = "https://dashboard.test"
	opts := apitest.New(t).Options
	opts.AuthMode, opts.OIDCPublicURL, opts.OIDC = "both", base, &oidc.Service{}
	who := opts.WhoIs
	opts.WhoIs = func(ctx context.Context, addr string) (*tailnet.Identity, error) {
		t.Error("MCP called WhoIs")
		return who(ctx, addr)
	}
	dashboard := api.New(opts)
	tools, err := cli.MCPHTTP("test", base, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Even a request from Alice's admin laptop must keep the token's role.
		r.RemoteAddr = apitest.LaptopIP.String() + ":1234"
		dashboard.ServeHTTP(w, r)
	}), false)
	if err != nil {
		t.Fatal(err)
	}
	ctx := oidc.WithMCPIdentity(t.Context(), oidc.Identity{Login: "oidc:bob", Role: "viewer", Expires: time.Now().Add(time.Hour)})
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, base+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	w := httptest.NewRecorder()
	tools.ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "oidc:bob") || !strings.Contains(w.Body.String(), "viewer") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
