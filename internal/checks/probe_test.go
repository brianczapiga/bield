package checks

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// Like tsdial.sysConn, the dialer returns a connected UDP socket with only
// net.Conn's methods. A DNS server must be able to parse each write as is.
func TestResolverLookupWrappedUDP(t *testing.T) {
	t.Parallel()
	lookup := resolverLookup(func(_ context.Context, network, addr string) (net.Conn, error) {
		if network != "udp" {
			return nil, fmt.Errorf("unexpected DNS transport %s", network)
		}
		client, server := net.Pipe()
		go func() {
			defer func() { _ = server.Close() }()
			buf := make([]byte, 1500)
			n, err := server.Read(buf)
			if err != nil {
				return
			}
			var msg dnsmessage.Message
			if err := msg.Unpack(buf[:n]); err != nil || len(msg.Questions) != 1 {
				t.Errorf("invalid UDP DNS query %x: %v", buf[:n], err)
				return
			}
			q := msg.Questions[0]
			msg.Response = true
			msg.RecursionAvailable = true
			if q.Type == dnsmessage.TypeA {
				msg.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: q.Name, Type: q.Type, Class: q.Class},
					Body:   &dnsmessage.AResource{A: [4]byte{192, 0, 2, 1}},
				}}
			}
			response, err := msg.Pack()
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = server.Write(response)
		}()
		return struct{ net.Conn }{client}, nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	got, err := lookup(ctx, "probe.example.test.")
	if err != nil || !slices.Equal(got, []netip.Addr{netip.MustParseAddr("192.0.2.1")}) {
		t.Fatalf("lookup = %v, %v", got, err)
	}
}
