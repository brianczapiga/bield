// Package origin compares the hosts and origins of requests with Bield's own
// public URL.
package origin

import (
	"net"
	"net/url"
	"strings"
)

// canonicalHost writes hostport so that two spellings of one address are
// equal: in lower case, without a trailing dot or brackets, and without the
// port that scheme uses anyway.
func canonicalHost(scheme, hostport string) string {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = hostport, ""
	}
	host = strings.ToLower(strings.Trim(strings.TrimSuffix(host, "."), "[]"))
	if port == "" || port == map[string]string{"http": "80", "https": "443"}[scheme] {
		return host
	}
	return net.JoinHostPort(host, port)
}

// SameHost reports whether hostport, such as a request's Host, is the host
// and the port of public. A nil public matches nothing.
func SameHost(public *url.URL, hostport string) bool {
	return public != nil && hostport != "" &&
		canonicalHost(public.Scheme, hostport) == canonicalHost(public.Scheme, public.Host)
}

// Same reports whether the value of an Origin header is public's origin. A
// nil public matches nothing.
func Same(public *url.URL, header string) bool {
	if public == nil {
		return false
	}
	o, err := url.Parse(header)
	return err == nil && o.User == nil && o.Path == "" && !strings.ContainsAny(header, "?#") && o.Scheme == public.Scheme && SameHost(public, o.Host)
}
