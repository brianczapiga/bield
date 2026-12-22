package api_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/manasseh-fikadu/bield/agent"
	"github.com/manasseh-fikadu/bield/internal/agents"
	"github.com/manasseh-fikadu/bield/internal/api"
	"github.com/manasseh-fikadu/bield/internal/hostmetrics"
	"github.com/manasseh-fikadu/bield/internal/store"
	"github.com/manasseh-fikadu/bield/internal/threads"
)

// beatWith returns laptopBeat with a "threads" field.
func beatWith(hash, list string) string {
	return strings.TrimSuffix(laptopBeat, "}") + `,"threads":{"v":1,"hash":"` + hash + `","list":[` + list + `]}}`
}

func threadsReport(state string) (body, hash string) {
	body = fmt.Sprintf(`{"v":1,"threads":[{"id":"s1","tool":"claude","state":%q,"title":"Fix the build","startedAt":%d}],"leftOut":0}`,
		state, time.Now().Unix())
	sum := sha256.Sum256([]byte(body))
	return body, hex.EncodeToString(sum[:])
}

// An agent says its threads' states in every heartbeat, and sends them in
// full when Bield asks, which it does when it has no report or the hash in
// the heartbeat isn't that of its report. They go stale with the agent, and
// are dropped an hour after.
func TestThreads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := testStore(t)
		synctest.Wait()
		opts := withStore(t, testTailnet(), st, api.Options{Threads: threads.NewStore()})
		h := api.New(opts)
		secret := enrolled(t, st, "laptop")
		if err := st.SetCoding(t.Context(), "laptop", true); err != nil {
			t.Fatal(err)
		}
		beat := func(body, want string) {
			t.Helper()
			if rec := sendBeat(t, h, laptopIP, secret, body); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
				t.Fatalf("heartbeat = %d %s, want %s", rec.Code, rec.Body, want)
			}
		}

		// An agent older than threads doesn't hear of them.
		beat(laptopBeat, `{"coding":{"enabled":true},"inference":{"enabled":false}}`)
		beat(beatWith("", ""), `{"coding":{"enabled":true},"threads":{"report":true},"inference":{"enabled":false}}`)
		body, hash := threadsReport("working")
		if rec := sendAs(t, h, http.MethodPost, "/api/agent/threads", laptopIP, secret, body); rec.Code != http.StatusNoContent {
			t.Fatalf("report = %d %s, want 204", rec.Code, rec.Body)
		}
		beat(beatWith(hash, `{"id":"s1","tool":"claude","s":"waiting"}`), `{"coding":{"enabled":true},"threads":{"report":false},"inference":{"enabled":false}}`)
		v, ok := opts.Threads.Device("laptop", time.Now())
		if !ok || len(v.Threads) != 1 || v.Threads[0].State != threads.Waiting || v.Threads[0].Title != "Fix the build" {
			t.Fatalf("threads = %+v, want s1 waiting, as the heartbeat says", v)
		}
		beat(beatWith("an older one", ""), `{"coding":{"enabled":true},"threads":{"report":true},"inference":{"enabled":false}}`)

		bad, _ := threadsReport("thinking")
		if rec := sendAs(t, h, http.MethodPost, "/api/agent/threads", laptopIP, secret, bad); rec.Code != http.StatusBadRequest {
			t.Errorf("a report with an unknown state = %d %s, want 400", rec.Code, rec.Body)
		}

		time.Sleep(agents.StaleAfter + time.Second)
		if v, _ := opts.Threads.Device("laptop", time.Now()); !v.Stale {
			t.Error("threads aren't stale once the agent is")
		}
		time.Sleep(threads.DropAfter)
		if _, ok := opts.Threads.Device("laptop", time.Now()); ok {
			t.Error("threads stayed an hour after the agent went stale")
		}
	})
}

// Bield ignores threads from a device whose coding tools aren't watched, and
// forgets them when watching is turned off.
func TestThreads_watchOff(t *testing.T) {
	t.Parallel()
	st := testStore(t)
	opts := withStore(t, testTailnet(), st, api.Options{Threads: threads.NewStore()})
	h := api.New(opts)
	secret := enrolled(t, st, "laptop")
	body, hash := threadsReport("idle")

	if rec := sendBeat(t, h, laptopIP, secret, beatWith(hash, "")); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != offAnswer {
		t.Errorf("heartbeat = %d %s, want 200 and nothing about threads", rec.Code, rec.Body)
	}
	if rec := sendAs(t, h, http.MethodPost, "/api/agent/threads", laptopIP, secret, body); rec.Code != http.StatusConflict {
		t.Errorf("report = %d %s, want 409", rec.Code, rec.Body)
	}
	if _, ok := opts.Threads.Device("laptop", time.Now()); ok {
		t.Fatal("Bield kept threads of a device that isn't watched")
	}

	for _, off := range []func(){
		func() { send(t, h, http.MethodPut, "/api/devices/laptop/coding", laptopIP, `{"enabled":false}`) },
		func() { send(t, h, http.MethodPost, "/api/coding/watch", laptopIP, `{"enabled":false}`) },
	} {
		if err := st.SetCoding(t.Context(), "laptop", true); err != nil {
			t.Fatal(err)
		}
		if rec := sendAs(t, h, http.MethodPost, "/api/agent/threads", laptopIP, secret, body); rec.Code != http.StatusNoContent {
			t.Fatalf("report = %d %s, want 204", rec.Code, rec.Body)
		}
		off()
		if _, ok := opts.Threads.Device("laptop", time.Now()); ok {
			t.Error("Bield kept threads after watching was turned off")
		}
	}
}

// The machine Bield runs on reports its threads too, though Bield measures it
// itself.
func TestThreads_hub(t *testing.T) {
	t.Parallel()
	st := testStore(t)
	opts := withStore(t, testTailnet(), st, api.Options{Threads: threads.NewStore()})
	opts.Feed = api.NewFeed(api.FeedOptions{
		Tailnet: opts.Snapshot, Store: st, Agents: opts.Agents,
		Host: func() hostmetrics.Reading { return hostmetrics.Reading{} },
	})
	h := api.New(opts)
	if err := st.SetCoding(t.Context(), store.HubID, true); err != nil {
		t.Fatal(err)
	}
	secret := enrolled(t, st, "bield")
	if rec := sendBeat(t, h, bieldIP, secret, beatWith("", "")); !strings.Contains(rec.Body.String(), `"threads":{"report":true}`) {
		t.Fatalf("heartbeat = %d %s, want it to ask for a report", rec.Code, rec.Body)
	}
	body, _ := threadsReport("idle")
	if rec := sendAs(t, h, http.MethodPost, "/api/agent/threads", bieldIP, secret, body); rec.Code != http.StatusNoContent {
		t.Fatalf("report = %d %s, want 204", rec.Code, rec.Body)
	}
	if _, ok := opts.Threads.Device(store.HubID, time.Now()); !ok {
		t.Error("Bield didn't keep the threads of its own machine")
	}
	if reports := opts.Agents.Reports(); len(reports) != 0 {
		t.Errorf("Bield kept a report of its own machine from an agent: %v", reports)
	}
}

// sendGated sends an agent's request whose body waits for release once the
// handler starts to read it, and returns the response when it's done.
func sendGated(t *testing.T, h http.Handler, target string, from netip.Addr, secret, body string) (reading, release chan struct{}, done chan *httptest.ResponseRecorder) {
	t.Helper()
	g := &gatedReader{r: strings.NewReader(body), reading: make(chan struct{}), release: make(chan struct{})}
	req := newRequestBody(t, http.MethodPost, target, from, g)
	req.Header.Set("Authorization", "Bearer "+secret)
	done = make(chan *httptest.ResponseRecorder)
	go func() { done <- serve(h, req) }()
	return g.reading, g.release, done
}

// A report that was on its way when watching was turned off, or its agent
// revoked, leaves nothing; so does one that came before.
func TestThreads_forgotten(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name         string
		method, path string
		agentSecret  bool // the request is the agent's own
		wantOnTheWay int
	}{
		{"watching turned off", http.MethodPut, "/api/devices/laptop/coding", false, http.StatusConflict},
		{"the agent revoked", http.MethodDelete, "/api/devices/laptop/agent", false, http.StatusUnauthorized},
		{"the agent uninstalled", http.MethodDelete, "/api/agent/enrollment", true, http.StatusUnauthorized},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := testStore(t)
			opts := withStore(t, testTailnet(), st, api.Options{Threads: threads.NewStore()})
			h := api.New(opts)
			if err := st.SetCoding(t.Context(), "laptop", true); err != nil {
				t.Fatal(err)
			}
			secret := enrolled(t, st, "laptop")
			body, _ := threadsReport("idle")
			if rec := sendAs(t, h, http.MethodPost, "/api/agent/threads", laptopIP, secret, body); rec.Code != http.StatusNoContent {
				t.Fatalf("report = %d %s, want 204", rec.Code, rec.Body)
			}
			reading, release, done := sendGated(t, h, "/api/agent/threads", laptopIP, secret, body)
			<-reading
			var rec *httptest.ResponseRecorder
			if tt.agentSecret {
				rec = sendAs(t, h, tt.method, tt.path, laptopIP, secret, "")
			} else {
				rec = send(t, h, tt.method, tt.path, laptopIP, `{"enabled":false}`)
			}
			if rec.Code >= 300 {
				t.Fatalf("%s %s = %d %s", tt.method, tt.path, rec.Code, rec.Body)
			}
			close(release)
			if rec := <-done; rec.Code != tt.wantOnTheWay {
				t.Errorf("the report on its way = %d %s, want %d", rec.Code, rec.Body, tt.wantOnTheWay)
			}
			if _, ok := opts.Threads.Device("laptop", time.Now()); ok {
				t.Error("Bield kept the laptop's threads")
			}
		})
	}
}

// A heartbeat from the machine Bield runs on that was on its way when its
// agent was revoked doesn't bring threads back.
func TestThreads_hubRevokedOnTheWay(t *testing.T) {
	t.Parallel()
	st := testStore(t)
	opts := withStore(t, testTailnet(), st, api.Options{Threads: threads.NewStore()})
	opts.Feed = api.NewFeed(api.FeedOptions{
		Tailnet: opts.Snapshot, Store: st, Agents: opts.Agents,
		Host: func() hostmetrics.Reading { return hostmetrics.Reading{} },
	})
	h := api.New(opts)
	if err := st.SetCoding(t.Context(), store.HubID, true); err != nil {
		t.Fatal(err)
	}
	reading, release, done := sendGated(t, h, "/api/agent/heartbeat", bieldIP, enrolled(t, st, "bield"), beatWith("", ""))
	<-reading
	if rec := send(t, h, http.MethodDelete, "/api/devices/bield/agent", laptopIP, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE the hub's agent = %d %s, want 204", rec.Code, rec.Body)
	}
	close(release)
	if rec := <-done; rec.Code != http.StatusUnauthorized {
		t.Errorf("the heartbeat = %d %s, want 401", rec.Code, rec.Body)
	}
}

// GET /api/threads lists every machine's threads, and says why a machine
// with an agent doesn't report them. As with project names (#73), a viewer
// gets neither the titles, projects, tmux sessions nor processes, and can't
// search them.
func TestListThreads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := testStore(t)
		synctest.Wait()
		tn := testTailnet()
		status, _ := tn.Status(t.Context())
		for i, osName := range []string{"linux", "linux", "windows", "windows"} {
			status.Peers[i].OS = osName
		}
		tn.SetStatus(*status)
		opts := withStore(t, tn, st, api.Options{Threads: threads.NewStore()})
		h := api.New(opts)
		// The laptop reports; the phone's agent is too old; the server is on
		// Windows before 1.7.0; the tablet has the new Windows agent but isn't watched.
		for _, d := range []struct {
			name    string
			ip      netip.Addr
			version string
			watched bool
		}{
			{"laptop", laptopIP, agent.Version, true},
			{"phone", phoneIP, "1.5.1", true},
			{"server", serverIP, "1.6.0", true},
			{"tablet", tabletIP, agent.Version, false},
		} {
			secret := enrolled(t, st, d.name)
			if err := st.SetCoding(t.Context(), d.name, d.watched); err != nil {
				t.Fatal(err)
			}
			body := strings.Replace(laptopBeat, `"agentVersion":"`+agent.Version, `"agentVersion":"`+d.version, 1)
			if rec := sendBeat(t, h, d.ip, secret, body); rec.Code/100 != 2 {
				t.Fatalf("%s's heartbeat = %d %s", d.name, rec.Code, rec.Body)
			}
			if d.name != "laptop" {
				continue
			}
			now := time.Now().Unix()
			report := fmt.Sprintf(`{"v":1,"threads":[
				{"id":"0f3c2a91-7d1e","tool":"claude","state":"working","title":"Fix the build","project":"secret-client","startedAt":%d,"lastActivityAt":%d,"pid":4242,"tmux":"work:2"},
				{"id":"7b6e1c04-55aa","tool":"codex","state":"waiting","project":"api","lastActivityAt":%d},
				{"id":"c9d8e7f6-0011","tool":"opencode","state":"idle","lastActivityAt":%d}],"leftOut":0}`,
				now-600, now-60, now-30, now-300)
			if rec := sendAs(t, h, http.MethodPost, "/api/agent/threads", laptopIP, secret, report); rec.Code != http.StatusNoContent {
				t.Fatalf("report = %d %s, want 204", rec.Code, rec.Body)
			}
		}
		titles := func(l api.ThreadList) (out []string) {
			for _, th := range l.Threads {
				out = append(out, th.Title)
			}
			return out
		}
		list := func(from netip.Addr, query string) api.ThreadList {
			t.Helper()
			var l api.ThreadList
			get(t, h, "/api/threads"+query, from, &l)
			return l
		}

		admin := list(laptopIP, "")
		if got, want := titles(admin), []string{"api · 7b6e1c04", "Fix the build", "opencode · c9d8e7f6"}; !slices.Equal(got, want) {
			t.Errorf("an admin's titles = %q, want %q, the newest activity first", got, want)
		}
		if th := admin.Threads[1]; th.Project != "secret-client" || th.Tmux != "work:2" || th.PID != 4242 || th.DeviceID != "laptop" ||
			th.State != threads.Working || th.StartedAt == nil || th.Stale {
			t.Errorf("an admin's claude thread = %+v, want all of it", th)
		}
		if want := (api.ThreadCounts{Working: 1, Waiting: 1, Idle: 1, Machines: 1}); admin.Counts != want {
			t.Errorf("counts = %+v, want %+v", admin.Counts, want)
		}
		reasons := map[string]api.NoThreads{}
		for _, d := range admin.Devices {
			reasons[d.ID] = d.Reason
			if d.Reporting != (d.ID == "laptop") || d.Stale {
				t.Errorf("device %s reports = %v, stale = %v", d.ID, d.Reporting, d.Stale)
			}
		}
		if want := map[string]api.NoThreads{"laptop": "", "phone": api.NoThreadsAgentTooOld, "server": api.NoThreadsWindows, "tablet": api.NoThreadsWatchOff}; !maps.Equal(reasons, want) {
			t.Errorf("devices' reasons = %v, want %v", reasons, want)
		}
		// The machine Bield runs on has no agent here, so it's listed only
		// once its coding tools are watched, and with no reason.
		if err := st.SetCoding(t.Context(), store.HubID, true); err != nil {
			t.Fatal(err)
		}
		withHub := list(laptopIP, "")
		i := slices.IndexFunc(withHub.Devices, func(d api.ThreadDevice) bool { return d.ID == "bield" })
		if len(withHub.Devices) != len(admin.Devices)+1 || i < 0 || withHub.Devices[i].Reason != "" || withHub.Devices[i].Reporting || withHub.Devices[i].Stale {
			t.Errorf("devices with the hub watched = %+v, want the hub too, not reporting, with no reason", withHub.Devices)
		}
		if err := st.SetCoding(t.Context(), store.HubID, false); err != nil {
			t.Fatal(err)
		}

		rec := serve(h, newRequest(t, http.MethodGet, "/api/threads", phoneIP))
		for _, secret := range []string{"Fix the build", "secret-client", "work:2", "4242", `"api`} {
			if strings.Contains(rec.Body.String(), secret) {
				t.Errorf("a viewer's threads have %q in: %s", secret, rec.Body)
			}
		}
		viewer := list(phoneIP, "")
		if got, want := titles(viewer), []string{"codex · 7b6e1c04", "claude · 0f3c2a91", "opencode · c9d8e7f6"}; !slices.Equal(got, want) {
			t.Errorf("a viewer's titles = %q, want %q", got, want)
		}
		if viewer.Counts != admin.Counts || len(viewer.Devices) != len(admin.Devices) {
			t.Errorf("a viewer's counts and devices = %+v %+v, want an admin's", viewer.Counts, viewer.Devices)
		}
		if rec := serve(h, newRequest(t, http.MethodGet, "/api/threads", tabletIP)); rec.Code != http.StatusForbidden {
			t.Errorf("GET /api/threads for someone with no role = %d, want 403", rec.Code)
		}

		// An API token gets what its role gets, and an admin token made by
		// someone who is a viewer now gets a viewer's, even when q is aimed at
		// what a viewer isn't shown.
		for _, tt := range []struct {
			name      string
			role      store.Role
			by        string
			admin     bool
			wantBuild []string // GET /api/threads?q=build
		}{
			{"a viewer token", store.Viewer, alice, false, nil},
			{"an admin token", store.Admin, alice, true, []string{"Fix the build"}},
			{"an admin token made by a viewer", store.Admin, bob, false, nil},
		} {
			token := newToken(t, st, tt.name, tt.role, tt.by)
			for _, query := range []string{"", "?q=build", "?q=secret", "?q=work", "?q=4242"} {
				rec := withToken(t, h, http.MethodGet, "/api/threads"+query, serverIP, token, "")
				if rec.Code != http.StatusOK {
					t.Fatalf("%s: GET /api/threads%s = %d %s", tt.name, query, rec.Code, rec.Body)
				}
				if query != "" && !tt.admin && strings.Contains(rec.Body.String(), `"deviceId"`) {
					t.Errorf("%s: GET /api/threads%s found threads: %s", tt.name, query, rec.Body)
				}
				for _, secret := range []string{"Fix the build", "secret-client", "work:2", "4242"} {
					if got := strings.Contains(rec.Body.String(), secret); got != tt.admin && (query == "" || !tt.admin) {
						t.Errorf("%s: GET /api/threads%s has %q = %v, want %v: %s", tt.name, query, secret, got, tt.admin, rec.Body)
					}
				}
			}
			var l api.ThreadList
			if err := json.Unmarshal(withToken(t, h, http.MethodGet, "/api/threads?q=build", serverIP, token, "").Body.Bytes(), &l); err != nil {
				t.Fatal(err)
			}
			if got := titles(l); !slices.Equal(got, tt.wantBuild) {
				t.Errorf("%s: GET /api/threads?q=build = %q, want %q", tt.name, got, tt.wantBuild)
			}
		}

		for _, tt := range []struct {
			from  netip.Addr
			query string
			want  []string
		}{
			{laptopIP, "?state=waiting", []string{"api · 7b6e1c04"}},
			{laptopIP, "?tool=claude", []string{"Fix the build"}},
			{laptopIP, "?device=phone", nil},
			{laptopIP, "?device=laptop&state=idle", []string{"opencode · c9d8e7f6"}},
			{laptopIP, "?q=BUILD", []string{"Fix the build"}},
			{laptopIP, "?q=secret", []string{"Fix the build"}},
			{phoneIP, "?q=build", nil},
			{phoneIP, "?q=secret", nil},
			{phoneIP, "?q=0f3c", []string{"claude · 0f3c2a91"}},
		} {
			if got := titles(list(tt.from, tt.query)); !slices.Equal(got, tt.want) {
				t.Errorf("GET /api/threads%s = %q, want %q", tt.query, got, tt.want)
			}
		}
		if rec := serve(h, newRequest(t, http.MethodGet, "/api/threads?state=thinking", laptopIP)); rec.Code != http.StatusBadRequest {
			t.Errorf("an unknown state = %d, want 400", rec.Code)
		}

		time.Sleep(agents.StaleAfter + time.Second)
		stale := list(laptopIP, "")
		if len(stale.Threads) != 3 || !stale.Threads[0].Stale || stale.Counts != (api.ThreadCounts{}) {
			t.Errorf("once the agent is stale, threads = %+v, counts = %+v, want 3 stale and none counted", stale.Threads, stale.Counts)
		}
		for _, d := range stale.Devices {
			if d.ID == "laptop" && (d.Reporting || !d.Stale || d.Reason != "") {
				t.Errorf("a stale laptop = %+v, want stale, not reporting, with no reason", d)
			}
		}
		time.Sleep(threads.DropAfter)
		if l := list(laptopIP, ""); len(l.Threads) != 0 {
			t.Errorf("threads an hour after the agent went stale = %+v, want none", l.Threads)
		}
	})
}
