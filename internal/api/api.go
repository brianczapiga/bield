// Package api serves Bield's HTTP API and its web UI.
package api

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"time"

	"github.com/manasseh-fikadu/bield/internal/agents"
	"github.com/manasseh-fikadu/bield/internal/alerts"
	"github.com/manasseh-fikadu/bield/internal/checks"
	"github.com/manasseh-fikadu/bield/internal/control"
	"github.com/manasseh-fikadu/bield/internal/desktop"
	"github.com/manasseh-fikadu/bield/internal/docker"
	"github.com/manasseh-fikadu/bield/internal/editor"
	"github.com/manasseh-fikadu/bield/internal/files"
	"github.com/manasseh-fikadu/bield/internal/inference"
	"github.com/manasseh-fikadu/bield/internal/notify"
	"github.com/manasseh-fikadu/bield/internal/pricing"
	"github.com/manasseh-fikadu/bield/internal/settings"
	"github.com/manasseh-fikadu/bield/internal/ssh"
	"github.com/manasseh-fikadu/bield/internal/store"
	"github.com/manasseh-fikadu/bield/internal/systemd"
	"github.com/manasseh-fikadu/bield/internal/tailnet"
	"github.com/manasseh-fikadu/bield/internal/threads"
	"github.com/manasseh-fikadu/bield/internal/usage"
)

// maxBody is the largest request body the API reads.
const maxBody = 1 << 20

// Options configures the handler returned by New.
type Options struct {
	// AuthMode defaults to tailscale. Both and oidc require OIDC and OIDCPublicURL.
	AuthMode           string
	OIDC               OIDCProvider
	OIDCPublicURL      string
	OIDCTrustedProxies []netip.Addr
	// HTTPListener means Bield also serves the dashboard through a reverse proxy.
	HTTPListener bool
	// Version is reported by GET /api/health.
	Version string
	// UI holds the built web app. If it's nil, UI routes explain how to build it.
	UI fs.FS
	// DevUI, if set, is a Vite dev server that UI routes are proxied to
	// instead of serving UI.
	DevUI *url.URL
	// Metrics handles independently authenticated scrapes on the shared listener.
	Metrics http.Handler
	// ExternalMetrics allows the same scrape policy on the extra HTTP listener.
	ExternalMetrics bool
	// WhoIs asks Tailscale who is at a connection's remote address. Required.
	WhoIs func(ctx context.Context, remoteAddr string) (*tailnet.Identity, error)
	// Snapshot returns what Bield last learned about the tailnet, including
	// its own node. It's reported by GET /api/debug/tailnet. Required.
	Snapshot func() tailnet.Snapshot
	// Feed builds the snapshots GET /api/stream sends. Required.
	Feed *Feed
	// Store holds who has a role in Bield. Required.
	Store *store.Store
	// Agents keeps what agents report in their heartbeats. Required.
	Agents *agents.Registry
	// Usage keeps what uses each device's CPU and memory. Required.
	Usage *usage.Recorder
	// Threads keeps the live threads of each device's coding tools, in
	// memory. Nil is a new one.
	Threads *threads.Store
	// Inference keeps the model runners on each device, in memory. Nil is a
	// new one.
	Inference *inference.Store
	// Checks runs the checks. Required.
	Checks *checks.Runner
	// Alerts keeps the open alerts. Required.
	Alerts *alerts.Engine
	// SSH logs in to the tailnet's machines, for terminals. Required.
	SSH *ssh.Manager
	// Dial connects to an address on the tailnet, for /v1's requests to
	// runners that Bield reaches at their machine's tailnet address. Without
	// it, Bield can't reach those.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Docker finds the Docker of each machine. Required.
	Docker *docker.Fleet
	// Settings holds what admins changed in the settings. Required.
	Settings *settings.Cache
	// Prices says what the models that coding tools use cost, which the coding
	// pages work dollars out from. Nil is the Feed's.
	Prices *pricing.Table
	// Notify sends the notifications. Required.
	Notify *notify.Dispatcher
	// Systemd watches the units on Bield's machine. It's nil if Bield can't
	// ask systemd there.
	Systemd *systemd.Collector
	// Editors installs and runs VS Code on devices. Without it, the editor
	// routes say Bield has none.
	Editors *editor.Manager
	// Desktops opens the desktops of devices. Without it, the desktop routes
	// say Bield has none.
	Desktops *desktop.Manager
	// Guacd opens the desktops of Windows machines. Without it, they say
	// Bield needs guacd.
	Guacd *desktop.Guacd
	// Tailscale is how Bield joined the tailnet, which the settings show.
	Tailscale TailscaleMode
	// MaxUpload is the most bytes one uploaded file may have, or 0 for the
	// default of 10 GiB. It's there so a runaway upload can't fill a machine's
	// disk, not to tell people what to put on it.
	MaxUpload int64
	// Demo says the tailnet is made up. Bield then answers to any host name,
	// since there's no tailnet address to hold it to, and refuses what needs a
	// real machine: terminals, files, changes to Docker, SSH access and who
	// has a role (see demoRefused).
	Demo bool
	// AppURL is where the app is on the tailnet, such as
	// https://bield.example.ts.net, which the agent sends its heartbeats to.
	// If it's empty, it's worked out from each request.
	AppURL string
	// Stopping is closed when the server starts to shut down, which ends
	// responses that would otherwise never finish, such as GET /api/stream.
	// If it's nil, they end only when the client goes away.
	Stopping <-chan struct{}
	// Logger receives errors that can't be reported to the client. Nil discards them.
	Logger *slog.Logger
}

// New returns the hub's HTTP handler. The guard checks each request before
// applying the route's access rules. It panics if opts lacks a required field.
func New(opts Options) http.Handler {
	h := newHandler(opts)
	rt := newRouter(h)
	h.routes(rt)
	if opts.Editors != nil && !opts.Demo {
		opts.Editors.Handle(h.editorPort)
		if opts.Stopping != nil {
			go h.watchEditors(opts.Stopping)
		}
	}
	return securityHeaders(h.guard(rt.mux))
}

func newHandler(opts Options) *handler {
	switch opts.AuthMode {
	case "", "tailscale":
	case "oidc", "both":
		if opts.OIDC == nil || opts.OIDCPublicURL == "" {
			panic("api.New: OIDC settings are required")
		}
	default:
		panic("api.New: unknown AuthMode")
	}
	if opts.WhoIs == nil || opts.Snapshot == nil || opts.Feed == nil || opts.Store == nil || opts.Agents == nil ||
		opts.Usage == nil || opts.Checks == nil || opts.Alerts == nil || opts.SSH == nil || opts.Docker == nil ||
		opts.Settings == nil || opts.Notify == nil {
		panic("api.New: Options.WhoIs, Snapshot, Feed, Store, Agents, Usage, Checks, Alerts, SSH, Docker, Settings and Notify are required")
	}
	if opts.Prices == nil {
		// The same list as the budgets' alerts, so the pages show their numbers.
		opts.Prices = opts.Feed.opts.Prices
	}
	if opts.Threads == nil {
		opts.Threads = threads.NewStore()
	}
	if opts.Inference == nil {
		opts.Inference = inference.NewStore()
	}
	h := &handler{opts: opts, log: opts.Logger, limits: newLimits(), forwardIdle: forwardIdle, forwardRead: forwardRead}
	h.runners = h.newRunnerTransport()
	h.editorSessions.log = h.logEditorSession
	if h.log == nil {
		h.log = slog.New(slog.DiscardHandler)
	}
	if opts.Stopping != nil {
		// Uploads wait for a quiet moment to write their line.
		go func() {
			<-opts.Stopping
			h.audit.flushAll(h)
		}()
	}
	return h
}

// routes registers every route with the level a caller needs to use it:
// anyone, viewers or admins. A route that reads says which. A route that
// changes something is always for admins.
func (h *handler) routes(rt *router) {
	if h.oidcEnabled() {
		h.authRoutes(rt.mux)
	}
	rt.read("GET /api/health", anyone, h.health)
	rt.read("GET /api/me", anyone, h.me)
	rt.read("GET /api/stream", viewers, h.stream)
	rt.read("GET /api/snapshot", viewers, h.snapshot)

	rt.read("GET /api/devices/{id}/history", viewers, h.deviceHistory)
	rt.read("GET /api/devices/{id}/usage", viewers, h.deviceUsage)
	rt.read("GET /api/devices/{id}/usage/history", viewers, h.usageHistory)
	// Stopping what runs on a device goes over SSH, as Bield has no rights of
	// its own on any machine, and the activity log keeps it.
	rt.write("POST /api/devices/{id}/services/stop", h.serviceAction(control.Stop, "Stopped"))
	rt.write("POST /api/devices/{id}/services/restart", h.serviceAction(control.Restart, "Restarted"))
	rt.write("POST /api/devices/{id}/processes/{pid}/stop", h.stopProcess)
	// The file systems are for everyone, as Docker's overview is, and the
	// folders in them for admins, as Files are. Both go over SSH.
	rt.read("GET /api/devices/{id}/disk", viewers, h.deviceDisk)
	rt.read("GET /api/devices/{id}/disk/usage", admins, h.diskUsage)
	rt.write("PUT /api/devices/{id}/settings", h.setDeviceSettings)
	rt.read("GET /api/devices/{id}/coding", viewers, h.deviceCoding)
	rt.write("PUT /api/devices/{id}/coding", h.setDeviceCoding)
	rt.read("GET /api/coding", viewers, h.fleetCoding)
	rt.write("POST /api/coding/watch", h.watchAllCoding)
	// The live threads of the coding tools, whose titles, projects, tmux
	// sessions and processes are for admins, as project names are.
	rt.read("GET /api/threads", viewers, h.listThreads)
	// The model runners on each machine, whose ports, processes, units and
	// containers are for admins.
	rt.read("GET /api/inference", viewers, h.listInference)
	rt.write("POST /api/threads/{device}/{id}/stop", h.stopThread)
	rt.write("DELETE /api/devices/{id}/agent", h.revokeAgent)
	rt.write("POST /api/devices/{id}/agent/install", h.installAgent)
	rt.write("POST /api/devices/{id}/agent/uninstall", h.uninstallAgent)

	rt.read("GET /api/devices/{id}/ssh", admins, h.sshSetup)
	rt.write("PUT /api/devices/{id}/ssh", h.setSSH)
	rt.write("DELETE /api/devices/{id}/ssh", h.removeSSH)
	rt.write("POST /api/devices/{id}/ssh/check", h.checkSSH)
	rt.write("POST /api/devices/{id}/ssh/authorize", h.authorizeSSH)
	rt.write("PUT /api/devices/{id}/ssh/host-key", h.trustHostKey)
	rt.write("DELETE /api/devices/{id}/ssh/host-key", h.resetHostKey)
	// A WebSocket, which guard only lets in from Bield's own pages.
	// Not with an API token: a token isn't a person at a keyboard.
	rt.forAdminsInPerson("GET /api/devices/{id}/terminal", h.terminal)
	rt.forAdminsInPerson("GET /api/devices/{id}/terminal/sessions", h.terminalSessions)
	rt.forAdminsInPerson("DELETE /api/devices/{id}/terminal/sessions/{name}", h.killSession)

	// A file's content is served from Bield's own origin, so the raw route
	// sandboxes it. All of these are for admins, who can open shells already.
	// VS Code is for admins, since it runs commands as a shell does. Opening
	// it is for people, as the terminal is, and the editor's own port lets
	// no token in.
	rt.read("GET /api/devices/{id}/editor", admins, h.deviceEditor)
	rt.write("POST /api/devices/{id}/editor/install", h.installEditor)
	rt.forAdminsInPerson("POST /api/devices/{id}/editor/start", h.startEditor)
	rt.write("POST /api/devices/{id}/editor/stop", h.stopEditor)
	rt.write("DELETE /api/devices/{id}/editor", h.removeEditor)

	// Whoever sees a desktop sees everything on it, so it's for admins, and
	// each device is turned on by one first. The desktop itself is for people,
	// as the terminal is.
	rt.read("GET /api/devices/{id}/desktop", admins, h.deviceDesktop)
	rt.write("PUT /api/devices/{id}/desktop", h.setDesktop)
	rt.write("POST /api/devices/{id}/desktop/install", h.installDesktop)
	rt.write("POST /api/devices/{id}/desktop/stop", h.stopDesktop)
	rt.write("DELETE /api/devices/{id}/desktop/virtual", h.removeVirtual)
	rt.write("PUT /api/devices/{id}/desktop/vnc", h.setDesktopVNC)
	rt.write("DELETE /api/devices/{id}/desktop/vnc", h.removeDesktopVNC)
	rt.forAdminsInPerson("GET /api/devices/{id}/desktop/connect", h.connectDesktop)
	rt.forAdminsInPerson("POST /api/devices/{id}/desktop/rdp", h.openRDP)
	rt.forAdminsInPerson("GET /api/devices/{id}/desktop/rdp", h.connectRDP)
	rt.forAdminsInPerson("POST /api/devices/{id}/desktop/guacamole", h.openWindows)
	rt.forAdminsInPerson("GET /api/devices/{id}/desktop/guacamole", h.connectWindows)

	rt.read("GET /api/devices/{id}/files/list", admins, h.listFiles)
	rt.read("GET /api/devices/{id}/files/stat", admins, h.statFile)
	rt.read("GET /api/devices/{id}/files/raw", admins, h.rawFile)
	rt.read("GET /api/devices/{id}/files/archive", admins, h.archive)
	rt.read("GET /api/devices/{id}/files/search", admins, h.searchFiles)
	rt.write("POST /api/devices/{id}/files/archive", h.parkArchive)
	rt.write("POST /api/devices/{id}/files/exists", h.namesExist)
	rt.write("PUT /api/devices/{id}/files/upload", h.uploadFile)
	rt.write("PUT /api/devices/{id}/files/write", h.writeFile)
	rt.write("POST /api/devices/{id}/files/mkdir", h.makeFolder)
	rt.write("POST /api/devices/{id}/files/rename", h.renameFile)
	rt.write("POST /api/devices/{id}/files/move", h.transferFiles("Moved", (*files.Remote).Move))
	rt.write("POST /api/devices/{id}/files/copy", h.transferFiles("Copied", (*files.Remote).Copy))
	rt.write("POST /api/devices/{id}/files/delete", h.deleteFiles)

	// Everyone who can view Bield sees Docker's overview. What can carry a
	// secret is for admins: logs, processes and the whole inspection, and the
	// fields of a container that hold environment variables and commands
	// (see the types). Starting and stopping is for admins, and logged.
	rt.read("GET /api/devices/{id}/docker/overview", viewers, h.dockerOverview)
	rt.read("GET /api/devices/{id}/docker/containers", viewers, h.dockerContainers)
	rt.read("GET /api/devices/{id}/docker/containers/{cid}", viewers, h.dockerContainer)
	rt.read("GET /api/devices/{id}/docker/containers/{cid}/history", viewers, h.dockerHistory)
	rt.read("GET /api/devices/{id}/docker/containers/{cid}/stats", viewers, h.dockerStats)
	rt.read("GET /api/devices/{id}/docker/containers/{cid}/inspect", admins, h.dockerInspect)
	rt.read("GET /api/devices/{id}/docker/containers/{cid}/top", admins, h.dockerTop)
	rt.read("GET /api/devices/{id}/docker/containers/{cid}/logs", admins, h.dockerLogs)
	rt.read("GET /api/devices/{id}/docker/containers/{cid}/logs/download", admins, h.dockerLogDownload)
	rt.read("GET /api/devices/{id}/docker/volumes", viewers, h.dockerVolumes)
	rt.read("GET /api/devices/{id}/docker/images", viewers, h.dockerImages)
	rt.read("GET /api/devices/{id}/docker/networks", viewers, h.dockerNetworks)
	rt.write("POST /api/devices/{id}/docker/containers/{cid}/start", h.dockerAction(docker.Start, "Started"))
	rt.write("POST /api/devices/{id}/docker/containers/{cid}/stop", h.dockerAction(docker.Stop, "Stopped"))
	rt.write("POST /api/devices/{id}/docker/containers/{cid}/restart", h.dockerAction(docker.Restart, "Restarted"))

	rt.read("GET /api/checks/recent", viewers, h.recentResults)
	rt.read("GET /api/checks/{id}/history", viewers, h.checkHistory)
	rt.write("POST /api/checks", h.addCheck)
	rt.write("PUT /api/checks/{id}", h.changeCheck)
	rt.write("DELETE /api/checks/{id}", h.deleteCheck)
	rt.write("POST /api/checks/{id}/run", h.runCheck)
	rt.read("GET /api/health/history", viewers, h.healthHistory)

	rt.read("GET /api/alerts", viewers, h.listAlerts)
	rt.read("GET /api/alerts/{id}", viewers, h.getAlert)
	rt.write("PUT /api/alerts/{id}/ack", h.ackAlert)
	rt.write("DELETE /api/alerts/{id}/ack", h.ackAlert)
	rt.write("PUT /api/alerts/{id}/snooze", h.snoozeAlert)
	rt.write("DELETE /api/alerts/{id}/snooze", h.snoozeAlert)
	rt.write("POST /api/alerts/{id}/notes", h.addAlertNote)
	rt.read("GET /api/events", viewers, h.listEvents)

	rt.read("GET /api/agent", admins, h.agentSetup)
	rt.write("POST /api/agent/codes", h.newEnrollmentCode)
	// installScript checks the code, and answers a bad one with a script
	// that says why.
	rt.read("GET /api/agent/install/{code}", anyone, h.installScript)
	rt.read("GET /api/agent/uninstall.sh", anyone, h.uninstallScript)
	rt.read("GET /api/agent/windows/install/{code}", anyone, h.windowsInstallScript)
	rt.read("GET /api/agent/windows/uninstall", anyone, h.windowsUninstallScript)
	rt.enroll("POST /api/agent/enroll", h.enroll)
	rt.agent("POST /api/agent/heartbeat", h.heartbeat)
	rt.agent("POST /api/agent/sessions", h.codingSessions)
	rt.agent("POST /api/agent/threads", h.agentThreads)
	rt.agent("POST /api/agent/inference", h.agentInference)
	rt.agent("DELETE /api/agent/enrollment", h.unenroll)

	rt.read("GET /api/settings", admins, h.settings)
	rt.write("PATCH /api/settings", h.changeSettings)
	rt.read("GET /api/settings/units", admins, h.installedServices)

	rt.read("GET /api/notifications/channels", admins, h.listChannels)
	rt.write("POST /api/notifications/channels", h.addChannel)
	rt.write("PUT /api/notifications/channels/{id}", h.changeChannel)
	rt.write("DELETE /api/notifications/channels/{id}", h.deleteChannel)
	rt.write("POST /api/notifications/channels/{id}/test", h.testChannel)

	// Who has a role, and the tokens, change only from a person, so a token
	// can't hand out roles or make more of itself.
	rt.read("GET /api/access", admins, h.access)
	rt.forAdminsInPerson("PATCH /api/access", h.changeAccess)
	rt.forAdminsInPerson("PUT /api/access/users/{login}", h.setRole)
	rt.forAdminsInPerson("DELETE /api/access/users/{login}", h.removeUser)
	rt.forAdminsInPerson("GET /api/tokens", h.listTokens)
	rt.forAdminsInPerson("POST /api/tokens", h.newToken)
	rt.forAdminsInPerson("DELETE /api/tokens/{id}", h.revokeToken)

	// install.sh's upgrade service installs the latest release as root, and
	// restarts Bield. It takes nothing from the request.
	rt.write("POST /api/upgrade", h.upgrade)
	// It asks GitHub at most once a minute, whoever clicks.
	rt.write("POST /api/update-check", h.checkUpdates)

	rt.read("GET /api/debug/tailnet", admins, h.debugTailnet)

	// The OpenAI-compatible address, for everyone who can view Bield, since
	// using a model changes nothing in the fleet.
	rt.read("GET /v1/models", viewers, h.listModels)
	rt.read("GET /v1/models/{model...}", viewers, h.getModel)
	for _, path := range forwardPaths {
		rt.openAI(http.MethodPost+" "+path, http.HandlerFunc(h.forward))
	}
	rt.openAI("/v1/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openAIError(w, http.StatusNotFound, "", "Bield's /v1 has no "+r.Method+" "+r.URL.Path)
	}))

	rt.anyMethod("/api/", anyone, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.writeJSON(w, r, http.StatusNotFound, ErrorBody{Error: "not found"})
	}))
	if h.opts.DevUI != nil {
		// Vite serves files from the workspace, so only admins get them.
		rt.anyMethod("/", admins, devUIProxy(h.opts.DevUI, h.log))
	} else {
		// The app itself holds nothing secret. It asks /api/me what to show.
		rt.anyMethod("/", anyone, uiHandler(h.opts.UI, h.frameOrigins))
	}
}

type handler struct {
	opts Options
	log  *slog.Logger
	// agentsMu is held to write while an agent is revoked or unenrolled, and
	// to read while a heartbeat is recorded, so a heartbeat that was on its
	// way can't bring the agent's report back.
	agentsMu sync.RWMutex
	// archives are the selections parked for a download, and audit what the
	// activity log is waiting to write about files.
	archives files.Archives
	audit    fileAudit
	// editorSessions are the WebSockets admins have open to editors, and
	// editorTransports the proxies' connections to them, by access ID.
	editorSessions   editorSessions
	editorTransports sync.Map
	// editorJobs are the installs of code-server under way, and the last.
	editorJobs editorJobs
	// desktopSessions are the desktops open now.
	desktopSessions desktopSessions
	// diskScans are the scans of folders Bield keeps for a while.
	diskScans diskScans
	// limits keep a machine from calling the routes for agents in a loop.
	limits limits
	// terms are the threads a Stop sent SIGTERM that still run.
	terms sentTerms
	// models are where /v1 sends each model's requests.
	models models
	// runners sends /v1's requests to runners. forwardIdle is how long a
	// runner may send nothing before Bield gives up on one, and forwardRead
	// how long a caller gets to send its body.
	runners                  *http.Transport
	forwardIdle, forwardRead time.Duration
}

func (h *handler) health(w http.ResponseWriter, r *http.Request) {
	h.writeJSON(w, r, http.StatusOK, Health{Status: "ok", Version: h.opts.Version})
}

func (h *handler) me(w http.ResponseWriter, r *http.Request) {
	c := callerOf(r)
	if c.token != nil {
		tokenRole := RoleViewer
		if c.token.Role == store.Admin {
			tokenRole = RoleAdmin
		}
		h.writeJSON(w, r, http.StatusOK, Me{
			SignedIn:  true,
			Login:     c.token.CreatedBy,
			Device:    c.device,
			Role:      c.role(),
			Reason:    c.reason,
			Token:     c.token.Name,
			TokenRole: tokenRole,
		})
		return
	}
	mode, method := "", ""
	if h.oidcEnabled() {
		mode, method = h.authMode(r), "tailscale"
		if c.session != nil {
			h.writeJSON(w, r, http.StatusOK, Me{AuthMode: mode, AuthMethod: "oidc", SignedIn: true, Login: c.login(), Name: c.session.id.Name, Role: c.role()})
			return
		}
	}
	if c.who == nil {
		h.writeJSON(w, r, http.StatusOK, Me{Reason: c.reason, AuthMode: mode, AuthMethod: method})
		return
	}
	h.writeJSON(w, r, http.StatusOK, Me{
		AuthMode: mode, AuthMethod: method, SignedIn: true,
		Login:  c.who.LoginName,
		Name:   c.who.DisplayName,
		Device: c.who.NodeName,
		Role:   c.role(),
		Reason: c.reason,
	})
}

func (h *handler) debugTailnet(w http.ResponseWriter, r *http.Request) {
	h.writeJSON(w, r, http.StatusOK, newDebugTailnet(h.opts.Snapshot(), time.Now()))
}

// writeJSON answers r with v as JSON. Unless the caller is an admin, fields
// tagged bield:"secret" are left empty (see redact).
func (h *handler) writeJSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	if callerOf(r).level < admins {
		v = redact(v)
	}
	body, err := json.Marshal(v)
	if err != nil {
		h.log.Error("encode JSON response", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	body = append(body, '\n')
	w.Header().Add("Vary", "Accept-Encoding")
	if len(body) >= gzipFrom && acceptsGzip(r) {
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(status)
		zw := gzipWriters.Get().(*gzip.Writer) //nolint:errcheck // It only holds these.
		zw.Reset(w)
		_, _ = zw.Write(body)
		_ = zw.Close()
		gzipWriters.Put(zw)
		return
	}
	w.WriteHeader(status)
	// A failed write means the client went away, and there's no one left to tell.
	_, _ = w.Write(body)
}

// gzipFrom is the size in bytes from which JSON is compressed. Less fits in a
// packet or two either way.
const gzipFrom = 2048

// gzipWriters are reused, since each takes hundreds of kilobytes. The fastest
// level makes JSON about a fifth of its size already.
var gzipWriters = sync.Pool{New: func() any {
	zw, err := gzip.NewWriterLevel(nil, gzip.BestSpeed)
	if err != nil {
		panic(err) // The level is a valid one.
	}
	return zw
}}

// readJSON decodes r's JSON body into v. If it can't, it answers with an
// error and returns false.
func (h *handler) readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return h.readJSONUpTo(w, r, v, maxBody)
}

// readJSONUpTo is readJSON for a body of up to limit bytes.
func (h *handler) readJSONUpTo(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		if _, extra := dec.Token(); !errors.Is(extra, io.EOF) {
			err = errors.New("there's more after the JSON value")
		}
	}
	if err != nil {
		h.writeJSON(w, r, http.StatusBadRequest, ErrorBody{Error: "can't read the request: " + err.Error()})
		return false
	}
	return true
}

// fail answers with a 500 for an error the caller can't do anything about,
// and logs it.
func (h *handler) fail(w http.ResponseWriter, r *http.Request, msg string, err error) {
	h.log.Error(msg, "method", r.Method, "path", r.URL.Path, "error", err)
	h.writeJSON(w, r, http.StatusInternalServerError, ErrorBody{Error: "internal error"})
}
