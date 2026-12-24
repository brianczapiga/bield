# Security policy

Bield opens shells, moves files and controls containers on every machine it manages, so a security bug in Bield can be a security bug on all of them. Thank you for reporting one privately.

## Report a vulnerability

Please don't open a public issue. Report it through GitHub instead: on the [Security tab](https://github.com/manasseh-fikadu/bield/security), choose **Report a vulnerability**. Include:

- what an attacker can do, and what access they need first (a device on the tailnet, a viewer account, a device running the agent, and so on)
- steps to reproduce it, or a proof of concept
- the Bield version (`bield version`) and how it's set up

What happens next:

- You'll get a reply within 7 days.
- We'll work out a fix and a disclosure date with you. The aim is a fixed release within 90 days of your report, sooner for serious problems.
- Once the fix is out, a GitHub security advisory publishes the details, with a CVE where one applies. It credits you, unless you'd rather not be named.

## Supported versions

Security fixes go into the latest release only, so upgrading is how you get them.

| Version | Gets security fixes |
| --- | --- |
| Latest release | Yes |
| Older releases | No |

## Scope

These are the kinds of problems we most want to hear about:

- Using Bield without the tailnet identity it expects, or with more rights than your role gives you (viewer versus admin).
- Running commands, reading or writing files, or controlling containers on a machine beyond what your role allows.
- Agent enrollment and tokens: posing as another device, or using a device's token for anything beyond reporting its metrics.
- The install script and the agent: any way for someone other than the user who installed them to run code through them.
- Secrets or tokens showing up in logs, the web UI or the API.

These are out of scope:

- Bugs in Tailscale, Headscale, Docker or the operating system that Bield doesn't make worse. Please report those to their maintainers.
- Admins doing things admins are allowed to do. Opening a shell on a managed machine is a feature.
- Missing hardening, such as a security header, without a way to exploit it.

## Threat model

Bield is a control plane for a tailnet: it logs in to your machines over SSH, so whoever controls Bield controls them. This is what it trusts, what it checks and what it leaves to you. It has had an outside review, and v0.1.1 fixes what that found. More eyes are welcome: if you try to break it, [report what you find](#report-a-vulnerability).

### Who can do what

- **The tailnet is the default login.** By default Bield listens only on the tailnet, and asks Tailscale who is on the other end of each connection. There are no passwords or cookies, and no header can change the answer. Someone Tailscale can't name is anonymous, and so are tagged devices, which belong to no one, and Bield's own machine in host mode, since any program there would otherwise act as its owner.
- **Optional [OpenID Connect](docs/configuration.md#openid-connect)** changes browser sign-in. Bield trusts the configured issuer and client, stores encrypted session credentials in SQLite and uses a secure HTTP-only cookie. Protect the encryption key separately. OIDC-only mode never treats the connecting machine as the dashboard user. In mixed mode, anyone who can use the Tailscale path can act as the connecting device's owner. In mixed mode, send a shared proxy to the extra HTTP listener. If you send it to the tailnet port instead, everyone behind it can act as the proxy machine's owner. API tokens issued by OIDC administrators keep their selected role through logout, session expiry and changes to the creator's access. Revoke them explicitly when offboarding a user. Only trust a proxy for login rate limiting if it overwrites incoming forwarding headers.
- **[Streamable HTTP MCP](docs/mcp.md#streamable-http)** is off by default. When enabled, `/mcp` checks the access token on each request. Someone removed from a group can keep the access granted by that group until their existing token expires, including admin access if enabled and scoped for writes. Use short-lived access tokens to limit that window.
- **API tokens** let machines sign in without a browser. An admin makes each one with a role and an expiry of up to a year, and Bield keeps only its SHA-256 hash (the token has 130 random bits after its `bield_` prefix). A request that sends one is that token's, from any device on the tailnet, and a token Bield doesn't know or that expired fails the request, so it never falls back to who Tailscale says is asking. Tokens created through Tailscale follow the maker's current explicit role. Any signed-in admin can revoke a token. Revocation blocks the next request and ends live streams within a minute. Tokens can't open terminals, list, make or revoke tokens, change who has a role or who can view Bield, or change the Public URL (which decides what pages Bield trusts), so a token can't make more of itself or act through a person's browser. Everything a token changes is in the activity log under its maker, with its name. A token is a bearer secret: anyone who has it and can reach Bield can use it until it's revoked or expires, and that includes anyone who reaches Bield through a proxy you put in front of it. **A viewer token reads. An admin token can do almost everything an admin can through the API, which includes writing files on every machine with SSH access**, and so getting a shell there and keeping it after the token is revoked. Treat a leaked admin token like a leaked admin device.
- **Anonymous and role-less callers** get the app's files, the health check, the install scripts for agents (with a code that works only on the machine it was made for), and nothing else. **Viewers** see the overview, with the secret fields left out: container environments, commands, check targets and the like are tagged and emptied for everyone but admins. **Admins** can do everything below.
- **An admin has a shell on every machine that has SSH access set up, as the user Bield logs in as.** Treat the admin list like sudoers. Bield doesn't try to confine admins, and the limits on what they can do (see below) are guard rails against mistakes and against what a page or a file could trick a browser into, not walls. Anyone who can use an admin's device, or run a program on it, can act as that admin.
- **Your Tailscale policy decides which devices can reach Bield on the tailnet.** If you [open a second port for a reverse proxy](docs/configuration.md#a-reverse-proxy-outside-the-tailnet), restrict it to the proxy. It carries plain HTTP, including cookies and API tokens. Terminate TLS at the proxy and protect the hop to Bield. The extra listener requires OIDC for browser sign-in. Bield never uses the proxy's Tailscale identity to enroll an agent or accept its reports.

### Optional monitoring endpoint

**[Prometheus metrics](docs/configuration.md#prometheus)** are off by default. Their independent access policy can expose node names, subnet prefixes and check names. A host or pod listener runs outside the tailnet over HTTP. Restrict ingress and encrypt traffic carrying credentials. The [source allowlist](docs/configuration.md#who-can-scrape-bield) checks the direct peer before authentication. With `none`, anyone connecting through an allowed proxy passes that check. The extra dashboard listener only serves metrics with `BIELD_METRICS_EXTERNAL_ENABLED=true`. It cannot use `tailscale` authentication. The dashboard and API restrictions above still apply to every other route.

### In the browser

- A request must name Bield itself in its `Host` header, so a page that points its own domain at Bield's address can't talk to it as your device.
- Anything that changes something needs the `X-Bield` header, which a page on another site can't send without Bield's permission, which it never gives. WebSockets, which browsers let any page open, must come from a page on Bield (their `Origin` is checked).
- Every response says `nosniff`, `Referrer-Policy: no-referrer` and `Cross-Origin-Resource-Policy: same-origin`. The app's pages have a strict `Content-Security-Policy`: scripts only from Bield itself and the one inline script that starts the app (by its hash, with no `unsafe-inline` or `unsafe-eval`), no plugins, no remote images, and `frame-ancestors 'none'`, so another site can't frame the terminal and click through it. The one exception is `/embed/map`, the network map with nothing on it but links that open a new tab: an admin can list the sites that may frame it, and an API token can't.
- Files from a machine are served from Bield's own address, so they get a CSP that runs no script, even in an SVG, and `nosniff`. The Markdown viewer builds its page from the text, with no raw HTML, and the Word viewer shows its document in a sandboxed frame.
- **VS Code** runs script that comes from the machine: code-server's own files and the extensions an admin installs. So each machine's editor is served on a port of its own (4710 and up), which a browser treats as an origin apart from Bield's and from every other machine's editor: it can't call Bield's API as the admin who opened it, read Bield's pages or reach another editor. Its port answers only to Bield's name with that port, for admins in person (API tokens are refused), and only to the editor's own pages and to links: its WebSockets must come from its own origin, and a request another page makes (`Sec-Fetch-Site` other than `same-origin` or `none`, apart from following a link to it in a tab) is refused. On the machine, code-server listens on a Unix socket in a folder only the SSH user can open, with no password, and the hub reaches it by forwarding the socket over SSH. Bield pins the SHA-256 of each code-server build and checks the download against it. See [VS Code in the browser](docs/vscode.md#who-can-use-it).

### Machines and agents

- A machine enrolls with an install command whose code works for an hour, on one machine, once. The agent gets a secret that works only from the machine it was made for, and Bield keeps only a hash of codes and secrets. An agent can report its metrics, and the counts from the session files of AI coding tools if an admin turned that on for its machine, and nothing else: it can't make Bield run or fetch anything. Those counts are tokens, model names, times and the name of a project's folder, never a prompt or a reply, and the agent only reads the home directories it's set up for.
- Everything a machine says is untrusted: heartbeats, file names, container names, process lists, log lines, the banner of an SSH server. Bield shows it as text, never as HTML, and limits its size and how often it comes (a few requests a second per machine, and a heartbeat is capped at 256 KiB).
- Commands over SSH are fixed `sh` scripts. A name, a path or a session is passed as an argument, in single quotes that every login shell reads the same (sh, dash, bash, zsh and fish), never joined into the script. The tests run names with quotes, newlines, a leading `-`, `$()`, backticks, backslashes and unicode through each of them. tmux session names and working directories are checked, since tmux reads `#` in them as a format.
- Bield pins a machine's SSH host key the first time it connects, and refuses to log in if it changes until an admin resets it. Its key lives in the data directory (mode 0600), and the line it adds to `authorized_keys` only works from Bield's own addresses.

### Files, Docker and what Bield reaches out to

- **Files** go over SFTP as the SSH user, so the machine's own permissions are the limit. Names that arrive from a request can't hold a slash or be `..`, and uploads are limited to 10 GiB a file. Deleting, copying, moving, renaming, archiving and searching treat a symlink as the link, not as the folder or file it points to, and system folders, the home folder and the ones above it can't be deleted or moved. Overwriting and editing a file does follow a link to the file it points to, as a shell would.
- **Docker** is reached through the machine's own socket over SSH. A container ID has to be 1 to 128 letters, digits, `_`, `.` or `-` and start with a letter or digit. Bield calls a fixed set of read endpoints (list, inspect, top, logs, stats, and the lists of images, volumes and networks) and can start, stop and restart a container. There's no way to send Docker anything else, so no create, exec or prune.
- **Checks and notifications** connect from Bield's machine to wherever an admin points them. That's the point of them, so loopback and private addresses are open. Link-local addresses are not (169.254.0.0/16 and fe80::/10, where clouds put their metadata services), nor are the well-known metadata names. A check keeps only a status line, never the body of what it fetched, it doesn't follow redirects, and what a server that isn't HTTP said isn't shown. A notification channel's test shows its admin up to 300 characters of an error reply, so a webhook can read a little of what answers on a private address. A name that an admin's own DNS points at a link-local address isn't caught, since an admin can reach it from a terminal anyway.

### The activity log

It records who did what and when: terminals opened, VS Code installed, updated, removed, opened, closed and stopped, files uploaded, edited, created, moved, copied, renamed, deleted and archived, files and container logs read (once for a file or container while it's being read, however many requests that takes), container actions, role and settings changes, API tokens made and revoked, checks, notification channels, SSH access and host keys (including a key pinned for the first time), and agents installed and revoked. File and container names appear with control characters written out, so a file can't make a line that no one wrote.

It doesn't record what was typed in a terminal, what was done in an editor or what a file held, or requests that were refused or failed. It isn't tamper-proof: admins can change how long it's kept, and anyone with the data directory can edit the database. It's there so admins can see what the others did, not to hold an admin to account against their will.

### What Bield doesn't defend against

- **A compromised Bield machine.** It holds an SSH key that can log in to every machine that has access set up, and the database with notification tokens, which isn't encrypted. Keep the data directory private (Bield creates it that way), and treat the machine like a bastion host.
- **A compromised admin account or device**, for the reason above.
- **Tailscale or Headscale itself**, and the machines' own SSH servers and operating systems.
- **A tailnet member who wants to make Bield slow.** The routes for agents have rate limits. The rest are for signed-in roles, which an admin gives out.
