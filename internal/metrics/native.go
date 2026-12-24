package metrics

import (
	"maps"
	"net/http"
	"slices"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"

	"github.com/manasseh-fikadu/bield/internal/tsmetrics"
)

// Native peer samples are already validated at collection time. Order peers
// consistently so a version with different family metadata cannot break the
// rest of an aggregate scrape.
func native(readings map[string]tsmetrics.Reading) prometheus.Gatherer {
	return prometheus.GathererFunc(func() ([]*dto.MetricFamily, error) {
		var parts prometheus.Gatherers
		seen := map[string]*dto.MetricFamily{}
		for _, id := range slices.Sorted(maps.Keys(readings)) {
			var families []*dto.MetricFamily
			for _, f := range readings[id].Families {
				prev := seen[f.GetName()]
				if prev != nil && (prev.GetType() != f.GetType() || prev.GetHelp() != f.GetHelp()) {
					continue
				}
				seen[f.GetName()] = f
				families = append(families, f)
			}
			parts = append(parts, prometheus.GathererFunc(func() ([]*dto.MetricFamily, error) { return families, nil }))
		}
		return parts.Gather()
	})
}

func (s Sources) views(own prometheus.Gatherer, pass bool) http.Handler {
	mux := http.NewServeMux()
	handler := promhttp.HandlerFor(own, promhttp.HandlerOpts{})
	mux.Handle("GET /metrics/bield", handler)
	if !pass || s.Clients == nil {
		mux.Handle("GET /metrics", handler)
		return mux
	}
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		// The scrape status and native counters must describe the same poll.
		readings := s.Clients()
		current := s
		current.Clients = func() map[string]tsmetrics.Reading { return readings }
		registry := prometheus.NewRegistry()
		registry.MustRegister(current)
		promhttp.HandlerFor(prometheus.Gatherers{registry, native(readings)}, promhttp.HandlerOpts{}).ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /metrics/tailscale", func(w http.ResponseWriter, r *http.Request) {
		promhttp.HandlerFor(native(s.Clients()), promhttp.HandlerOpts{}).ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /metrics/tailscale/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		a, ok := s.Clients()[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if len(a.Families) == 0 {
			http.Error(w, "no fresh metrics", http.StatusServiceUnavailable)
			return
		}
		promhttp.HandlerFor(native(map[string]tsmetrics.Reading{id: a}), promhttp.HandlerOpts{}).ServeHTTP(w, r)
	})
	return mux
}
