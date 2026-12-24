// Package tsmetrics reads Tailscale's native client metrics from selected peers.
package tsmetrics

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	"github.com/manasseh-fikadu/bield/internal/tailnet"
)

const maxBytes = 128 << 10

var errInvalid = errors.New("invalid Tailscale metrics")

// Reading is immutable after publication. Missing observations are distinct from zeros.
type Reading struct {
	Name              string
	LastSuccess       time.Time
	Families          []*dto.MetricFamily
	Inbound, Outbound map[string]float64
	Drops, Warnings   *float64
}

func (p *Poller) fetch(ctx context.Context, d tailnet.Device) (Reading, error) {
	addr := netip.AddrPortFrom(d.IPs[0], 5252)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr.String()+"/metrics", nil)
	if err != nil {
		return Reading{}, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return Reading{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Reading{}, errInvalid
	}
	return parse(resp.Body, d)
}

func parse(r io.Reader, d tailnet.Device) (Reading, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil || len(data) > maxBytes {
		return Reading{}, errInvalid
	}
	parser := expfmt.NewTextParser(model.LegacyValidation)
	families, err := parser.TextToMetricFamilies(bytes.NewReader(data))
	if err != nil {
		return Reading{}, err
	}
	out := Reading{Name: d.HostName}
	count := 0
	for name, f := range families {
		if !strings.HasPrefix(name, "tailscaled_") {
			continue
		}
		if f.GetType() != dto.MetricType_COUNTER && f.GetType() != dto.MetricType_GAUGE {
			return Reading{}, errInvalid
		}
		count += len(f.Metric)
		if count > 512 {
			return Reading{}, errInvalid
		}
		for _, m := range f.Metric {
			if m.TimestampMs != nil || len(m.Label) > 16 {
				return Reading{}, errInvalid
			}
			v := m.GetCounter().GetValue() + m.GetGauge().GetValue()
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				return Reading{}, errInvalid
			}
			for _, label := range m.Label {
				key := label.GetName()
				if strings.HasPrefix(key, "bield_") || strings.HasPrefix(key, "__") || key == "job" || key == "instance" {
					return Reading{}, errInvalid
				}
			}
			out.observe(name, m, v)
			m.Label = append(m.Label, pair("bield_node", d.HostName), pair("bield_node_id", d.ID))
		}
		out.Families = append(out.Families, f)
	}
	// A sum of individually finite packet counts can still overflow.
	if count == 0 || out.Drops != nil && math.IsInf(*out.Drops, 0) {
		return Reading{}, errInvalid
	}
	// Check for duplicate series and normalize labels before publishing shared data.
	validated, err := prometheus.Gatherers{prometheus.GathererFunc(func() ([]*dto.MetricFamily, error) { return out.Families, nil })}.Gather()
	if err != nil {
		return Reading{}, err
	}
	out.Families = validated
	out.LastSuccess = time.Now()
	return out, nil
}

func pair(k, v string) *dto.LabelPair { return &dto.LabelPair{Name: &k, Value: &v} }

func (r *Reading) observe(name string, m *dto.Metric, v float64) {
	var path, kind string
	for _, l := range m.Label {
		switch l.GetName() {
		case "path":
			path = l.GetValue()
		case "type":
			kind = l.GetValue()
		}
	}
	switch name {
	case "tailscaled_health_messages":
		if kind == "warning" {
			r.Warnings = &v
		}
	case "tailscaled_inbound_dropped_packets_total", "tailscaled_outbound_dropped_packets_total":
		if r.Drops == nil {
			r.Drops = new(float64)
		}
		*r.Drops += v
	case "tailscaled_inbound_bytes_total", "tailscaled_outbound_bytes_total":
		switch path {
		case "derp", "direct_ipv4", "direct_ipv6", "peer_relay_ipv4", "peer_relay_ipv6":
		default:
			return
		}
		dst := &r.Inbound
		if name == "tailscaled_outbound_bytes_total" {
			dst = &r.Outbound
		}
		if *dst == nil {
			*dst = make(map[string]float64)
		}
		(*dst)[path] = v
	}
}
