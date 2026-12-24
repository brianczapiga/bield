package tsmetrics

import (
	"context"
	"net"
	"net/http"
	"net/netip"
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
	p.run(ctx, changed, ticker.C)
}

func (p *Poller) run(ctx context.Context, changed func(), ticks <-chan time.Time) {
	const workers = 8
	type result struct {
		peer    tailnet.Device
		reading Reading
	}
	done := make(chan result, workers)
	active := make(map[string]bool)
	var wg sync.WaitGroup
	defer wg.Wait()

	// Refresh the inventory on schedule, even when earlier requests are still
	// running. Keep pending peers ahead of retries so every peer gets a turn.
	var pending []tailnet.Device
	var targets map[string]netip.Addr
	refresh := func() {
		pending, targets = p.targets(pending, active)
		changed()
	}
	refresh()
	for ctx.Err() == nil {
		// Give a tick priority over refilling all slots with slow peers.
		select {
		case <-ticks:
			refresh()
		default:
		}
		for len(pending) > 0 && len(active) < workers {
			d := pending[0]
			pending = pending[1:]
			if active[d.ID] {
				continue
			}
			active[d.ID] = true
			wg.Go(func() {
				// A failed fetch publishes an empty reading with the previous success time.
				a, _ := p.fetch(ctx, d)
				done <- result{d, a}
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			refresh()
		case res := <-done:
			d := res.peer
			delete(active, d.ID)
			// Discard in-flight results for removed, offline or reassigned peers.
			if targets[d.ID] != d.IPs[0] {
				continue
			}
			p.mu.Lock()
			a := res.reading
			old := p.readings[d.ID]
			if a.LastSuccess.IsZero() {
				a.LastSuccess = old.LastSuccess
			}
			a.Name = old.Name
			p.readings[d.ID] = a
			p.mu.Unlock()
			changed()
		}
	}
}

// targets prioritizes refreshes of healthy peers, then unfinished work from
// the last interval, then new peers and retries. Each peer is queued once.
func (p *Poller) targets(pending []tailnet.Device, active map[string]bool) ([]tailnet.Device, map[string]netip.Addr) {
	s := p.inventory()
	if s.Status == nil || s.StatusErr != nil {
		return nil, nil
	}
	prev := p.Snapshot()
	next := make(map[string]Reading)
	targets := make(map[string]netip.Addr)
	// Preserve queue order across ticks, even when the inventory is sorted.
	waiting := make(map[string]int, len(pending))
	for i, d := range pending {
		waiting[d.ID] = i
	}
	queued := make([]tailnet.Device, len(pending))
	var fresh, retry []tailnet.Device
	for _, d := range s.Status.Peers {
		if d.ID == "" || d.ID == s.Status.Self.ID || !slices.ContainsFunc(d.Tags, func(tag string) bool { return slices.Contains(p.tags, tag) }) {
			continue
		}
		a := prev[d.ID]
		a.Name = d.HostName
		if !d.Online || len(d.IPs) == 0 || !d.IPs[0].IsValid() {
			next[d.ID] = Reading{Name: d.HostName, LastSuccess: a.LastSuccess}
			continue
		}
		next[d.ID] = a
		targets[d.ID] = d.IPs[0]
		i, waitingAlready := waiting[d.ID]
		switch {
		case active[d.ID]:
			continue
		case len(a.Families) > 0:
			fresh = append(fresh, d)
		case waitingAlready:
			queued[i] = d
		default:
			retry = append(retry, d)
		}
	}
	p.mu.Lock()
	p.readings = next
	p.mu.Unlock()
	queued = slices.DeleteFunc(queued, func(d tailnet.Device) bool { return d.ID == "" })
	return slices.Concat(fresh, queued, retry), targets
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
