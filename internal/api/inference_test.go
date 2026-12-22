package api_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/manasseh-fikadu/bield/internal/agents"
	"github.com/manasseh-fikadu/bield/internal/api"
	"github.com/manasseh-fikadu/bield/internal/hostmetrics"
	"github.com/manasseh-fikadu/bield/internal/inference"
	"github.com/manasseh-fikadu/bield/internal/settings"
	"github.com/manasseh-fikadu/bield/internal/store"
	"github.com/manasseh-fikadu/bield/internal/threads"
)

// offAnswer is what an agent hears of model runners while finding them is
// off, which is all a heartbeat's answer has while coding tools aren't
// watched either.
const offAnswer = `{"inference":{"enabled":false}}`

const runnersReport = `{"v":1,"runners":[{"port":11434,"bind":"loopback","kind":"ollama","status":"up",
	"models":[{"id":"llama3.2:3b","state":"loaded","type":"text"}]}],"leftOut":0}`

func runnersHash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// beatFinding returns laptopBeat with an "inference" field.
func beatFinding(hash string) string {
	return strings.TrimSuffix(laptopBeat, "}") + `,"inference":{"v":1,"hash":"` + hash + `"}}`
}

// findRunners turns finding model runners on or off.
func findRunners(t *testing.T, opts api.Options, on bool) {
	t.Helper()
	if _, _, err := opts.Settings.Update(t.Context(), func(s *settings.Settings) error {
		s.Inference.Find = on
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// While finding runners is off, which it is until an admin turns it on, an
// agent hears only that, and its report is refused. While it's on, the hub
// asks for a report when it has none, or not the one the heartbeat's hash
// says, as after a restart. Turning it off drops every machine's runners.
func TestInference(t *testing.T) {
	t.Parallel()
	st := testStore(t)
	opts := withStore(t, testTailnet(), st, api.Options{Inference: inference.NewStore()})
	h := api.New(opts)
	secret := enrolled(t, st, "laptop")
	beat := func(h http.Handler, body, want string) {
		t.Helper()
		if rec := sendBeat(t, h, laptopIP, secret, body); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
			t.Fatalf("heartbeat = %d %s, want 200 %s", rec.Code, rec.Body, want)
		}
	}
	report := func(body string, want int, wantBody string) {
		t.Helper()
		rec := sendAs(t, h, http.MethodPost, "/api/agent/inference", laptopIP, secret, body)
		if rec.Code != want || !strings.Contains(rec.Body.String(), wantBody) {
			t.Fatalf("report = %d %s, want %d with %s", rec.Code, rec.Body, want, wantBody)
		}
	}
	hash := runnersHash(runnersReport)

	beat(h, laptopBeat, offAnswer)
	beat(h, beatFinding(hash), offAnswer)
	report(runnersReport, http.StatusConflict, `"inference":{"enabled":false}`)
	if _, ok := opts.Inference.Device("laptop", time.Now()); ok {
		t.Fatal("Bield kept runners while finding them is off")
	}

	findRunners(t, opts, true)
	// An agent that doesn't look yet hears that it should.
	beat(h, laptopBeat, `{"inference":{"enabled":true}}`)
	beat(h, beatFinding(""), `{"inference":{"enabled":true,"report":true}}`)
	report(runnersReport, http.StatusOK, `{"inference":{"enabled":true}}`)
	beat(h, beatFinding(hash), `{"inference":{"enabled":true}}`)
	v, ok := opts.Inference.Device("laptop", time.Now())
	if !ok || len(v.Runners) != 1 || v.Runners[0].Kind != "ollama" || len(v.Runners[0].Models) != 1 || v.Runners[0].Models[0].ID != "llama3.2:3b" {
		t.Fatalf("runners = %+v, want the report's Ollama", v)
	}

	// A bad report is refused whole, and says why.
	report(strings.Replace(runnersReport, "11434", "0", 1), http.StatusBadRequest, `"error":"runner 0: port 0 isn't 1-65535","inference":{"enabled":true}`)
	report(`{"v":2,"runners":[]}`, http.StatusBadRequest, "update the agent")
	big := strings.Replace(runnersReport, `"leftOut":0`, `"leftOut":0,"pad":"`+strings.Repeat("x", inference.MaxReport)+`"`, 1)
	report(big, http.StatusBadRequest, "too large")
	if v, _ := opts.Inference.Device("laptop", time.Now()); len(v.Runners) != 1 || v.Runners[0].Port != 11434 {
		t.Errorf("runners = %+v, want the report before the refused ones", v.Runners)
	}

	if err := st.SetCoding(t.Context(), "laptop", true); err != nil {
		t.Fatal(err)
	}
	beat(h, beatFinding(hash), `{"coding":{"enabled":true},"inference":{"enabled":true}}`)

	// A restarted hub has no report, and asks for one.
	beat(api.New(withStore(t, testTailnet(), st, api.Options{Inference: inference.NewStore()})), beatFinding(hash),
		`{"coding":{"enabled":true},"inference":{"enabled":true,"report":true}}`)

	if err := opts.Inference.Report("server", []byte(runnersReport), time.Now()); err != nil {
		t.Fatal(err)
	}
	findRunners(t, opts, false)
	beat(h, beatFinding(hash), `{"coding":{"enabled":true},"inference":{"enabled":false}}`)
	for _, d := range []string{"laptop", "server"} {
		if _, ok := opts.Inference.Device(d, time.Now()); ok {
			t.Errorf("Bield kept %s's runners after finding them was turned off", d)
		}
	}
}

// The machine Bield runs on can have an agent while finding runners is on,
// though Bield measures it itself. Unless its coding tools are watched too,
// the agent hears nothing of them. With both off, it's turned away.
func TestInference_hub(t *testing.T) {
	t.Parallel()
	st := testStore(t)
	opts := withStore(t, testTailnet(), st, api.Options{Inference: inference.NewStore(), Threads: threads.NewStore()})
	opts.Feed = api.NewFeed(api.FeedOptions{
		Tailnet: opts.Snapshot, Store: st, Agents: opts.Agents,
		Host: func() hostmetrics.Reading { return hostmetrics.Reading{} },
	})
	h := api.New(opts)
	enroll := func() *httptest.ResponseRecorder {
		t.Helper()
		return sendAs(t, h, http.MethodPost, "/api/agent/enroll", bieldIP, newCode(t, st, time.Now()), "")
	}
	if rec := enroll(); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "finding model runners") {
		t.Fatalf("enrolling with finding off = %d %s, want 409 that says what to turn on", rec.Code, rec.Body)
	}
	findRunners(t, opts, true)
	rec := enroll()
	var got api.AgentSecret
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || got.Secret == "" {
		t.Fatalf("enrolling with finding on = %d %s, want a secret", rec.Code, rec.Body)
	}
	secret := got.Secret

	if rec := sendBeat(t, h, bieldIP, secret, beatFinding("")); rec.Code != http.StatusOK ||
		strings.TrimSpace(rec.Body.String()) != `{"inference":{"enabled":true,"report":true}}` {
		t.Fatalf("heartbeat = %d %s, want 200 that asks for a report and leaves coding out", rec.Code, rec.Body)
	}
	if rec := sendBeat(t, h, bieldIP, secret, beatWith("", "")); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "threads") {
		t.Errorf("heartbeat with threads = %d %s, want 200 that ignores them", rec.Code, rec.Body)
	}
	if rec := sendAs(t, h, http.MethodPost, "/api/agent/inference", bieldIP, secret, runnersReport); rec.Code != http.StatusOK ||
		strings.TrimSpace(rec.Body.String()) != `{"inference":{"enabled":true}}` {
		t.Fatalf("report = %d %s, want 200 and enabled", rec.Code, rec.Body)
	}
	if _, ok := opts.Inference.Device(store.HubID, time.Now()); !ok {
		t.Error("Bield didn't keep the runners of its own machine")
	}
	if reports := opts.Agents.Reports(); len(reports) != 0 {
		t.Errorf("Bield kept a report of its own machine from an agent: %v", reports)
	}

	// With coding on, the hub takes its agent's heartbeats, and they ask
	// for a report as anyone else's do.
	if err := st.SetCoding(t.Context(), store.HubID, true); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ beat, want string }{
		{beatFinding(""), `{"coding":{"enabled":true},"inference":{"enabled":true,"report":true}}`},
		{beatFinding("0123"), `{"coding":{"enabled":true},"inference":{"enabled":true,"report":true}}`},
		{beatFinding(runnersHash(runnersReport)), `{"coding":{"enabled":true},"inference":{"enabled":true}}`},
	} {
		if rec := sendBeat(t, h, bieldIP, secret, tt.beat); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != tt.want {
			t.Errorf("heartbeat %s = %d %s, want 200 %s", tt.beat, rec.Code, rec.Body, tt.want)
		}
	}
	if err := st.SetCoding(t.Context(), store.HubID, false); err != nil {
		t.Fatal(err)
	}

	findRunners(t, opts, false)
	if rec := sendAs(t, h, http.MethodPost, "/api/agent/inference", bieldIP, secret, runnersReport); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), `"inference":{"enabled":false}`) {
		t.Fatalf("report with finding off = %d %s, want 409 and not enabled", rec.Code, rec.Body)
	}
	if rec := sendBeat(t, h, bieldIP, secret, beatFinding("")); rec.Code != http.StatusConflict {
		t.Errorf("heartbeat with finding off = %d %s, want 409", rec.Code, rec.Body)
	}
}

// Revoking an agent drops its runners, and a report that was on its way when
// it was revoked leaves none.
func TestInference_revoked(t *testing.T) {
	t.Parallel()
	st := testStore(t)
	opts := withStore(t, testTailnet(), st, api.Options{Inference: inference.NewStore()})
	h := api.New(opts)
	findRunners(t, opts, true)
	secret := enrolled(t, st, "laptop")
	if rec := sendAs(t, h, http.MethodPost, "/api/agent/inference", laptopIP, secret, runnersReport); rec.Code != http.StatusOK {
		t.Fatalf("report = %d %s, want 200", rec.Code, rec.Body)
	}
	reading, release, done := sendGated(t, h, "/api/agent/inference", laptopIP, secret, runnersReport)
	<-reading
	if rec := send(t, h, http.MethodDelete, "/api/devices/laptop/agent", laptopIP, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body)
	}
	close(release)
	if rec := <-done; rec.Code != http.StatusUnauthorized {
		t.Errorf("the report on its way = %d %s, want 401", rec.Code, rec.Body)
	}
	if _, ok := opts.Inference.Device("laptop", time.Now()); ok {
		t.Error("Bield kept the runners of a revoked agent")
	}
}

// GET /api/inference tells viewers too where Bield's /v1 is: at the public
// URL if an admin set one, which they can't read in the settings, else where
// Bield listens, whether finding runners is on or not.
func TestInference_baseURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		appURL    string
		publicURL string
		want      string
	}{
		{"the host asked", "", "", "http://" + bieldHost + "/v1"},
		{"where Bield listens", "https://" + bieldHost + "/", "", "https://" + bieldHost + "/v1"},
		{"the public URL", "https://" + bieldHost, "https://bield.example.com", "https://bield.example.com/v1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			opts := withStore(t, testTailnet(), testStore(t), api.Options{AppURL: tt.appURL, Inference: inference.NewStore()})
			h := api.New(opts)
			if tt.publicURL != "" {
				patchSettings(t, h, `{"general": {"publicUrl": "`+tt.publicURL+`"}}`)
			}
			for _, on := range []bool{false, true} {
				findRunners(t, opts, on)
				var l api.InferenceList
				get(t, h, "/api/inference", phoneIP, &l)
				if l.BaseURL != tt.want {
					t.Errorf("a viewer's base URL with finding on %v = %q, want %q", on, l.BaseURL, tt.want)
				}
			}
		})
	}
}

// GET /api/inference lists every machine's runners, named by kind and port,
// and says how Bield serves each. Only admins get where they listen and what
// runs them, as the plan's privacy split says, whoever or whatever asks.
func TestListInference(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := testStore(t)
		synctest.Wait()
		tn := testTailnet()
		status, _ := tn.Status(t.Context())
		status.Peers[0].OS = "linux"
		status.Peers[2].HostName = "Server"
		tn.SetStatus(*status)
		opts := withStore(t, tn, st, api.Options{Inference: inference.NewStore()})
		h := api.New(opts)
		list := func(from netip.Addr, query string) (l api.InferenceList) {
			t.Helper()
			get(t, h, "/api/inference"+query, from, &l)
			return l
		}
		if l := list(phoneIP, ""); l.Find || l.Runners == nil || len(l.Runners) != 0 {
			t.Fatalf("runners with finding off = %+v, want none", l)
		}
		// Turning finding on in the settings tells agents on their next
		// heartbeat.
		secret := enrolled(t, st, "laptop")
		patchSettings(t, h, `{"inference": {"find": true}}`)
		if rec := sendBeat(t, h, laptopIP, secret, laptopBeat); strings.TrimSpace(rec.Body.String()) != `{"inference":{"enabled":true}}` {
			t.Fatalf("heartbeat after turning finding on = %d %s", rec.Code, rec.Body)
		}
		// Bield logs in to the laptop and its own machine over SSH.
		for _, id := range []string{"laptop", "bield"} {
			if _, err := opts.SSH.SetUp(t.Context(), id, "alice", 22, alice); err != nil {
				t.Fatal(err)
			}
		}
		const (
			ollama = `{"port":%d,"bind":"loopback","kind":"ollama","status":"up","pid":4242,"process":"ollama","unit":"ollama.service","unitUser":"alice",
				"container":"ollama-box","models":[{"id":"llama3.2:3b","state":"loaded","type":"text","ctx":8192,"size":2000000000,"quant":"Q4_K_M"}]}`
			other = `{"port":%d,"bind":"%s","kind":"%s","status":"%s","models":[]}`
		)
		report := func(key string, leftOut int, runners ...string) {
			t.Helper()
			body := fmt.Sprintf(`{"v":1,"runners":[%s],"leftOut":%d}`, strings.Join(runners, ","), leftOut)
			if err := opts.Inference.Report(key, []byte(body), time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		lmStudio := fmt.Sprintf(other, 1234, "all", "lmstudio", "up")
		laptop := []string{fmt.Sprintf(ollama, 11500), fmt.Sprintf(ollama, 11434), fmt.Sprintf(other, 8080, "all", "llama-server", "up"),
			fmt.Sprintf(other, 8000, "all", "vllm", "needs-key")}
		server := []string{fmt.Sprintf(other, 11434, "loopback", "ollama", "up"), fmt.Sprintf(other, 8080, "all", "llama-server", "up"),
			fmt.Sprintf(other, 3000, "all", "tgi", "stopped"), fmt.Sprintf(other, 5000, "all", "openai", "error")}
		report("laptop", 0, append(laptop, lmStudio)...)
		report("laptop", 3, laptop...)
		report("server", 0, server...)
		report(store.HubID, 0, fmt.Sprintf(other, 11434, "loopback", "ollama", "up"))
		// Bield sent the laptop's model 5 requests, and one failed.
		opts.Inference.Count("laptop", 11434, "llama3.2:3b", 5, 1, time.Now())

		describe := func(l api.InferenceList) (out []string) {
			for _, r := range l.Runners {
				out = append(out, fmt.Sprintf("%s %s: %s %s %s %d", r.DeviceName, r.Name, r.Status, r.Served, r.ServedReason, r.Port))
			}
			return out
		}
		admin := list(laptopIP, "")
		// Machines go by name whatever its case. On the machine Bield runs on,
		// it serves a runner itself, though it can log in over SSH, and on a
		// machine it logs in to, over SSH, though the runner listens on every
		// address.
		want := []string{
			"bield Ollama: up local  11434",
			"laptop llama.cpp: up ssh  8080",
			"laptop LM Studio: gone no it isn't running 1234",
			"laptop Ollama: up ssh  11434",
			"laptop Ollama 2: up ssh  11500",
			"laptop vLLM: needs-key no it needs its own key 8000",
			"Server llama.cpp: up tailnet  8080",
			"Server Ollama: up no set up SSH for this machine 11434",
			"Server OpenAI-compatible: error no it answers with an error 5000",
			"Server TGI: stopped no it isn't running 3000",
		}
		if got := describe(admin); !slices.Equal(got, want) || !admin.Find {
			t.Errorf("an admin's runners =\n%q\nwant\n%q", got, want)
		}
		reasons := []string{"set up SSH for this machine", "it needs its own key", "it isn't running", "it answers with an error",
			"Bield's SSH login to this machine is failing"}
		for _, r := range admin.Runners {
			if r.Served == api.InferenceServedNo != slices.Contains(reasons, r.ServedReason) || r.Served != api.InferenceServedNo && r.ServedReason != "" {
				t.Errorf("%s %s is served %q, for %q", r.DeviceName, r.Name, r.Served, r.ServedReason)
			}
		}
		if want := []api.InferenceLeftOut{{Device: "laptop", Count: 3}}; !slices.Equal(admin.LeftOut, want) {
			t.Errorf("machines that left runners out = %+v, want %+v", admin.LeftOut, want)
		}
		r := admin.Runners[3]
		if r.Device != "laptop" || r.Bind != "loopback" || r.PID != 4242 || r.Process != "ollama" || r.Unit != "ollama.service" || r.UnitUser != "alice" ||
			r.Container != "ollama-box" || r.Stale || r.LastSeenAt.IsZero() || r.LastEvent.Text != "found" || len(r.Models) != 1 ||
			r.Models[0] != (api.InferenceModel{ID: "llama3.2:3b", State: "loaded", Type: "text", Ctx: 8192, Size: 2e9, Quant: "Q4_K_M", Requests1h: 5, Errors1h: 1}) {
			t.Errorf("an admin's laptop Ollama = %+v, want all of it", r)
		}
		if g := admin.Runners[2]; g.LastEvent.Text != "went away" || g.LastEvent.At.IsZero() || g.Models == nil || len(g.Models) != 0 {
			t.Errorf("the gone LM Studio = %+v, want it to have gone away with no models", g)
		}

		// A viewer, a viewer token and an admin token made by someone who is
		// a viewer now get the same runners, in the same order, without the
		// admin-only fields. An admin token gets them.
		secrets := []string{`"port"`, `"bind"`, `"pid"`, `"process"`, `"unit"`, `"unitUser"`, `"container"`, "ollama.service", "ollama-box", "4242", "11434"}
		viewerWant := make([]string, len(want))
		for i, w := range want {
			viewerWant[i] = w[:strings.LastIndexByte(w, ' ')] + " 0"
		}
		for _, tt := range []struct {
			name  string
			do    func(query string) *httptest.ResponseRecorder
			admin bool
		}{
			{"a viewer", func(q string) *httptest.ResponseRecorder {
				return serve(h, newRequest(t, http.MethodGet, "/api/inference"+q, phoneIP))
			}, false},
			{"an admin", func(q string) *httptest.ResponseRecorder {
				return serve(h, newRequest(t, http.MethodGet, "/api/inference"+q, laptopIP))
			}, true},
			{"a viewer token", tokenGet(t, h, newToken(t, st, "v", store.Viewer, alice)), false},
			{"an admin token", tokenGet(t, h, newToken(t, st, "a", store.Admin, alice)), true},
			{"an admin token made by a viewer", tokenGet(t, h, newToken(t, st, "b", store.Admin, bob)), false},
		} {
			for _, query := range []string{"", "?device=laptop"} {
				rec := tt.do(query)
				var l api.InferenceList
				if err := json.Unmarshal(rec.Body.Bytes(), &l); rec.Code != http.StatusOK || err != nil {
					t.Fatalf("%s: GET /api/inference%s = %d %s", tt.name, query, rec.Code, rec.Body)
				}
				for _, s := range secrets {
					if strings.Contains(rec.Body.String(), s) != tt.admin {
						t.Errorf("%s: GET /api/inference%s has %s = %v, want %v", tt.name, query, s, !tt.admin, tt.admin)
					}
				}
				wantHere := map[bool][]string{true: want, false: viewerWant}[tt.admin]
				if query != "" {
					wantHere = wantHere[1:6]
				}
				if want := []api.InferenceLeftOut{{Device: "laptop", Count: 3}}; !slices.Equal(l.LeftOut, want) {
					t.Errorf("%s: GET /api/inference%s left out %+v, want %+v", tt.name, query, l.LeftOut, want)
				}
				if got := describe(l); !slices.Equal(got, wantHere) {
					t.Errorf("%s: GET /api/inference%s =\n%q\nwant\n%q", tt.name, query, got, wantHere)
				}
			}
		}
		if rec := serve(h, newRequest(t, http.MethodGet, "/api/inference", tabletIP)); rec.Code != http.StatusForbidden {
			t.Errorf("GET /api/inference for someone with no role = %d, want 403", rec.Code)
		}

		// A runner back on its port takes its old place, with what it serves.
		laptopRunners := func() []string {
			t.Helper()
			return describe(list(laptopIP, "?device=laptop"))
		}
		report("laptop", 0, append(laptop, lmStudio)...)
		back := slices.Clone(want[1:6])
		back[1] = "laptop LM Studio: up ssh  1234"
		if got := laptopRunners(); !slices.Equal(got, back) {
			t.Errorf("the laptop's runners once LM Studio is back =\n%q\nwant\n%q", got, back)
		}
		if l := list(laptopIP, ""); len(l.LeftOut) != 0 {
			t.Errorf("machines that left runners out once none did = %+v, want none", l.LeftOut)
		}
		// One that went away stays an hour, while the agent goes on
		// reporting, and is dropped after.
		report("laptop", 0, laptop...)
		time.Sleep(inference.DropAfter / 2)
		report("laptop", 0, laptop...)
		report("server", 0, server...)
		if got := laptopRunners(); !slices.Equal(got, want[1:6]) {
			t.Errorf("the laptop's runners half an hour after LM Studio went away =\n%q\nwant\n%q", got, want[1:6])
		}
		time.Sleep(inference.DropAfter/2 + time.Second)
		if got, want := laptopRunners(), slices.Delete(slices.Clone(want[1:6]), 1, 2); !slices.Equal(got, want) {
			t.Errorf("the laptop's runners an hour after LM Studio went away =\n%q\nwant\n%q", got, want)
		}

		// The runners go stale with the agent, and are dropped an hour later.
		time.Sleep(agents.StaleAfter + time.Second)
		if l := list(laptopIP, "?device=server"); len(l.Runners) != 4 || !l.Runners[0].Stale {
			t.Errorf("once the agent is stale, runners = %+v, want 4 stale", l.Runners)
		}
		time.Sleep(inference.DropAfter)
		if l := list(laptopIP, ""); len(l.Runners) != 0 {
			t.Errorf("runners an hour after the agent went stale = %+v, want none", l.Runners)
		}

		// Turning finding off drops them all, and is in the activity log.
		report("laptop", 0, fmt.Sprintf(ollama, 11434))
		patchSettings(t, h, `{"inference": {"find": false}}`)
		if l := list(laptopIP, ""); l.Find || len(l.Runners) != 0 {
			t.Errorf("runners after turning finding off = %+v, want none", l)
		}
		var events api.EventList
		get(t, h, "/api/events?limit=10", laptopIP, &events)
		var got []string
		for _, e := range events.Events {
			if e.Kind == api.EventKindSettings {
				got = append(got, e.Message)
			}
		}
		if want := []string{"Turned finding local model runners off", "Turned finding local model runners on"}; !slices.Equal(got, want) {
			t.Errorf("settings events = %q, want %q", got, want)
		}
	})
}

// tokenGet returns a function that GETs /api/inference with an API token.
func tokenGet(t *testing.T, h http.Handler, token string) func(string) *httptest.ResponseRecorder {
	t.Helper()
	return func(query string) *httptest.ResponseRecorder {
		return withToken(t, h, http.MethodGet, "/api/inference"+query, serverIP, token, "")
	}
}

// A report pokes the feed, so the page, which reads the runners again on each
// snapshot, has them at once.
func TestInference_live(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := testStore(t)
		synctest.Wait()
		tn := testTailnet()
		opts := withStore(t, tn, st, api.Options{Inference: inference.NewStore()})
		go opts.Feed.Run(t.Context())
		h := api.New(opts)
		findRunners(t, opts, true)
		secret := enrolled(t, st, "laptop")
		events := openStream(t, tn, h, laptopIP, true)
		synctest.Wait()
		nextSnapshot(t, events)

		if rec := sendAs(t, h, http.MethodPost, "/api/agent/inference", laptopIP, secret, runnersReport); rec.Code != http.StatusOK {
			t.Fatalf("report = %d %s", rec.Code, rec.Body)
		}
		time.Sleep(api.FeedGap)
		synctest.Wait()
		nextSnapshot(t, events)
	})
}
