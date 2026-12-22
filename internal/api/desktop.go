package api

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/manasseh-fikadu/bield/internal/desktop"
	"github.com/manasseh-fikadu/bield/internal/ssh"
	"github.com/manasseh-fikadu/bield/internal/store"
)

const (
	// desktopMaxPerDevice and desktopMaxOpen are how many desktops can be
	// open at once, on one device and in all. Each is an x11vnc on the
	// device and a stream of pixels through the hub.
	desktopMaxPerDevice = 2
	desktopMaxOpen      = 8
	// desktopIdle is how long a desktop stays open with no key, mouse or
	// paste from the browser.
	desktopIdle = 15 * time.Minute
	// desktopStatusTimeout is how long Bield waits for a device to say what
	// it has for a desktop, and desktopOpenTimeout for x11vnc to start, and
	// then for the browser to sign in to a Mac.
	desktopStatusTimeout = 20 * time.Second
	desktopOpenTimeout   = 45 * time.Second
	// desktopInstallTimeout is how long installing x11vnc can take, which
	// may update the package lists first.
	desktopInstallTimeout = 5 * time.Minute
	// desktopRefuseTimeout is how long a browser has to answer the version
	// Bield says when it turns it away.
	desktopRefuseTimeout = 10 * time.Second
)

// errNoDesktops is the answer of every desktop route when Bield runs without
// desktops, as in tests that don't give it a Manager.
var errNoDesktops = errors.New("this Bield doesn't open desktops")

// Why an open desktop closed, in the activity log.
const (
	closedByBrowser = "the browser closed it"
	closedByDevice  = "the device closed it"
	closedIdle      = "no one used it for 15 minutes"
	closedRole      = "the admin's role changed"
	closedOff       = "an admin turned the desktop off"
	closedStopped   = "an admin stopped the virtual desktop"
	closedStopping  = "Bield stopped"
)

// What the browser is told when an admin closes the desktops open on a
// device, by the reason the activity log gives.
var closedSaying = map[string]string{
	closedOff:     "An admin turned the desktop off",
	closedStopped: "An admin stopped the virtual desktop",
}

// deviceDesktop answers GET /api/devices/{id}/desktop with whether the
// device's desktop can open. It asks the device over SSH.
func (h *handler) deviceDesktop(w http.ResponseWriter, r *http.Request) {
	d, _, ok := h.device(r)
	if !ok {
		h.notFound(w, r)
		return
	}
	out := DeviceDesktop{
		State: DesktopStateUnavailable, OpenBy: []string{}, Protocol: DesktopProtocolVNC,
		MaxPerDevice: desktopMaxPerDevice, MaxOpen: desktopMaxOpen, IdleMinutes: int(desktopIdle / time.Minute),
	}
	if h.opts.Demo {
		out.Reason = "Desktops are turned off in this demo, since its machines are made up. Run Bield on your own tailnet to use them."
		h.writeJSON(w, r, http.StatusOK, out)
		return
	}
	self := h.opts.Snapshot().Status.Self.ID == d.ID
	if addr, ok := desktop.WindowsAddr(d.OS, d.IPs); ok && !self {
		h.windowsDesktop(w, r, d, addr, out)
		return
	}
	if h.opts.Desktops == nil {
		h.writeJSON(w, r, http.StatusServiceUnavailable, ErrorBody{Error: errNoDesktops.Error()})
		return
	}
	if !ssh.Unix(d, self) {
		out.Reason = "Bield can't log in to this device over SSH, which the desktop needs"
		h.writeJSON(w, r, http.StatusOK, out)
		return
	}
	accessID := ssh.AccessID(d, self)
	out.OpenBy = h.desktopSessions.openBy(accessID)
	on, enabled, err := h.opts.Store.Desktop(r.Context(), accessID)
	if err != nil {
		h.fail(w, r, "read whether a desktop is on", err)
		return
	}
	if enabled {
		out.Enabled, out.EnabledBy, out.EnabledAt = true, on.EnabledBy, &on.EnabledAt
	}
	if h.sshOf(d.ID).State == SSHStateNotSetUp {
		out.Reason = "Set up SSH access to this device first: Bield opens its desktop over SSH"
		h.writeJSON(w, r, http.StatusOK, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), desktopStatusTimeout)
	defer cancel()
	st, err := h.opts.Desktops.Status(ctx, d.ID)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		out.Reason = "Bield couldn't ask the device what it has: " + desktopMessage(err)
		h.writeJSON(w, r, http.StatusOK, out)
		return
	}
	state, reason := st.State()
	out.State, out.Reason = DesktopState(state), reason
	out.Session, out.Display, out.Owner = st.Type, st.Display, st.Owner
	out.Protocol, out.Server = DesktopProtocol(st.Protocol()), st.Server()
	if st.IsWayland() {
		out.Desktop = st.Wayland.Desktop
	}
	if st.System == "Darwin" {
		out.Session = "macos"
		if st.Owner == "root" {
			// No one is logged in: the Mac shows its login window.
			out.Owner = ""
		}
	}
	if st.IsVirtual() {
		out.Session, out.Virtual = "virtual", virtualDesktop(st.Virtual)
		if st.Virtual.Running() {
			out.Display, out.Owner = st.Virtual.Display, st.User
		}
	}
	if state == desktop.StateNotInstalled {
		out.Install, out.CanInstall = st.Command(), st.CanInstall()
	}
	h.writeJSON(w, r, http.StatusOK, out)
}

// virtualDesktop returns what a device said about its virtual desktop as
// the API says it.
func virtualDesktop(v desktop.Virtual) *VirtualDesktop {
	out := &VirtualDesktop{Running: v.Running(), Display: v.Display, Browser: v.Browser, Packages: v.InstalledPackages()}
	if out.Packages == nil {
		out.Packages = []string{}
	}
	if v.Running() {
		out.MemoryBytes = v.MemoryKB << 10
		if v.Since > 0 {
			since := time.Unix(v.Since, 0)
			out.Since = &since
		}
	}
	return out
}

// setDesktop answers PUT /api/devices/{id}/desktop, which turns the device's
// desktop on or off. Turning it off closes the desktops open on it.
func (h *handler) setDesktop(w http.ResponseWriter, r *http.Request) {
	d, accessID, ok := h.desktopDevice(w, r, true)
	if !ok {
		return
	}
	var body SetDesktop
	if !h.readJSON(w, r, &body) {
		return
	}
	changed, err := h.opts.Store.SetDesktop(r.Context(), accessID, body.Enabled, callerOf(r).login())
	if err != nil {
		h.fail(w, r, "turn a desktop on or off", err)
		return
	}
	closed := 0
	if !body.Enabled {
		closed = h.desktopSessions.closeDevice(accessID, closedOff, false)
	}
	if changed {
		name := h.deviceName(r, d)
		msg := "Turned on the desktop of " + name
		if !body.Enabled {
			msg = "Turned off the desktop of " + name
			if closed > 0 {
				msg += ", and closed " + plural(closed, "open desktop")
			}
		}
		h.logAction(r, EventKindDesktop, d, msg)
	}
	h.writeJSON(w, r, http.StatusOK, body)
}

// installDesktop answers POST /api/devices/{id}/desktop/install, which
// installs x11vnc on the device with its package manager, as root, or the
// virtual desktop's packages, if no one is logged in to a desktop there. If
// sudo wants a password there, it answers the command for an admin to run.
func (h *handler) installDesktop(w http.ResponseWriter, r *http.Request) {
	d, _, ok := h.desktopDevice(w, r, false)
	if !ok {
		return
	}
	if h.sshOf(d).State == SSHStateNotSetUp {
		h.sshError(w, r, ssh.ErrNotSetUp)
		return
	}
	// The install, and the activity log's line about it, go on if the
	// browser goes away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), desktopInstallTimeout)
	defer cancel()
	st, err := h.opts.Desktops.Status(ctx, d)
	if err != nil {
		h.desktopError(w, r, err)
		return
	}
	if state, reason := st.State(); state != desktop.StateNotInstalled {
		if state == desktop.StateReady {
			reason = desktop.ErrInstalled.Error()
		}
		h.writeJSON(w, r, http.StatusConflict, ErrorBody{Error: reason})
		return
	}
	out := DesktopInstall{Command: st.Command()}
	if !st.CanInstall() {
		out.Manual = true
		h.writeJSON(w, r, http.StatusOK, out)
		return
	}
	what := st.Installing()
	res, err := h.opts.Desktops.Install(ctx, d, st)
	out.Output = res
	name := h.deviceName(r, d)
	e := store.Event{Kind: string(EventKindDesktop), DeviceID: d, Actor: callerOf(r).login()}
	var script *desktop.ScriptError
	switch {
	case errors.As(err, &script):
		out.Output = script.Output
		e.Level, e.Message = string(EventLevelError), "Installing "+what+" on "+name+" failed"
	case err != nil:
		h.desktopError(w, r, err)
		return
	default:
		out.OK = true
		e.Message = "Installed " + what + " on " + name + " for its desktop"
	}
	h.logEvent(r, e)
	h.writeJSON(w, r, http.StatusOK, out)
}

// stopDesktop answers POST /api/devices/{id}/desktop/stop, which stops the
// device's virtual desktop, with every program open on it, and closes the
// browsers that have it open.
func (h *handler) stopDesktop(w http.ResponseWriter, r *http.Request) {
	d, accessID, ok := h.desktopDevice(w, r, false)
	if !ok {
		return
	}
	if h.sshOf(d).State == SSHStateNotSetUp {
		h.sshError(w, r, ssh.ErrNotSetUp)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), desktopStatusTimeout)
	defer cancel()
	stopped, err := h.opts.Desktops.Stop(ctx, d)
	closed := h.desktopSessions.closeDevice(accessID, closedStopped, true)
	if err != nil {
		h.desktopError(w, r, err)
		return
	}
	if stopped {
		msg := "Stopped the virtual desktop of " + h.deviceName(r, d)
		if closed > 0 {
			msg += ", and closed " + plural(closed, "open desktop")
		}
		h.logAction(r, EventKindDesktop, d, msg)
	}
	h.writeJSON(w, r, http.StatusOK, DesktopStop{Stopped: stopped})
}

// removeVirtual answers DELETE /api/devices/{id}/desktop/virtual, which
// stops the device's virtual desktop, uninstalls the packages Bield
// installed for it, as root, and removes its files. If sudo wants a
// password there, it removes the files and answers the command that
// uninstalls the packages, for an admin to run.
func (h *handler) removeVirtual(w http.ResponseWriter, r *http.Request) {
	d, accessID, ok := h.desktopDevice(w, r, false)
	if !ok {
		return
	}
	if h.sshOf(d).State == SSHStateNotSetUp {
		h.sshError(w, r, ssh.ErrNotSetUp)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), desktopInstallTimeout)
	defer cancel()
	st, err := h.opts.Desktops.Status(ctx, d)
	if err != nil {
		h.desktopError(w, r, err)
		return
	}
	rm, err := h.opts.Desktops.Remove(ctx, d, st)
	closed := h.desktopSessions.closeDevice(accessID, closedStopped, true)
	out := DesktopRemove{Stopped: rm.Stopped, Packages: rm.Packages, Command: rm.Uninstall, Manual: rm.Manual, Output: rm.Output}
	if out.Packages == nil {
		out.Packages = []string{}
	}
	name := h.deviceName(r, d)
	e := store.Event{Kind: string(EventKindDesktop), DeviceID: d, Actor: callerOf(r).login()}
	var script *desktop.ScriptError
	switch {
	case errors.As(err, &script):
		out.Output = script.Output
		e.Level, e.Message = string(EventLevelError), "Removing the virtual desktop of "+name+" failed: uninstalling "+strings.Join(rm.Packages, ", ")+" failed"
	case err != nil:
		h.desktopError(w, r, err)
		return
	default:
		out.OK = true
		e.Message = "Removed the virtual desktop of " + name
		switch {
		case rm.Manual:
			e.Message += ", and left " + strings.Join(rm.Packages, ", ") + " for an admin to uninstall"
		case len(rm.Packages) > 0:
			e.Message += ", and uninstalled " + strings.Join(rm.Packages, ", ")
		}
		if closed > 0 {
			e.Message += ", closing " + plural(closed, "open desktop")
		}
	}
	h.logEvent(r, e)
	h.writeJSON(w, r, http.StatusOK, out)
}

// desktopDevice returns the ID of the device a request is about, and its
// access ID, or answers the request and returns false. windows lets it be a
// Windows machine, whose desktop needs no SSH.
func (h *handler) desktopDevice(w http.ResponseWriter, r *http.Request, windows bool) (string, string, bool) {
	d, _, ok := h.device(r)
	if !ok {
		h.notFound(w, r)
		return "", "", false
	}
	self := h.opts.Snapshot().Status.Self.ID == d.ID
	if _, ok := desktop.WindowsAddr(d.OS, d.IPs); ok && !self {
		if !windows {
			h.writeJSON(w, r, http.StatusConflict, ErrorBody{Error: "Bield opens this Windows machine's desktop through Remote Desktop, which has nothing to install or stop"})
			return "", "", false
		}
		return d.ID, d.ID, true
	}
	if h.opts.Desktops == nil {
		h.writeJSON(w, r, http.StatusServiceUnavailable, ErrorBody{Error: errNoDesktops.Error()})
		return "", "", false
	}
	if !ssh.Unix(d, self) {
		h.sshError(w, r, ssh.ErrUnsupported)
		return "", "", false
	}
	return d.ID, ssh.AccessID(d, self), true
}

// desktopError answers with the status and message for an error from the
// desktop manager or SSH.
func (h *handler) desktopError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		return
	}
	var (
		unavailable *desktop.UnavailableError
		script      *desktop.ScriptError
	)
	switch {
	case errors.As(err, &unavailable), errors.Is(err, desktop.ErrInstalled), errors.Is(err, desktop.ErrNoInstaller):
		h.writeJSON(w, r, http.StatusConflict, ErrorBody{Error: err.Error()})
	case errors.As(err, &script):
		h.writeJSON(w, r, http.StatusBadGateway, ErrorBody{Error: script.Output})
	default:
		if _, known := sshStatus(err); known {
			h.sshError(w, r, err)
			return
		}
		h.log.Warn("use a device's desktop", "path", r.URL.Path, "error", err)
		h.writeJSON(w, r, http.StatusBadGateway, ErrorBody{Error: desktopMessage(err)})
	}
}

// desktopMessage says what went wrong, for an admin.
func desktopMessage(err error) string {
	var (
		ce     *ssh.ConnectError
		socket *ssh.SocketError
	)
	switch {
	case errors.As(err, &ce):
		return "Bield couldn't log in: " + ce.Msg
	case errors.As(err, &socket):
		return "Bield couldn't reach the desktop on the device: its SSH server didn't forward the socket. " +
			"Bield needs AllowStreamLocalForwarding, which is on unless sshd_config turns it off"
	case errors.Is(err, context.DeadlineExceeded):
		return "the device took too long to answer"
	}
	return err.Error()
}

// connectDesktop answers GET /api/devices/{id}/desktop/connect, a WebSocket
// that carries VNC between noVNC in the browser and x11vnc or Screen Sharing
// on the device, or the VNC server of a Windows machine with a VNC password.
// guard has checked that it comes from one of Bield's own pages. Once the
// WebSocket is open, why the desktop can't open is said in VNC itself, which
// noVNC shows, rather than in an HTTP status, which it can't read.
func (h *handler) connectDesktop(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:    []string{"binary"},
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		// Accept answered the request.
		return
	}
	defer func() { _ = conn.CloseNow() }()
	ctx := r.Context()
	nc := websocket.NetConn(ctx, conn, websocket.MessageBinary)
	refuse := func(reason string) {
		_ = nc.SetDeadline(time.Now().Add(desktopRefuseTimeout))
		_ = desktop.Refuse(nc, reason)
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}

	d, _, ok := h.device(r)
	if !ok {
		refuse("No device with this ID is on the tailnet")
		return
	}
	if h.opts.Desktops == nil {
		refuse(errNoDesktops.Error())
		return
	}
	self := h.opts.Snapshot().Status.Self.ID == d.ID
	var vnc *store.VNCPassword
	if _, windows := desktop.WindowsAddr(d.OS, d.IPs); windows && !self {
		v, ok, err := h.opts.Store.VNCPassword(ctx, d.ID)
		switch {
		case err != nil:
			h.log.Error("read a VNC password", "error", err)
			refuse("Bield couldn't read this machine's VNC password. Try again in a moment")
			return
		case !ok:
			refuse("Bield opens this Windows machine's desktop through Remote Desktop. Reload the page to open it")
			return
		}
		vnc = &v
	} else if !ssh.Unix(d, self) {
		refuse("Bield can't log in to this device over SSH, which the desktop needs")
		return
	}
	accessID := ssh.AccessID(d, self)
	_, on, err := h.opts.Store.Desktop(ctx, accessID)
	switch {
	case err != nil:
		h.log.Error("read whether a desktop is on", "error", err)
		refuse("Bield couldn't read whether the desktop is turned on for this device. Try again in a moment")
		return
	case !on:
		refuse("The desktop is turned off for this device. An admin turns it on from the device's page")
		return
	}
	if h.sshOf(d.ID).State == SSHStateNotSetUp {
		refuse("Set up SSH access to this device first: Bield opens its desktop over SSH")
		return
	}
	c := callerOf(r)
	sess := &desktopSession{accessID: accessID, login: c.login(), stop: make(chan struct{})}
	if err := h.desktopSessions.add(sess); err != nil {
		refuse(err.Error())
		return
	}
	defer h.desktopSessions.remove(sess)

	name := h.deviceName(r, d.ID)
	openCtx, cancel := context.WithTimeout(ctx, desktopOpenTimeout)
	var ds *desktop.Session
	if vnc != nil {
		ds, err = h.openVNC(openCtx, d.ID, vnc.Password)
	} else {
		ds, err = h.opts.Desktops.Open(openCtx, d.ID, desktopFit(r.URL.Query()))
	}
	cancel()
	if wrong, ok := errors.AsType[*desktop.VNCPasswordError](err); ok {
		h.log.Info("couldn't open a desktop", "device", d.ID, "error", err)
		h.addEvent(ctx, store.Event{
			Kind: string(EventKindDesktop), DeviceID: d.ID, Actor: c.login(), Level: string(EventLevelWarning),
			Message: "Couldn't sign in to the desktop of " + name + ": " + wrong.Error(),
		})
		refuse("The VNC server on " + name + " turned down the password Bield has for it. An admin saves the one set in its configuration again")
		return
	}
	if err != nil {
		if ctx.Err() == nil {
			h.log.Info("couldn't open a desktop", "device", d.ID, "error", err)
			refuse("Bield couldn't open the desktop: " + desktopMessage(err))
		}
		return
	}
	defer func() { _ = ds.Close() }()
	if ds.RDP() != nil {
		refuse("This desktop speaks RDP, not VNC. Reload the page to open it")
		return
	}
	greetCtx, cancel := context.WithTimeout(ctx, desktopOpenTimeout)
	err = ds.Greet(greetCtx, nc)
	cancel()
	if err != nil {
		var (
			denied      *desktop.SignInError
			unavailable *desktop.UnavailableError
		)
		switch {
		case errors.As(err, &denied):
			h.addEvent(ctx, store.Event{
				Kind: string(EventKindDesktop), DeviceID: d.ID, Actor: c.login(), Level: string(EventLevelWarning),
				Message: "Couldn't sign in to the desktop of " + name + ": the Mac turned down the name and password",
			})
		case errors.As(err, &unavailable):
			h.log.Info("couldn't open a desktop", "device", d.ID, "error", err)
		case ctx.Err() == nil:
			h.log.Info("a desktop's handshake failed", "device", d.ID, "error", err)
		}
		return
	}
	opened := "Opened the desktop of " + name
	if display, started := ds.Virtual(); display != "" {
		h.desktopSessions.setVirtual(sess)
		opened = "Opened the virtual desktop of " + name
		if started {
			h.logAction(r, EventKindDesktop, d.ID, "Started a virtual desktop on "+name+", on display "+display)
		}
	}
	h.logAction(r, EventKindDesktop, d.ID, opened)
	started := time.Now()
	why := h.bridgeDesktop(ctx, conn, nc, ds, sess, c)
	h.addEvent(ctx, store.Event{
		Kind: string(EventKindDesktop), DeviceID: d.ID, Actor: c.login(),
		Message: "Closed the desktop of " + name + " after " + roughly(time.Since(started)) + ": " + why,
	})
}

// desktopFit reads the size the browser wants the screen scaled down to fit
// in, from the connect URL's width and height. Without both, or with either
// out of range, the screen comes at its own size.
func desktopFit(q url.Values) desktop.Size {
	w, werr := strconv.Atoi(q.Get("width"))
	h, herr := strconv.Atoi(q.Get("height"))
	if werr != nil || herr != nil || w < 1 || h < 1 || w > desktop.MaxSide || h > desktop.MaxSide {
		return desktop.Size{}
	}
	return desktop.Size{Width: w, Height: h}
}

// bridgeDesktop copies VNC or RDP between the browser's nc and the device's
// ds (see runDesktop), and returns why it ended.
func (h *handler) bridgeDesktop(ctx context.Context, conn *websocket.Conn, nc net.Conn, ds *desktop.Session, sess *desktopSession, c caller) string {
	input := make(chan struct{}, 1)
	watcher := ds.Watch(func() { signal(input) })
	return h.runDesktop(ctx, conn, sess, c, desktopStreams{
		input:       input,
		lost:        watcher.Lost,
		fromBrowser: func(context.Context) { _, _ = io.Copy(io.MultiWriter(ds, watcher), nc) },
		toBrowser:   func(context.Context) { _, _ = io.Copy(nc, ds) },
		close:       func(status websocket.StatusCode, reason string) { _ = conn.Close(status, reason) },
	})
}

// signal sends on ch unless it holds a signal already.
func signal(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// desktopStreams carry a desktop between the browser and the device.
type desktopStreams struct {
	// input has a signal each time the browser sends a key, the mouse or a
	// paste, unless lost says it can't tell any more.
	input <-chan struct{}
	lost  func() bool
	// fromBrowser and toBrowser copy each way until their side closes or
	// ctx ends.
	fromBrowser, toBrowser func(ctx context.Context)
	// close closes the browser's WebSocket, saying why.
	close func(status websocket.StatusCode, reason string)
}

// runDesktop runs s until one side closes, no one has used the desktop for
// desktopIdle, the caller's role changes, an admin turns the desktop off, or
// Bield stops. It returns why it ended.
func (h *handler) runDesktop(ctx context.Context, conn *websocket.Conn, sess *desktopSession, c caller, s desktopStreams) string {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan string, 2)
	go func() {
		s.fromBrowser(ctx)
		ended <- closedByBrowser
	}()
	go func() {
		s.toBrowser(ctx)
		ended <- closedByDevice
	}()
	idle := time.NewTimer(desktopIdle)
	defer idle.Stop()
	ping := time.NewTicker(terminalPing)
	defer ping.Stop()
	roles := time.NewTicker(roleCheckInterval)
	defer roles.Stop()
	for {
		select {
		case <-ctx.Done():
			return closedByBrowser
		case why := <-ended:
			return why
		case <-s.input:
			idle.Reset(desktopIdle)
		case <-idle.C:
			if s.lost() {
				// It can't tell input from the rest any more, so the desktop
				// stays open until it closes some other way.
				h.log.Debug("stopped watching a desktop for input: the browser sent a message Bield doesn't know", "device", sess.accessID)
				continue
			}
			s.close(websocket.StatusNormalClosure, "No one used the desktop for 15 minutes")
			return closedIdle
		case <-roles.C:
			// If the store can't say, the desktop stays open, and the next
			// check asks again.
			if h.callerRoleChanged(ctx, c) {
				s.close(websocket.StatusPolicyViolation, "Your role changed")
				return closedRole
			}
		case <-sess.stop:
			s.close(websocket.StatusNormalClosure, closedSaying[sess.why])
			return sess.why
		case <-h.opts.Stopping:
			s.close(websocket.StatusGoingAway, "Bield is shutting down")
			return closedStopping
		case <-ping.C:
			pctx, done := context.WithTimeout(ctx, terminalPing)
			err := conn.Ping(pctx)
			done()
			if err != nil {
				return closedByBrowser
			}
		}
	}
}

// roughly says how long d is, in whole seconds, minutes or hours.
func roughly(d time.Duration) string {
	switch {
	case d < time.Minute:
		return plural(int(d/time.Second), "second")
	case d < time.Hour:
		return plural(int(d/time.Minute), "minute")
	}
	h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
	if m == 0 {
		return plural(h, "hour")
	}
	return plural(h, "hour") + " " + plural(m, "minute")
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return strconv.Itoa(n) + " " + what + "s"
}

// desktopSessions are the desktops open now.
type desktopSessions struct {
	mu   sync.Mutex
	open map[*desktopSession]struct{}
	// pending are the RDP desktops waiting for their browser, by token.
	pending map[string]*pendingRDP
}

// desktopSession is a desktop an admin has open.
type desktopSession struct {
	accessID, login string
	// virtual says it's a virtual desktop, once it's open.
	virtual bool
	// stop is closed to close it, and why is the reason, from closedSaying.
	stop chan struct{}
	why  string
	once sync.Once
}

func (s *desktopSession) close(why string) {
	s.once.Do(func() {
		s.why = why
		close(s.stop)
	})
}

// add counts sess as open, unless desktopMaxPerDevice are open on its
// device, or desktopMaxOpen in all.
func (s *desktopSessions) add(sess *desktopSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.open) >= desktopMaxOpen {
		return errors.New("Bield has " + strconv.Itoa(desktopMaxOpen) + " desktops open already, the most it opens at once. Close one first")
	}
	n := 0
	for o := range s.open {
		if o.accessID == sess.accessID {
			n++
		}
	}
	if n >= desktopMaxPerDevice {
		return errors.New("This device's desktop is open " + strconv.Itoa(n) + " times already, the most Bield opens at once. Close one first")
	}
	if s.open == nil {
		s.open = map[*desktopSession]struct{}{}
	}
	s.open[sess] = struct{}{}
	return nil
}

func (s *desktopSessions) remove(sess *desktopSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, sess)
}

// setVirtual marks sess as a virtual desktop.
func (s *desktopSessions) setVirtual(sess *desktopSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.virtual = true
}

// closeDevice closes the desktops open on the device with an access ID, or
// only its virtual desktops, for why, and returns how many.
func (s *desktopSessions) closeDevice(accessID, why string, virtual bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for o := range s.open {
		if o.accessID == accessID && (o.virtual || !virtual) {
			o.close(why)
			n++
		}
	}
	return n
}

// openBy returns the logins of the admins who have the desktop of accessID
// open, in order, each once.
func (s *desktopSessions) openBy(accessID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for o := range s.open {
		if o.accessID == accessID && !slices.Contains(out, o.login) {
			out = append(out, o.login)
		}
	}
	slices.Sort(out)
	return out
}
