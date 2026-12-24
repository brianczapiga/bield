package tsmetrics

import (
	"context"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/manasseh-fikadu/bield/internal/tailnet"
)

type Poller struct {
	client    *http.Client
	inventory func() tailnet.Snapshot
	tags      []string
	interval  time.Duration
	mu        sync.RWMutex
	readings  map[string]Reading
}

func New(dial func(context.Context, string, string) (net.Conn, error), inventory func() tailnet.Snapshot, tags []string, interval time.Duration) *Poller {
	return &Poller{
		inventory: inventory, tags: tags, interval: interval,
		client: &http.Client{
			Transport: &http.Transport{
				DialContext:            dial,
				DisableKeepAlives:      true,
				DisableCompression:     true,
				MaxResponseHeaderBytes: 16384,
			},
			Timeout:       5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (p *Poller) Run(ctx context.Context, changed func()) {
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		p.poll(ctx)
		changed()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (p *Poller) poll(ctx context.Context) {
	s := p.inventory()
	if s.Status == nil || s.StatusErr != nil {
		return
	}
	prev := p.Snapshot()
	next := make(map[string]Reading)
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, d := range s.Status.Peers {
		if d.ID == "" || d.ID == s.Status.Self.ID || !slices.ContainsFunc(d.Tags, func(tag string) bool { return slices.Contains(p.tags, tag) }) {
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Go(func() {
			defer func() { <-slots }()
			a := Reading{Name: d.HostName, LastSuccess: prev[d.ID].LastSuccess}
			if d.Online && len(d.IPs) > 0 && d.IPs[0].IsValid() {
				if got, err := p.fetch(ctx, d); err == nil {
					a = got
				}
			}
			mu.Lock()
			next[d.ID] = a
			mu.Unlock()
		})
	}
	wg.Wait()
	p.mu.Lock()
	p.readings = next
	p.mu.Unlock()
}

func (p *Poller) Snapshot() map[string]Reading { return p.snapshot(time.Now()) }

func (p *Poller) snapshot(now time.Time) map[string]Reading {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make(map[string]Reading, len(p.readings))
	for id, a := range p.readings {
		if now.Sub(a.LastSuccess) >= 2*p.interval {
			a = Reading{Name: a.Name, LastSuccess: a.LastSuccess}
		}
		out[id] = a
	}
	return out
}
