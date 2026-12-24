# Changelog

What changed in each release of Bield, newest first. The [changelog page](https://manasseh-fikadu.github.io/bield/changelog/) shows them all from this file. The release notes on [GitHub](https://github.com/manasseh-fikadu/bield/releases) also say what has been run.

## Unreleased

### Added

- Bield can read traffic by path, packet drops and health warnings from selected Tailscale clients ([#311](https://github.com/manasseh-fikadu/bield/issues/311)).
- Prometheus can scrape node status, subnet routes, pings and check results, with optional Tailscale client metrics. Enable scraping in [configuration](https://manasseh-fikadu.github.io/bield/docs/configuration/#prometheus) ([#309](https://github.com/manasseh-fikadu/bield/issues/309)).
- If your reverse proxy isn't on the tailnet, you can now [give it a separate HTTP port](https://manasseh-fikadu.github.io/bield/docs/configuration/#a-reverse-proxy-outside-the-tailnet) with `BIELD_HTTP_LISTEN`. It requires OpenID Connect and is off by default.
- Bield can send alerts to a Pushover user or delivery group ([#306](https://github.com/manasseh-fikadu/bield/issues/306)).
- MCP clients can connect to `/mcp` over Streamable HTTP when you enable it with OIDC. Tools are read-only by default ([#303](https://github.com/manasseh-fikadu/bield/issues/303)).
- The menu on your name has **Healthy in green**. Turn it on to paint online status, healthy labels and the live indicator green. It's off until you do, and this browser remembers it. Charts, the lines on the network map, and the map in another dashboard stay as they are.

### Fixed

- The file editor has its colours, highlighting and Ctrl/Cmd+S back. In 0.12.1, a dependency update left the web app with several copies of the editor's code, which ignored each other's settings.
- The file manager also refuses to delete or replace a system folder that is a link, such as `/bin`, when its path goes through another link, such as one to `/` ([#283](https://github.com/manasseh-fikadu/bield/issues/283)).
- Moving a file to another file system with **Replace** replaces a link to a folder. Before, Bield put the file inside that folder and left the link ([#283](https://github.com/manasseh-fikadu/bield/issues/283)).

## 0.12.1 - 2026-12-23

This release makes Bield lighter. On Linux the agent no longer uses more CPU the longer it runs, the pages load faster, and the binary is a quarter smaller. It also fixes a `database is locked` error that could stop Bield at startup, and adds `bield inference` to the command line. Bield adds a few indexes to its database when it starts, which needs no action from you.

### Added

- `bield inference` lists the model runners and models on every machine (or one with `--device`), and the `inference` MCP tool does the same ([#227](https://github.com/manasseh-fikadu/bield/issues/227)).

### Changed

- A check's history opens faster, most of all over 7 days. Bield rebuilds an index in its database when it starts, which needs no action from you.
- The `bield` binary is 14 MB smaller: 40 MB on Linux, down from 54.
- Pages load faster, most of all over a slow connection. Bield sends its web app and longer answers of its API compressed, so a first visit to the home page downloads about 240 KB instead of 616.
- Bield uses less CPU while nobody has the dashboard open, since it no longer prepares live updates that no one receives.

### Fixed

- On Linux, the agent no longer uses more CPU the longer it runs. While it read AI usage and threads, a heartbeat cost almost four times as much after four days as after a restart. The fix is in agent 1.7.1, so update the agents from the Agents page.
- The file manager refuses to delete a system folder that is a link, such as `/bin`, `/lib` and `/sbin` on most Linux distributions, where they link to `/usr`, and `/etc`, `/tmp` and `/var` on a Mac. Before, Bield removed the link instead of refusing ([#264](https://github.com/manasseh-fikadu/bield/issues/264)).
- Moving a file with **Replace** in the file manager no longer replaces a system folder that is a link, such as `/bin` ([#278](https://github.com/manasseh-fikadu/bield/issues/278)).
- Bield no longer stops at startup with `database is locked` when deleting old history takes longer than 5 seconds, as it could after a reboot of the machine.
- Deleting old history, once an hour, no longer reads whole tables, which could keep Bield from saving a check's result, a health score or a minute of metrics on a busy disk. Bield adds four indexes to its database when it starts, which needs no action from you.

## 0.12.0 - 2026-12-22

This release adds local inference: Bield finds the model runners on your machines, such as Ollama, and serves their models at one OpenAI-compatible address. It's off until an admin turns it on, and needs agent 1.7.0. It also adds sign-in with OpenID Connect, AI usage and threads on Windows, HTTPS with your own certificate, and the network map in another dashboard. Bield adds a table and a few columns to its database when it starts, which needs no action from you.

### Added

- You can sign in to the dashboard with OpenID Connect and assign admin and viewer roles by group or subject. Tailscale sign-in remains the default.
- The Windows agent can show AI usage and live threads for Claude Code and Codex. Choose the Windows profiles to watch in `BIELD_SESSION_HOMES` and turn on **Watch** for the machine.
- Agent 1.7.0 finds the model runners on a machine, such as Ollama, vLLM and llama.cpp's server, with their models, and on Linux the systemd units of runners that are stopped, while finding them is turned on. It reports them to Bield at most every minute, with no process arguments, keys or model files. With finding off, or with an older Bield, it asks no port anything and sends what 1.6.0 did.
- The Windows agent finds model runners too, the same way, and `agent.ps1 -InferencePrint` shows what it would send. It has no stopped runners or Docker container names.
- Set `BIELD_TLS_CERT_FILE` and `BIELD_TLS_KEY_FILE` to serve HTTPS with your own certificate on Bield's tailnet name, including on Headscale ([#235](https://github.com/manasseh-fikadu/bield/issues/235)).
- An **Inference** page lists the model runners the agents find and their models, with whether each is loaded, its type and size, and how Bield reaches it. **Find local model runners** in Settings, Inference, turns finding them on for the whole tailnet ([#217](https://github.com/manasseh-fikadu/bield/pull/217)).
- Bield's `/v1` is an OpenAI-compatible address for every model on the tailnet: `GET /v1/models`, and chat, completions and embeddings, streamed or not, sent on to a machine that has the model. Clients use an API token as their key, and `model@machine` picks the machine. Bield keeps no prompt or reply. [Local inference](https://manasseh-fikadu.github.io/bield/docs/inference/) has the limits ([#216](https://github.com/manasseh-fikadu/bield/pull/216), [#219](https://github.com/manasseh-fikadu/bield/pull/219)).
- **Check for updates** in Settings, General, looks for a newer release right away, for admins, instead of waiting for the next check. Bield asks GitHub at most once a minute however often it's clicked, and not at all with **Check for new releases** off. `POST /api/update-check` does the same.
- The machine Bield runs on can have an agent to find its model runners, while finding them is turned on. Before, Bield only let an agent there read AI usage ([#223](https://github.com/manasseh-fikadu/bield/issues/223)).
- The **Inference** page shows Bield's OpenAI-compatible `/v1` address, with a copy button and where to get an API token for it, and how many requests Bield sent each model in the last hour and how many failed. `GET /api/inference` returns the address as `baseUrl` ([#224](https://github.com/manasseh-fikadu/bield/issues/224)).
- Another dashboard, such as Home Assistant, can show the network map in a frame, at `/embed/map`, in a light or a dark theme. An admin lists the sites that may in Settings, General. It's off by default, and no other page can be framed. [The guide](https://manasseh-fikadu.github.io/bield/docs/pages/#the-map-in-another-dashboard) sets it up ([#221](https://github.com/manasseh-fikadu/bield/issues/221)).

### Changed

- Bield looks for a newer release every 6 hours, up from twice a day.

### Fixed

- On Windows a slow process owner lookup no longer holds up the agent's heartbeats. A process can appear without its user until a later heartbeat.
- Setup's Docker and Tailscale permission hints now name `bield` (`sudo usermod -aG docker bield` and `sudo tailscale set --operator=bield`) instead of `$USER` ([#222](https://github.com/manasseh-fikadu/bield/issues/222)).
- Adding Bield to the Home Screen on an iPad or iPhone now shows the Bield icon and name ([#247](https://github.com/manasseh-fikadu/bield/issues/247)).
- DNS checks in embedded mode could time out even when the name server was working. Bield now sends UDP queries without a TCP length prefix.
- Bield can list systemd units, and alert on failed ones, when the machine it runs on has a systemd older than 251, such as Ubuntu 22.04's. Before, asking about any watched or failed unit gave an error, and Bield opened a "systemd units keeps failing" alert ([#237](https://github.com/manasseh-fikadu/bield/issues/237)).
- The Agents page shows the version of an agent on the machine Bield runs on, with buttons to update and revoke it, and the install dialog there says when the agent is reporting instead of waiting forever ([#238](https://github.com/manasseh-fikadu/bield/issues/238)).
- The Files page opens on a machine whose home folder is `/`, such as a NAS or a chrooted SFTP server, instead of showing "Internal Error". A home folder of `/srv`, `/opt` or `/tmp` had the same problem ([#251](https://github.com/manasseh-fikadu/bield/issues/251)).
- In Docker, Bield's log no longer points to the setup page at `http://127.0.0.1:4700`, which doesn't open from outside the container. It gives only the login link, unless you set `BIELD_SETUP_LISTEN` to publish the page ([#252](https://github.com/manasseh-fikadu/bield/issues/252)).

## 0.11.0 - 2026-12-17

This release adds Threads: the live sessions of Claude Code, Codex, OpenCode and Pi on your machines, which of them wait on you, an alert when one does, and Stop and Open for admins. It needs agent 1.6.0 with **Watch** on, on Linux or macOS; Windows machines have no threads. Threads hasn't been tried on macOS or with macOS's bash 3.2, nor with real Codex, OpenCode or Pi sessions: the agent has only read made-up test files (`agent/testdata/threads`). The database is unchanged.

### Added

- Agent 1.6.0 tells Bield which sessions of Claude Code, Codex, OpenCode and Pi are running on a machine whose AI usage is watched, and whether each is working, waiting or idle, with their titles, which only admins can see. The titles are the first text from a session that leaves the machine. With **Watch** off the agent sends what 1.5.1 did ([#175](https://github.com/manasseh-fikadu/bield/issues/175)).
- A **Threads** page lists those sessions on every watched machine, waiting on you first, with search and filters, and `GET /api/threads` returns them. The demo has threads in every state. [The guide](https://manasseh-fikadu.github.io/bield/docs/threads/) says what each tool shows ([#190](https://github.com/manasseh-fikadu/bield/issues/190), [#192](https://github.com/manasseh-fikadu/bield/issues/192), [#194](https://github.com/manasseh-fikadu/bield/issues/194)).
- A **Thread waiting on you** alert, on by default, for a question unanswered for 2 minutes, or a thread working with no activity for 10 minutes, which is how permission prompts show ([#193](https://github.com/manasseh-fikadu/bield/issues/193)).
- Admins can **Stop** a thread, with SIGTERM over SSH, and force it with SIGKILL if it's still running ([#199](https://github.com/manasseh-fikadu/bield/issues/199)), and **Open** one that runs in tmux, in the browser terminal at its pane ([#200](https://github.com/manasseh-fikadu/bield/issues/200), [#202](https://github.com/manasseh-fikadu/bield/issues/202)).
- `bield threads` and `bield threads stop`, and the `threads` and `threads_stop` MCP tools ([#201](https://github.com/manasseh-fikadu/bield/issues/201)).

## 0.10.2 - 2026-12-16

This release adds an agent for Windows, with commands that install and remove it, and opens the desktop of a Windows Home machine through TightVNC. The Windows agent has only run on Windows Server in CI, and the desktop through VNC hasn't been tried on a real Windows machine yet. Bield adds a table to its database when it starts, which needs no action from you.

### Added

- An agent for Windows, `agent/agent.ps1`, which sends the same heartbeat as `agent.sh` from Windows PowerShell 5.1, with nothing to install. `-Print` shows what a machine would send ([#162](https://github.com/manasseh-fikadu/bield/issues/162)).
- **Add agent** and a Windows machine's page show a PowerShell command that installs the agent there, as a scheduled task that runs it as SYSTEM from boot, and the Agents page shows the command that removes it. Both need PowerShell as administrator, and **Install over SSH** and **Uninstall** work on Windows machines too. They've run on Windows Server in CI, but not yet on a real Windows 10 or 11 machine ([#162](https://github.com/manasseh-fikadu/bield/issues/162)).
- Bield opens the desktop of a Windows Home machine, which can't host Remote Desktop, through TightVNC listening only on the machine, over SSH. An admin saves TightVNC's password once, on the Desktop card or with `bield desktop vnc`, and Bield never shows it again. Bield doesn't connect while the VNC port is open to other addresses. [The guide](https://manasseh-fikadu.github.io/bield/docs/desktop/#windows-home-tightvnc) sets TightVNC up. It hasn't been tried on a real Windows Home machine yet ([#163](https://github.com/manasseh-fikadu/bield/issues/163)).

### Changed

- The Desktop card of a Windows machine says that Windows Home can't host Remote Desktop, which the desktop needs, and that it takes Windows Pro, Enterprise, Education or Server. On Home the card used to say only that Remote Desktop wasn't answering ([#163](https://github.com/manasseh-fikadu/bield/issues/163)).

## 0.10.1 - 2026-12-15

This release logs in to Windows machines over SSH, for the terminal, the file manager and VS Code in the browser. The agent and the database are unchanged.

### Added

- Bield logs in to Windows machines over SSH, through Windows's own OpenSSH Server, for the terminal and the file manager. The SSH access card shows the PowerShell commands that turn on OpenSSH Server and add Bield's key, for an administrator's account or any other. Bield runs Windows PowerShell there, and a folder downloads as a `.zip` ([#161](https://github.com/manasseh-fikadu/bield/issues/161)).
- VS Code in the browser works on Windows machines too, on x86-64. code-server listens on a port of `127.0.0.1` there, since Windows OpenSSH can't forward sockets, with a new token and certificate for each start, so other users of the machine can't use it or stand in for it ([#161](https://github.com/manasseh-fikadu/bield/issues/161)).

### Fixed

- Git, GitHub, JSON, npm and other extensions that VS Code comes with load as soon as you trust the home folder. The first time you opened it, they stayed off until you reloaded the page ([#169](https://github.com/manasseh-fikadu/bield/issues/169)).

## 0.10.0 - 2026-12-11

This release opens a Windows machine's desktop in the browser, through its Remote Desktop and Apache Guacamole's guacd. It's off until you run guacd next to Bield and set `--guacd`. It hasn't been tried on a real Windows machine yet. The agent and the database are unchanged.

### Added

- Admins can open a Windows machine's desktop in the browser, through its Remote Desktop and Apache Guacamole's guacd, which runs next to Bield and is set with `--guacd`. It needs no SSH, and signs in with an account on the machine, which Bield doesn't keep. Windows Pro, Enterprise, Education and Server only ([#117](https://github.com/manasseh-fikadu/bield/issues/117)).

### Changed

- Updated golang.org/x/net to v0.64.0, which fixes [GO-2026-7051](https://pkg.go.dev/vuln/GO-2026-7051), and golang.org/x/crypto to v0.60.0.

## 0.9.1 - 2026-12-09

This release tells admins when a newer Bield is out, and lets them install it from Bield on a machine set up with the install script. To get the button, run the install command once more. The agent and the database are unchanged.

### Added

- Bield tells admins when a newer release is out, with a banner on every page that links to what changed. It asks GitHub twice a day, which **Check for new releases** in the settings turns off ([#152](https://github.com/manasseh-fikadu/bield/issues/152)).
- On a machine set up with the install script, the banner's **Install** button upgrades Bield in place, and so does `bield upgrade --yes`. The install script now sets up `bield-upgrade`, a root service that installs the latest release when Bield asks, with a backup first, so run the install command once more to get it. Docker and the release archives show how to upgrade instead ([#152](https://github.com/manasseh-fikadu/bield/issues/152)).

### Changed

- Updated the Tailscale library (tailscale.com) to v1.106.2, and the SQLite driver (modernc.org/sqlite) to v1.64.0.

## 0.9.0 - 2026-12-07

This release lets a device stop alerting when it misses pings, reads Antigravity on macOS, and fixes the network map in host mode, container logs and the activity filters. It comes with agent 1.5.1, which the Agents page offers to update to; the Antigravity fixes need it. Bield adds a column to its database when it starts, which needs no action from you.

### Added

- A device's settings have an **Alert on missed pings** switch, so a laptop or phone that stays on the tailnet but stops answering while it sleeps doesn't alert. It's off for phones and tablets by default, so they no longer raise "doesn't answer pings" alerts unless an admin turns it on. `bield devices set --alert-pings` sets it from the command line ([#140](https://github.com/manasseh-fikadu/bield/issues/140)).

### Fixed

- In host mode, the network map now shows the machine's internet uplink and home relay when Headscale's DERP/STUN server runs on the same machine, including behind Docker's published ports. Bield can't mark its sockets, so Tailscale's netcheck bound its probes to the external interface, where replies from a server on the same machine never arrived. Without an exit node, the probes now take the machine's normal routes. With one, they stay on the external interface, so they still measure this machine's own uplink ([#141](https://github.com/manasseh-fikadu/bield/pull/141), thanks [@NKRACKER](https://github.com/NKRACKER)).
- A container's logs beside the Docker list no longer start over every five seconds, flashing "Loading logs…" each time. Scrolling up through a busy log now stops following at once, instead of being pulled back to the end by each new line, and with Wrap off the lines keep their width, so a long line read sideways doesn't jump back to the left edge ([#137](https://github.com/manasseh-fikadu/bield/issues/137)).
- The filters above the activity log keep each label on one line. "VS Code" no longer wraps and "Services and processes" is no longer cut off; when they don't fit, the row scrolls sideways ([#145](https://github.com/manasseh-fikadu/bield/issues/145)).
- Antigravity's usage is read on macOS, with agent 1.5.1. The machine's card said the agent couldn't read Antigravity's files, since the Python that comes with macOS can't open its conversations read-only when they have no `-wal` and `-shm` files next to them ([#139](https://github.com/manasseh-fikadu/bield/issues/139)).
- Antigravity's newer models, such as Gemini 3.8 Flash, the Gemini 4 models and Claude Opus 5.5, show by name and are priced, with agent 1.5.1. They showed as `antigravity-model-` and a number, which wasn't priced. A number the agent doesn't know takes the name other requests give it, and an effort level such as `-tiered` or `-thinking` is priced as its model ([#139](https://github.com/manasseh-fikadu/bield/issues/139)).
- Model prices come from LiteLLM's list of 2026-12-07. Gemini 4 Neon is priced now, and Gemini 4 Argon and Carbon cost $4 per million input tokens and $20 per million output tokens, up from $2 and $10.

## 0.8.1 - 2026-12-03

This release lets admins stop or restart what's using a machine, and shows what fills its disks, over the SSH access Bield already has. The agent and the database are unchanged.

### Added

- Stop or restart what's using a machine from **Running now** and the full list behind it: containers through Docker, systemd services with `systemctl` over SSH (with `sudo -n` when the SSH user isn't root), and processes with SIGTERM, then SIGKILL if that isn't enough. Bield checks a PID is still the process it saw before it signals it, asks twice before stopping itself, `tailscaled` or `sshd`, never stops PID 1, and keeps each action in the activity log. `bield services stop|restart` and `bield processes stop` do it from the command line and as MCP tools. See [Stopping what runs](docs/ssh.md#stopping-what-runs) ([#112](https://github.com/manasseh-fikadu/bield/issues/112)).
- A device's page lists its **Disks**: every file system with how full it is, its free space and its inodes. Admins open one to see which folders fill it, one level at a time with `du`, click down to the folder that grew, and open it in Files. On the file system with Docker's data, Docker's share shows too. `bield disk` and `bield disk usage` do the same from the command line. See [Disks](docs/ssh.md#disks) ([#133](https://github.com/manasseh-fikadu/bield/issues/133)).

### Changed

- The row of actions under a device's name now has **VS Code** and **Desktop** next to Terminal and Files, so you don't scroll past the stats to find them. Each opens from there once it's set up, and goes to its card until then ([#128](https://github.com/manasseh-fikadu/bield/issues/128)).

### Fixed

- Containers in **Running now** now show whether they're healthy and how long they've been up. The list looked them up by name, but a sample names them by their short ID.

## 0.8.0 - 2026-12-03

This release opens a machine's desktop in the browser: Linux on X11 or Wayland, a Mac, or a virtual desktop on a server with no screen, all over the SSH access Bield already has. The agent doesn't change. Bield adds a table for the machines whose desktop is turned on when it starts, which needs no action from you.

### Added

- Open a Linux machine's desktop in the browser, from its page: Bield starts x11vnc over SSH on the X11 desktop someone is logged in to, and shows it with noVNC, with scaling, paste, Ctrl+Alt+Del, full screen and a keyboard for phones. On a slow network, the machine scales its screen down to the view and the JPEG quality follows the link's speed. An admin turns it on for each machine first, at most two are open on a machine at once, and one closes after 15 minutes without a key or mouse. Nothing new listens on the machine's network. See [Desktops in the browser](docs/desktop.md) ([#74](https://github.com/manasseh-fikadu/bield/issues/74)).
- Open a Mac's desktop in the browser too, through Screen Sharing over SSH. You sign in with an account on the Mac, whose password the browser encrypts for the Mac, so Bield never sees or keeps it ([#74](https://github.com/manasseh-fikadu/bield/issues/74)).
- Open a virtual desktop on a server no one is logged in to, with a terminal and a browser: Bield installs TigerVNC's Xvnc, IceWM, xterm and Firefox over SSH, starts it on the first open, and keeps it running between visits until an admin stops it. The device's page shows how much memory it uses, and removing it uninstalls only what Bield installed. Nothing listens on the network ([#74](https://github.com/manasseh-fikadu/bield/issues/74)).
- Open Wayland desktops too: sway, Hyprland and other wlroots desktops through wayvnc, GNOME through its own Desktop Sharing, and KDE Plasma through KRdp, which Bield starts on the machine's loopback with a one-time password. GNOME and KDE speak RDP, which the browser handles with IronRDP in WebAssembly, and Bield makes the TLS connection to the desktop through SSH in the browser's place. Bield reads GNOME's Desktop Sharing password over SSH and doesn't keep it ([#74](https://github.com/manasseh-fikadu/bield/issues/74)).

## 0.7.2 - 2026-11-16

This release fixes SSH access to the machine Bield runs on, when Bield was installed with the install script. The agent and the database are unchanged.

### Fixed

- On a machine installed with the install script, the SSH card offered to authorize `bield`, an account with no login shell, and then said **Connected** while the terminal and files failed with `packet too long`. The card now explains that you set up access as your own user, Bield refuses to authorize an account with no login shell, and a machine whose account can't run commands shows as failing, with what its shell said, in the card and in the file manager ([#105](https://github.com/manasseh-fikadu/bield/issues/105)).

## 0.7.1 - 2026-11-13

This release reads more AI tools, counts the ones it read before more exactly, and adds budgets for them. It comes with agent 1.5.0, which the Agents page offers to update to; the new tools and the fixes need it. The agent reads each machine's files again once after the update. There is no database change.

### Added

- AI usage reads Gemini CLI, Grok, Muse and Antigravity too, with agent 1.5.0. Antigravity needs Python 3 on the machine, since its conversations are in a binary format; the machine's card says so when it's missing. See [What the agent reads](docs/coding.md#what-the-agent-reads).
- AI usage reads OpenCode's JSON files from before it kept a database, and counts the calls a Claude Code session makes to an advisor model, under that model.
- Codex's ultrafast tier is priced at its own rates. It was priced as fast.
- Budgets for the AI tools, in **Settings**, **Alerts**, **AI usage budget**: in dollars or tokens, for every machine together or for each machine, over 24 hours, 7 days or 30 days. Bield warns at 80% of a budget and raises a critical alert once it's spent, and notifications send them as they do other alerts. The **AI usage** page shows how much of the budget is used. Nothing alerts until you set a budget.
- **Watch all** on the **AI usage** page turns on watching the AI tools for every machine that has an agent, and `bield ai watch` does the same. `bield ai unwatch --yes` turns it off on every machine.

### Changed

- A machine's **AI usage** card has every range the AI usage page has, from 24 hours to a year, in a list next to **Watch**, and your browser remembers the one you pick.

### Fixed

- A Claude Code reply that a resumed session or a forked sub-agent copied into another file counts once. It counted once in each file, about 0.7% too much on the machine it was tried on. Agent 1.5.0 reads each machine's files again once, to know which file counted what, and what an older agent sent stays as it was.
- A Codex request that was interrupted before Codex wrote its tokens down counts, when Codex's record of each request accounts for it.

## 0.7.0 - 2026-11-12

This release is about how traffic reaches your machines: Tailscale tags, a filter by route, an alert when a machine that was direct falls back to a relay, and a suggestion for a peer relay. It also measures routes better. The agent doesn't change, and Bield adds a table and a column to its database when it starts, which needs no action from you.

### Added

- Devices show their Tailscale tags, all of them: on the Devices page, on a device's page, and in `bield devices` and `bield devices show`. Pick one tag in the Devices page's **Tag** list or with `bield devices --tag server`. The command palette finds a device by its tags too. Bield only shows tags. You set them in Tailscale.
- Pick the devices Bield reaches one way, directly, through a DERP relay or through a peer relay, in the Devices page's **Route** list or with `bield devices --path derp`.
- An alert when a device that was direct is reached through a relay: after five pings in a row through a DERP server or a peer relay, for a device that was direct in the last week. It resolves once the device is direct again. It's on for servers and off for everything else, which the device's **Alert when relayed** switch and `bield devices set --alert-relayed` change, and **Relayed connection** in Settings turns it off for every device. A device's page says when Bield last reached it directly. Bield adds a table for that when it starts, which needs no action from you.
- A **Peer relay** page for the devices Bield reaches through DERP. It suggests a machine of yours to be a [peer relay](https://tailscale.com/kb/1591/peer-relays) for them, which is often faster than Tailscale's shared DERP servers: a computer Bield reaches directly, best a server at a public address. It gives the command to run on that machine and the grant to add to your tailnet policy file, which you can't do from Bield, and says that Bield only sees its own connections, so it can't tell whether the relay will help the devices reach each other. The Devices page and a device's page link to it when devices are on DERP, and `bield relay` prints the same. It doesn't show on Headscale, which has no released support for peer relays yet.

### Fixed

- A device that Bield reaches directly or through a peer relay no longer shows as relayed through DERP. Bield pings each device once a minute, and a connection that has been quiet since answers the first ping through DERP while Tailscale finds the direct or peer relay path again. Bield now pings again for a few seconds while the answers come through DERP, as `tailscale ping` does.

## 0.6.1 - 2026-11-11

This release fixes how VS Code in the browser looks while it loads the first time. The agent doesn't change, and there is no database change.

### Fixed

- VS Code no longer says "The editor failed to load" while it's still loading. Its first load over a relayed connection takes longer than the 10 seconds VS Code waits, so Bield's editor port has it say it's loading, and shows the failure only after two minutes. The activity log also names the machine Bield runs on one way for its editor, and the editor's port sends each of its security headers once.

## 0.6.0 - 2026-11-11

This release adds VS Code in the browser: Bield installs code-server on a machine over SSH and opens it in a tab of its own. The agent doesn't change, so there's nothing to update on your machines. Bield adds a table for the editors when it starts, which needs no action from you. If your tailnet policy only lets people reach port 443 of Bield, allow ports 4710 to 4799 too, where the editors are served.

### Added

- VS Code in the browser on a machine. An admin installs code-server on it from the machine's page, over SSH, and opens it in a tab of its own, or opens the folder they're in from the file manager. Bield checks the download against the SHA-256 it pins, code-server listens on a private socket on the machine, and it stops by itself after 30 minutes with no one connected. Each machine's editor is served on a port of Bield's own, from 4710 (`BIELD_EDITOR_PORTS`), so your tailnet policy has to let you reach those ports. Opening and closing it is in the activity log, and `bield editor` does it from the command line. See [VS Code in the browser](docs/vscode.md).

## 0.5.0 - 2026-11-11

This release adds scoped API tokens, so a tagged server, a CI job or an AI agent can use Bield's API, command line and MCP server, and lets `bield` join the tailnet by itself on machines without Tailscale. The agent doesn't change, so there's nothing to update on your machines. Bield adds a table for the tokens and a column to the activity log when it starts, which needs no action from you.

### Added

- Scoped API tokens, for machines no person is logged in to, such as a tagged server, a CI job or an AI agent that should have less access than you. An admin makes one in Settings, under API tokens, or with `bield tokens create`, with a role and an expiry of up to a year. Use it with `BIELD_TOKEN` or `bield connect <url> --with-token`, and `bield mcp` takes it too. A token never does more than the admin who made it can now, and it can't open terminals, make tokens or change who has access. Changes made with one are in the activity log with its name. See [API tokens](docs/cli.md#api-tokens).
- `bield` runs on machines without Tailscale, such as containers and CI runners: with an auth key in `BIELD_TS_AUTHKEY`, it joins the tailnet itself for the length of a command. See [Machines without Tailscale](docs/cli.md#machines-without-tailscale).

## 0.4.0 - 2026-11-10

This release adds an MCP server for AI agents and fixes installing the agent on machines whose login has no systemd session. The agent itself doesn't change, so there's nothing to update on machines where it already runs. There is no database change.

### Added

- `bield mcp`, an MCP server for AI agents such as Claude Code, Codex and Cursor. Its tools are made from the command line's commands, with the same roles. It is read-only unless you start it with `--allow-changes`, and the activity log says *with MCP* for the changes it makes. See [MCP server for AI agents](docs/mcp.md).

### Fixed

- Installing the agent failed with "Failed to connect to user scope bus" on machines where the login has no systemd session, such as DietPi over Dropbear, leaving a machine that sent one heartbeat and then went quiet. As root the agent now installs as a system service, which also keeps running after you log out. Other users get their running systemd found for them, or a message that says what to do before anything has changed on the machine.
- The agent installer stopped with an error at the very end when `USER` wasn't set.

## 0.3.0 - 2026-11-07

This release adds a command line. The agent doesn't change, so there's nothing to update on your machines. Bield adds a column to the activity log when it starts, which needs no action from you.

### Added

- A command line for people, scripts and AI agents. `bield connect` saves where Bield is, and then `bield status`, `bield devices`, `bield alerts ack 5`, `bield docker restart nas web --yes`, `bield files put` and the like do what the web app does, with the same roles. There is nothing to log in to: Bield sees who you are through Tailscale. Every command takes `--json`, never asks a question, and exits with a code that says what went wrong. See [The command line](docs/cli.md).
- The activity log says when a change came from the command line: *by alice@example.com with the CLI*.
- `GET /api/snapshot`, the first event of the stream as plain JSON, for callers that don't hold a stream open.

### Changed

- A snapshot, and the first one a stream sends, now includes a change made a moment ago, instead of the one from up to a second before.

### Fixed

- A page that connected while Bield was still starting could be sent its first snapshot twice, since Bield built it once for the request and again when it finished starting.

## 0.2.1 - 2026-11-07

This release renames coding usage to AI usage and fixes how its card looks. The agent doesn't change, so there's nothing to update on your machines.

### Changed

- Coding usage is now called AI usage, since Claude Code, Codex and the others get used for more than code. The machine's page has a link under its name, with the cost and how many sessions are live, that jumps down to the card, which sat out of sight at the bottom.
- A session that is going now says Live on the right of its row. It had a white lamp next to the tool's own dot, and Codex's dot was the same white. A tool's color is a square now and a lamp always means a status, and Codex is green.

### Fixed

- On the machine Bield runs on, the AI usage card kept saying Install the agent after the agent was installed and reporting. It asks for the agent only until the first numbers arrive.

## 0.2.0 - 2026-11-07

This release adds what your coding tools use on each machine. Update the agent from its page in Bield, to get the new one (1.4.0), and turn coding usage on for the machines you want it from.

### Added

- Coding usage: what Claude Code, Codex, OpenCode and Pi used on each machine, as tokens, an estimate of what the same tokens would cost on the model makers' APIs, and the limits the tools report. It shows on a machine's page and on a new Coding page under Devices. An admin turns it on for each machine, and it needs the agent updated to 1.4.0, which reads the tools' session files and sends only counts, model names, times and project folder names.
- The machine Bield runs on can have an agent that reads only the coding tools, once an admin turns coding usage on for it.

### Changed

- Settings has a retention for coding usage, 365 days by default.

- Updated the Tailscale library (tailscale.com) to v1.104.4.

### Security

- Updated klauspost/compress to v1.20.2, for GO-2026-6865, a panic on two-block frames.

## 0.1.1 - 2026-11-05

This release fixes what an outside review of v0.1.0 found. Update the agent from its page in Bield, to get its fix.

### Security

- An open terminal closes within 10 seconds of its admin losing the role. It used to stay open until the tab closed.
- Viewers no longer see Docker's error from starting a container, which can quote its command and paths on the machine.

### Fixed

- Saving in the file editor can't empty the file when the save fails. The editor has the whole text before it touches the file.
- The agent (1.3.1) copes with a hostname that has a control character in it. Before, Bield refused every heartbeat from that machine.
- The Public URL setting counts as one of Bield's own names, so agent install commands and terminals work through it.

## 0.1.0 - 2026-11-04

The first release. Bield is a self-hosted control plane for the machines on your tailnet, in one binary or one container, with no passwords, because your tailnet is the login.

### Added

- Every machine on the tailnet on a live map, with how traffic reaches it and the round-trip time.
- CPU, memory, disk and network for each machine, measured by Bield on Linux or by a small bash agent, with charts for up to 90 days.
- Website, port and DNS checks, a ping of every device, and a health score.
- Alerts, with notifications to ntfy, Telegram, email, Discord, Slack and webhooks, and an activity log of who did what.
- Docker: containers, logs, stats, images, volumes and networks, and start, stop and restart.
- A terminal in the browser and a file manager, over SSH or Tailscale SSH.
- Admin and read-only viewer roles, decided by tailnet identity.
- Headscale support.
- `bield serve --demo`, a made-up tailnet to try it without one.
- Releases for Linux and macOS on amd64 and arm64, a Docker image and an install script.
