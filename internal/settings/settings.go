// Package settings holds what admins can change about how Bield watches the
// tailnet, such as when an alert opens, and what it's called. The store keeps
// them, and the Settings page (#10) changes them. Until an admin does, they're
// Defaults.
package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	// The notifications' quiet hours can name any time zone, and a minimal
	// container has no database of them.
	_ "time/tzdata"
	"unicode"
	"unicode/utf8"

	"github.com/manasseh-fikadu/bield/internal/store"
	"github.com/manasseh-fikadu/bield/internal/systemd"
)

// kvKey is the setting in the store's kv table that holds them, as JSON.
const kvKey = "settings"

// MaxName is the longest name Bield can have, in characters.
const MaxName = 40

// MaxFrameOrigins is how many sites can show the network map.
const MaxFrameOrigins = 20

// Settings are what admins can change.
type Settings struct {
	General    General    `json:"general"`
	Thresholds Thresholds `json:"thresholds"`
	// Rules say which alerts Bield raises.
	Rules Rules `json:"rules"`
	// WatchedUnits are the systemd units on the machine Bield runs on that
	// it watches, such as "ssh.service", or "user:app.service" for a user
	// unit of the user Bield runs as. Bield always watches failed units.
	WatchedUnits  []string      `json:"watchedUnits"`
	Retention     Retention     `json:"retention"`
	Notifications Notifications `json:"notifications"`
	// AIBudget is what the AI tools on the tailnet's machines can use before
	// an alert.
	AIBudget AIBudget `json:"aiBudget"`
	// Inference is about the model runners on the tailnet's machines.
	Inference Inference `json:"inference"`
}

// Inference is about the model runners on the tailnet's machines, such as
// Ollama or vLLM.
type Inference struct {
	// Find is whether the agents look for runners and report them. Turning
	// it off drops what they reported.
	Find bool `json:"find"`
}

// General is how Bield presents itself.
type General struct {
	// Name is shown in the header, and in the title of every page.
	Name string `json:"name"`
	// PublicURL is the address that people and agents reach Bield at, such
	// as https://bield.example.ts.net, if it isn't the one the app was
	// opened at. It's used in the links and commands Bield writes. It's ""
	// to use the address of the request.
	PublicURL string `json:"publicUrl"`
	// FrameOrigins are the sites, such as http://homeassistant.local:8123,
	// whose pages may show Bield's network map in a frame. No other page of
	// Bield can be framed.
	FrameOrigins []string `json:"frameOrigins"`
	// SetupDone is whether an admin finished or skipped the first-run setup,
	// which the app shows admins until then.
	SetupDone bool `json:"setupDone"`
	// CheckForUpdates is whether Bield asks GitHub every 6 hours which release
	// is the latest, to tell admins when there's a newer one.
	CheckForUpdates bool `json:"checkForUpdates"`
}

// Thresholds are when a device needs attention, and when an alert opens.
type Thresholds struct {
	// DiskWarn and DiskCritical are how full a disk can get, in percent.
	DiskWarn     float64 `json:"diskWarn"`
	DiskCritical float64 `json:"diskCritical"`
	// MemoryWarn is how much memory can be used, in percent.
	MemoryWarn float64 `json:"memoryWarn"`
	// CPUWarn is how busy the CPUs can be, in percent, on average over
	// CPUWindowMinutes.
	CPUWarn float64 `json:"cpuWarn"`
	// CPUWindowMinutes is how long the CPUs must stay busy to count.
	CPUWindowMinutes int `json:"cpuWindowMinutes"`
	// OfflineMinutes is how long a device can be offline before an alert,
	// if it alerts when it's offline.
	OfflineMinutes int `json:"offlineMinutes"`
	// KeyExpiryDays is how soon before a device's Tailscale key expires to
	// warn about it.
	KeyExpiryDays int `json:"keyExpiryDays"`
	// CheckFailures is how many times in a row a check must fail before an
	// alert.
	CheckFailures int `json:"checkFailures"`
}

// OfflineAfter is OfflineMinutes as a duration.
func (t Thresholds) OfflineAfter() time.Duration {
	return time.Duration(t.OfflineMinutes) * time.Minute
}

// KeyExpiryWarn is KeyExpiryDays as a duration.
func (t Thresholds) KeyExpiryWarn() time.Duration {
	return time.Duration(t.KeyExpiryDays) * 24 * time.Hour
}

// CPUWindow is CPUWindowMinutes as a duration.
func (t Thresholds) CPUWindow() time.Duration {
	return time.Duration(t.CPUWindowMinutes) * time.Minute
}

// MaxCPUWindow is the longest CPU window, which is how much of the CPU's
// past Bield keeps.
const MaxCPUWindow = time.Hour

// Rules say which alerts Bield raises. A device that a rule is off for isn't
// flagged for it in the dashboard either.
type Rules struct {
	// Offline alerts when a device has been off the tailnet for the offline
	// threshold.
	Offline bool `json:"offline"`
	// Relayed alerts when Bield's pings to a device that was direct go
	// through a relay for a while.
	Relayed bool `json:"relayed"`
	// KeyExpiry alerts when a device's Tailscale key is about to expire.
	KeyExpiry bool `json:"keyExpiry"`
	// AgentStopped alerts when a device's agent stops reporting.
	AgentStopped bool `json:"agentStopped"`
	// Disk, Memory and CPU alert when a device passes its threshold.
	Disk   bool `json:"disk"`
	Memory bool `json:"memory"`
	CPU    bool `json:"cpu"`
	// Checks alerts when a check keeps failing.
	Checks bool `json:"checks"`
	// Containers alerts when a Docker container on Bield's machine stops
	// unexpectedly.
	Containers bool `json:"containers"`
	// Units alerts when a systemd unit fails, or a watched one isn't
	// running.
	Units bool `json:"units"`
	// Collectors alerts when one of Bield's own jobs keeps failing.
	Collectors bool `json:"collectors"`
	// AIBudget alerts when the AI tools near or pass a budget of AIBudget.
	AIBudget bool `json:"aiBudget"`
	// ThreadWaiting alerts when a coding tool's thread waits on the user: on
	// a question for 2 minutes, or working with no activity for 10, which is
	// how a permission prompt shows.
	ThreadWaiting bool `json:"threadWaiting"`
}

// Retention is how many days Bield keeps each kind of history. It lasts as
// long as the day count says, and Bield deletes what's older within the hour.
type Retention struct {
	// ActivityDays is how long the activity log and resolved alerts last.
	ActivityDays int `json:"activityDays"`
	// HistoryDays is how long what devices used, and the round-trip times to
	// them, last, in buckets of an hour. What used their CPU, and what their
	// containers used, last 7 days at most.
	HistoryDays int `json:"historyDays"`
	// ChecksDays is how long the results of checks, and the health score,
	// last.
	ChecksDays int `json:"checksDays"`
	// CodingDays is how long what coding tools used, by the hour, and their
	// sessions last (#73).
	CodingDays int `json:"codingDays"`
}

// Notifications are when Bield sends the notifications that its channels
// send. Which alerts a channel hears about is up to the channel.
type Notifications struct {
	// RemindHours is how many hours after the last notification about an
	// alert Bield sends another, while the alert is open and nobody has
	// acknowledged or snoozed it. 0 sends none.
	RemindHours int `json:"remindHours"`
	// Quiet holds notifications back at night.
	Quiet QuietHours `json:"quiet"`
}

// MaxRemindHours is the longest time between reminders: a week.
const MaxRemindHours = 7 * 24

// Remind is RemindHours as a duration, or 0 for no reminders.
func (n Notifications) Remind() time.Duration {
	return time.Duration(n.RemindHours) * time.Hour
}

// QuietHours are the hours of the day when Bield holds notifications back,
// and sends them when the hours end if the alert they're about is still
// there, and nobody has acknowledged it.
type QuietHours struct {
	Enabled bool `json:"enabled"`
	// Start and End are times of the day, such as "22:00" and "07:00". The
	// hours run from Start until End, through midnight if End is earlier.
	Start string `json:"start"`
	End   string `json:"end"`
	// Timezone is the name of the time zone the times are in, such as
	// "Europe/Berlin". It's "" for the one that Bield's machine is in.
	Timezone string `json:"timezone"`
	// AllowCritical sends notifications about critical alerts during the
	// quiet hours too.
	AllowCritical bool `json:"allowCritical"`
}

// Active reports whether t is in the quiet hours.
func (q QuietHours) Active(t time.Time) bool {
	start, ok1 := clock(q.Start)
	end, ok2 := clock(q.End)
	if !q.Enabled || !ok1 || !ok2 || start == end {
		return false
	}
	loc, err := q.location()
	if err != nil {
		loc = time.Local
	}
	t = t.In(loc)
	now := t.Hour()*60 + t.Minute()
	if start < end {
		return now >= start && now < end
	}
	return now >= start || now < end
}

func (q QuietHours) location() (*time.Location, error) {
	if q.Timezone == "" {
		return time.Local, nil
	}
	return time.LoadLocation(q.Timezone)
}

// clock returns the minutes since midnight of a time of day written as
// "15:04", and whether it is one.
func clock(s string) (int, bool) {
	t, err := time.Parse("15:04", s)
	if err != nil || len(s) != len("15:04") {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

// AIBudget is what the AI tools on the tailnet's machines (#73) can use over
// a window of time before an alert: a warning at 80% of a budget, and a
// critical alert once it's spent. The cost is the same API estimate the AI
// usage page shows, and the tokens are the tokens processed, of every kind. A
// budget of 0 is none, and with none, Bield works nothing out.
type AIBudget struct {
	// Window is the time a budget is for, one of the AI usage page's ranges:
	// 24h is the last 24 hours, and 7d and 30d are today and the days before
	// it, as the page counts them.
	Window string `json:"window"`
	// Timezone is the name of the time zone the days of the window are in,
	// such as "Europe/Berlin". It's "" for the one Bield's machine is in.
	Timezone string `json:"timezone"`
	// Cost and Tokens are the budgets of every machine together, in dollars
	// and in tokens.
	Cost   float64 `json:"cost"`
	Tokens int64   `json:"tokens"`
	// MachineCost and MachineTokens are the budgets of each machine on its
	// own.
	MachineCost   float64 `json:"machineCost"`
	MachineTokens int64   `json:"machineTokens"`
}

// The windows an AI budget can have.
var budgetWindows = []string{"24h", "7d", "30d"}

// Limits of an AI budget.
const (
	MaxBudgetCost   = 10_000_000
	MaxBudgetTokens = 1_000_000_000_000_000
)

// Any reports whether b has a budget.
func (b AIBudget) Any() bool {
	return b.Cost > 0 || b.Tokens > 0 || b.MachineCost > 0 || b.MachineTokens > 0
}

// Location returns the time zone of the window's days, or time.Local if it
// names none, or one this machine doesn't know.
func (b AIBudget) Location() *time.Location {
	if b.Timezone == "" {
		return time.Local
	}
	loc, err := time.LoadLocation(b.Timezone)
	if err != nil {
		return time.Local
	}
	return loc
}

// Check returns an error that says what's wrong with b, if anything is.
func (b AIBudget) Check() error {
	if !slices.Contains(budgetWindows, b.Window) {
		return errors.New("the AI usage budget's window must be 24h, 7d or 30d")
	}
	for _, c := range []float64{b.Cost, b.MachineCost} {
		// NaN and infinity can't come from JSON, but can from code.
		if !(c >= 0 && c <= MaxBudgetCost) {
			return fmt.Errorf("an AI usage budget in dollars must be from 0 to %d", MaxBudgetCost)
		}
	}
	for _, n := range []int64{b.Tokens, b.MachineTokens} {
		if n < 0 || n > MaxBudgetTokens {
			return errors.New("an AI usage budget in tokens must be from 0 to a quadrillion")
		}
	}
	if b.Timezone != "" {
		if _, err := time.LoadLocation(b.Timezone); err != nil {
			return fmt.Errorf("%q isn't the name of a time zone, such as Europe/Berlin", b.Timezone)
		}
	}
	return nil
}

// Limits of a retention, in days.
const (
	MaxActivityDays = 365
	MaxHistoryDays  = 90
	MaxChecksDays   = 90
	MaxCodingDays   = 1095
)

// Keep returns r for the store.
func (r Retention) Keep() store.Retention {
	const day = 24 * time.Hour
	return store.Retention{
		Activity: time.Duration(r.ActivityDays) * day,
		History:  time.Duration(r.HistoryDays) * day,
		Checks:   time.Duration(r.ChecksDays) * day,
		Coding:   time.Duration(r.CodingDays) * day,
	}
}

// Defaults returns the settings a new hub starts with.
func Defaults() Settings {
	return Settings{
		General: General{Name: "Bield", CheckForUpdates: true},
		Thresholds: Thresholds{
			DiskWarn:         85,
			DiskCritical:     95,
			MemoryWarn:       92,
			CPUWarn:          90,
			CPUWindowMinutes: 5,
			OfflineMinutes:   10,
			KeyExpiryDays:    14,
			CheckFailures:    2,
		},
		Rules: Rules{
			Offline: true, Relayed: true, KeyExpiry: true, AgentStopped: true, Disk: true, Memory: true, CPU: true,
			Checks: true, Containers: true, Units: true, Collectors: true, AIBudget: true, ThreadWaiting: true,
		},
		// ssh.service is sshd.service on some systems. Bield leaves out the
		// ones a machine doesn't have.
		WatchedUnits: []string{"ssh.service", "sshd.service", "docker.service", "tailscaled.service", "cron.service"},
		Retention:    Retention{ActivityDays: 30, HistoryDays: 7, ChecksDays: 7, CodingDays: 365},
		Notifications: Notifications{
			Quiet: QuietHours{Start: "22:00", End: "07:00", AllowCritical: true},
		},
		AIBudget: AIBudget{Window: "30d"},
	}
}

// ErrCorrupt means the saved settings can't be read, as if they were edited
// by hand.
var ErrCorrupt = errors.New("can't read the saved settings")

// Load returns the settings in st: what an admin saved, and the defaults
// for anything they didn't.
func Load(ctx context.Context, st *store.Store) (Settings, error) {
	s := Defaults()
	raw, ok, err := st.KV(ctx, kvKey)
	if err != nil || !ok {
		return s, err
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return Defaults(), fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	return s, nil
}

// StoreRetention returns how long the store keeps history, for
// store.Options. It fails if the settings can't be read, so the store keeps
// everything.
func StoreRetention(ctx context.Context, st *store.Store) (store.Retention, error) {
	s, err := Load(ctx, st)
	if err != nil {
		return store.Retention{}, err
	}
	return s.Retention.Keep(), nil
}

// Save checks s and saves it in st.
func Save(ctx context.Context, st *store.Store, s Settings) error {
	if err := s.Check(); err != nil {
		return err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return st.SetKV(ctx, kvKey, string(raw))
}

// An InvalidError says why settings aren't allowed, in words an admin can
// read.
type InvalidError struct{ Err error }

func (e *InvalidError) Error() string { return e.Err.Error() }
func (e *InvalidError) Unwrap() error { return e.Err }

// Check returns an *InvalidError that says what's wrong with s, if anything
// is.
func (s Settings) Check() error {
	for _, err := range []error{s.General.Check(), s.Thresholds.Check(), checkUnits(s.WatchedUnits), s.Retention.Check(), s.Notifications.Check(), s.AIBudget.Check()} {
		if err != nil {
			return &InvalidError{err}
		}
	}
	return nil
}

// Check returns an error that says what's wrong with g, if anything is.
func (g General) Check() error {
	switch {
	case g.Name == "" || strings.TrimSpace(g.Name) != g.Name:
		return errors.New("the name can't be empty, or start or end with a space")
	case utf8.RuneCountInString(g.Name) > MaxName:
		return fmt.Errorf("the name can be up to %d characters", MaxName)
	case strings.ContainsFunc(g.Name, unicode.IsControl):
		return errors.New("the name can only be one line")
	}
	if err := checkPublicURL(g.PublicURL); err != nil {
		return err
	}
	if len(g.FrameOrigins) > MaxFrameOrigins {
		return fmt.Errorf("up to %d sites can show the network map", MaxFrameOrigins)
	}
	for _, o := range g.FrameOrigins {
		if err := checkFrameOrigin(o); err != nil {
			return err
		}
	}
	return nil
}

// CleanFrameOrigins returns the origins an admin typed, without spaces around
// them, slashes at their ends, empty ones or repeats. It fails if one isn't
// an origin that a browser can match.
func CleanFrameOrigins(origins []string) ([]string, error) {
	out := make([]string, 0, len(origins))
	for _, o := range origins {
		o = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(o), "/"))
		if o == "" || slices.Contains(out, o) {
			continue
		}
		if err := checkFrameOrigin(o); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, nil
}

// checkFrameOrigin allows only what is safe to write in a
// Content-Security-Policy as it is: no spaces, semicolons or wildcards.
func checkFrameOrigin(s string) error {
	const what = "a site that shows the network map"
	if s == "" {
		return errors.New(what + " can't be empty")
	}
	if err := checkOrigin(s, what, "http://homeassistant.local:8123"); err != nil {
		return err
	}
	u, err := url.Parse(s)
	switch {
	case err != nil || u.Scheme+"://"+u.Host != s:
		return errors.New(what + " can only be a scheme, a host and a port in lower case, such as http://homeassistant.local:8123")
	case strings.Contains(u.Host, "["):
		// Chromium never matches one in frame-ancestors.
		return errors.New(what + " can't be an IPv6 address, since browsers don't accept one here; use its name or IPv4 address")
	}
	return nil
}

// CleanPublicURL returns the address of a public URL that an admin typed:
// without spaces around it or a slash at its end. It fails if it isn't a web
// address that Bield can write links with.
func CleanPublicURL(s string) (string, error) {
	s = strings.TrimSuffix(strings.TrimSpace(s), "/")
	return s, checkPublicURL(s)
}

func checkPublicURL(s string) error {
	if s == "" {
		return nil
	}
	return checkOrigin(s, "the public URL", "https://bield.example.ts.net:8443")
}

// checkOrigin returns an error unless s is http(s)://host with an optional
// port. what names s in the error, and example is one that's allowed.
func checkOrigin(s, what, example string) error {
	u, err := url.Parse(s)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Opaque != "":
		return errors.New(what + " must be a web address, such as " + example)
	case u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(s, "/"):
		return errors.New(what + " can only be a scheme, a host and a port, such as " + example)
	case !validHost(u.Hostname()) || !validPort(u):
		return errors.New(what + " must have a name or an IP address as its host, and a port from 1 to 65535 if it has one")
	}
	return nil
}

// hostName is a DNS name: labels of letters, digits and hyphens.
var hostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)

// validHost reports whether host, without brackets, is a DNS name or an IP
// address without a zone.
func validHost(host string) bool {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Zone() == ""
	}
	return len(host) <= 253 && hostName.MatchString(host)
}

// validPort reports whether u has no port, or a port from 1 to 65535.
func validPort(u *url.URL) bool {
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	port := u.Port()
	if port == "" {
		return true
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

// Check returns an error that says what's wrong with t, if anything is.
func (t Thresholds) Check() error {
	for _, p := range []struct {
		name string
		v    float64
	}{{"disk warning", t.DiskWarn}, {"critical disk", t.DiskCritical}, {"memory", t.MemoryWarn}, {"CPU", t.CPUWarn}} {
		if !(p.v > 0 && p.v <= 100) {
			return fmt.Errorf("the %s threshold must be a percentage above 0", p.name)
		}
	}
	switch {
	case t.DiskCritical < t.DiskWarn:
		return errors.New("a disk can't be critical before it needs a warning")
	case t.CPUWindowMinutes < 1 || t.CPUWindowMinutes > int(MaxCPUWindow/time.Minute):
		return errors.New("the time the CPU must stay busy must be from a minute to an hour")
	case t.OfflineMinutes < 1 || t.OfflineMinutes > 7*24*60:
		return errors.New("the time a device can be offline must be from a minute to a week")
	case t.KeyExpiryDays < 1 || t.KeyExpiryDays > 365:
		return errors.New("the warning before a key expires must be from a day to a year")
	case t.CheckFailures < 1 || t.CheckFailures > 100:
		return errors.New("the failures in a row before an alert must be from 1 to 100")
	}
	return nil
}

func checkUnits(units []string) error {
	for _, u := range units {
		if !systemd.ValidName(strings.TrimPrefix(u, "user:")) {
			return fmt.Errorf("%q isn't the name of a systemd unit", u)
		}
	}
	return nil
}

// Check returns an error that says what's wrong with r, if anything is.
func (r Retention) Check() error {
	for _, p := range []struct {
		name     string
		got, max int
	}{
		{"the activity log", r.ActivityDays, MaxActivityDays},
		{"the history of devices", r.HistoryDays, MaxHistoryDays},
		{"the results of checks", r.ChecksDays, MaxChecksDays},
		{"what AI tools used", r.CodingDays, MaxCodingDays},
	} {
		if p.got < 1 || p.got > p.max {
			return fmt.Errorf("the days to keep %s must be from 1 to %d", p.name, p.max)
		}
	}
	return nil
}

// Check returns an error that says what's wrong with n, if anything is.
func (n Notifications) Check() error {
	if n.RemindHours < 0 || n.RemindHours > MaxRemindHours {
		return fmt.Errorf("the hours between reminders must be from 1 to %d, or 0 for none", MaxRemindHours)
	}
	return n.Quiet.Check()
}

// Check returns an error that says what's wrong with q, if anything is.
func (q QuietHours) Check() error {
	start, ok1 := clock(q.Start)
	end, ok2 := clock(q.End)
	switch {
	case !ok1 || !ok2:
		return errors.New("the quiet hours must start and end at a time of the day, such as 22:00")
	case start == end:
		return errors.New("the quiet hours can't start when they end")
	}
	if _, err := q.location(); err != nil {
		return fmt.Errorf("%q isn't the name of a time zone, such as Europe/Berlin", q.Timezone)
	}
	return nil
}

// For returns t with the thresholds of one device in place of it. A critical
// disk threshold below the warning one, which can follow from changing
// either, becomes the warning one.
func (t Thresholds) For(o store.ThresholdOverrides) Thresholds {
	if o.DiskWarn != nil {
		t.DiskWarn = *o.DiskWarn
	}
	if o.DiskCritical != nil {
		t.DiskCritical = *o.DiskCritical
	}
	if o.MemoryWarn != nil {
		t.MemoryWarn = *o.MemoryWarn
	}
	if o.CPUWarn != nil {
		t.CPUWarn = *o.CPUWarn
	}
	if o.OfflineMinutes != nil {
		t.OfflineMinutes = *o.OfflineMinutes
	}
	t.DiskCritical = max(t.DiskCritical, t.DiskWarn)
	return t
}

// CheckOverrides returns an error that says what's wrong with the
// thresholds o of one device, if anything is, given the settings' t.
func (t Thresholds) CheckOverrides(o store.ThresholdOverrides) error {
	// The CPU window and the rest aren't the device's to set.
	if err := t.For(o).Check(); err != nil {
		return err
	}
	// A critical level the admin typed must not hide behind the warning one.
	if o.DiskWarn != nil && o.DiskCritical != nil && *o.DiskCritical < *o.DiskWarn {
		return errors.New("a disk can't be critical before it needs a warning")
	}
	return nil
}
