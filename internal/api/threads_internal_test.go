package api

import (
	"testing"

	"golang.org/x/mod/semver"

	"github.com/manasseh-fikadu/bield/agent"
)

// The hub must recognize both its bundled agents and the first version of
// each that reported threads.
func TestThreadsSince(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, since, first string }{
		{"agent.sh", threadsSince, "v1.6.0"},
		{"agent.ps1", windowsThreadsSince, "v1.7.0"},
	} {
		if !semver.IsValid(tc.since) || semver.Compare(tc.since, tc.first) > 0 {
			t.Errorf("%s threads start at %q, want a version no later than %s", tc.name, tc.since, tc.first)
		}
		if semver.Compare("v"+agent.Version, tc.since) < 0 {
			t.Errorf("%s is %s, before %s", tc.name, agent.Version, tc.since)
		}
	}
}
