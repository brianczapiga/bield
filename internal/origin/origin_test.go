package origin_test

import (
	"net/url"
	"testing"

	"github.com/manasseh-fikadu/bield/internal/origin"
)

func TestSame(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		public, host string
		want         bool
	}{
		{"https://dashboard.test", "dashboard.test", true},
		{"https://dashboard.test", "Dashboard.Test.:443", true},
		{"https://dashboard.test:443", "dashboard.test", true},
		{"https://dashboard.test:8443", "dashboard.test:8443", true},
		{"https://[::1]:443", "[::1]", true},
		{"https://dashboard.test", "dashboard.test:80", false},
		{"https://dashboard.test:8443", "dashboard.test", false},
		{"https://dashboard.test", "other.test", false},
		{"https://dashboard.test", "", false},
	} {
		public, err := url.Parse(tt.public)
		if err != nil {
			t.Fatal(err)
		}
		if got := origin.SameHost(public, tt.host); got != tt.want {
			t.Errorf("SameHost(%s, %q) = %v", tt.public, tt.host, got)
		}
		if got := origin.Same(public, "https://"+tt.host); got != tt.want {
			t.Errorf("Same(%s, https://%s) = %v", tt.public, tt.host, got)
		}
		for _, header := range []string{"", "null", "http://" + tt.host, "https://" + tt.host + "/x", "https://" + tt.host + "?a", "https://" + tt.host + "#fragment", "https://me@" + tt.host} {
			if origin.Same(public, header) {
				t.Errorf("Same(%s, %q) = true", tt.public, header)
			}
		}
	}
	if origin.SameHost(nil, "dashboard.test") || origin.Same(nil, "https://dashboard.test") {
		t.Error("a nil URL matched")
	}
}
