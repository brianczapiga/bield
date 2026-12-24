package metrics_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	"github.com/manasseh-fikadu/bield/internal/config"
	"github.com/manasseh-fikadu/bield/internal/metrics"
	"github.com/manasseh-fikadu/bield/internal/tsmetrics"
)

func TestPassthrough(t *testing.T) {
	t.Parallel()
	reading := func(id string) tsmetrics.Reading {
		name, key, help, value := "tailscaled_inbound_bytes_total", "bield_node_id", "Received", 42.0
		return tsmetrics.Reading{Name: id, LastSuccess: time.Now(), Families: []*dto.MetricFamily{{
			Name: &name, Help: &help, Type: dto.MetricType_COUNTER.Enum(),
			Metric: []*dto.Metric{{Label: []*dto.LabelPair{{Name: &key, Value: &id}}, Counter: &dto.Counter{Value: &value}}},
		}}}
	}
	src := sources()
	calls := 0
	src.Clients = func() map[string]tsmetrics.Reading {
		calls++
		return map[string]tsmetrics.Reading{"alpha": reading("alpha"), "beta": reading("beta"), "lost": {Name: "lost"}}
	}
	for _, tc := range []struct {
		path      string
		pass      bool
		code      int
		own, a, b bool
	}{
		{"/metrics", false, 200, true, false, false},
		{"/metrics/tailscale", false, 404, false, false, false},
		{"/metrics/tailscale/alpha", false, 404, false, false, false},
		{"/metrics", true, 200, true, true, true},
		{"/metrics/bield", true, 200, true, false, false},
		{"/metrics/tailscale", true, 200, false, true, true},
		{"/metrics/tailscale/alpha", true, 200, false, true, false},
		{"/metrics/tailscale/lost", true, 503, false, false, false},
		{"/metrics/tailscale/missing", true, 404, false, false, false},
	} {
		h, err := metrics.New(t.Context(), config.Metrics{Auth: "static", Key: "key", Passthrough: tc.pass}, src)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, nil)
		denied := httptest.NewRecorder()
		h.ServeHTTP(denied, r)
		if denied.Code != 401 {
			t.Fatalf("unauthorized %s: %d", tc.path, denied.Code)
		}
		calls = 0
		r.Header.Set("Authorization", "Bearer key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if calls > 1 {
			t.Errorf("%s read %d snapshots", tc.path, calls)
		}
		body := w.Body.String()
		if w.Code == http.StatusOK {
			if got := w.Header().Get("Content-Type"); got != string(expfmt.NewFormat(expfmt.TypeTextPlain)) {
				t.Errorf("%s content type: %q", tc.path, got)
			}
			parser := expfmt.NewTextParser(model.LegacyValidation)
			if _, err := parser.TextToMetricFamilies(strings.NewReader(body)); err != nil {
				t.Errorf("%s invalid Prometheus text: %v", tc.path, err)
			}
		}
		if w.Code != tc.code || strings.Contains(body, "bield_tailscale_scrape_success{") != tc.own ||
			strings.Contains(body, `bield_node_id="alpha"} 42`) != tc.a || strings.Contains(body, `bield_node_id="beta"} 42`) != tc.b ||
			strings.Count(body, "# TYPE tailscaled_inbound_bytes_total counter") > 1 {
			t.Errorf("%s pass=%t: %d %s", tc.path, tc.pass, w.Code, body)
		}
	}
}
