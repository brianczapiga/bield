package metrics

import (
	"bufio"
	"maps"
	"net/http"
	"slices"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"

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

// Serve the Prometheus text format on every view. Writing each family through
// a bounded buffer avoids building a second copy of a fleet-wide scrape.
func textHandler(g prometheus.Gatherer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		families, err := g.Gather()
		if err != nil {
			http.Error(w, "could not gather metrics", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", string(expfmt.NewFormat(expfmt.TypeTextPlain)))
		if r.Method == http.MethodHead {
			return
		}
		out := bufio.NewWriter(w)
		for _, f := range families {
			if _, err := expfmt.MetricFamilyToText(out, f); err != nil {
				// A partial scrape must not look successful.
				panic(http.ErrAbortHandler)
			}
		}
		if err := out.Flush(); err != nil {
			panic(http.ErrAbortHandler)
		}
	})
}

func (s Sources) views(own prometheus.Gatherer, pass bool) http.Handler {
	mux := http.NewServeMux()
	handler := textHandler(own)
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
		textHandler(prometheus.Gatherers{registry, native(readings)}).ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /metrics/tailscale", func(w http.ResponseWriter, r *http.Request) {
		textHandler(native(s.Clients())).ServeHTTP(w, r)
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
		textHandler(native(map[string]tsmetrics.Reading{id: a})).ServeHTTP(w, r)
	})
	return mux
}
