# Configuration reference

Every flag and environment variable that Bield, its install script and its agent read. What admins change in the app is on [the Settings page](settings.md).

## The bield command

```text
bield serve         Run the Bield hub
bield admin         Add, remove and list admins and viewers
bield backup        Save a copy of Bield's data
bield healthcheck   Check that a running Bield answers (for Docker)
bield version       Print the version
```

`bield <command> -h` prints a command's flags. Bield writes its log to standard error, as text. There's no log level to set.

## bield serve

A flag wins over its environment variable, and the variable wins over the default. An empty variable counts as unset. A malformed `BIELD_PORT` only fails the start if `--port` doesn't replace it.

| Flag | Environment variable | Default | What it does |
| --- | --- | --- | --- |
| `--tailscale` | `BIELD_TAILSCALE` | `embedded` | How Bield joins the tailnet. `embedded` runs a node of its own inside Bield. `host` uses the `tailscaled` on this machine. See [Bield and Tailscale](tailscale.md). |
| `--hostname` | `BIELD_HOSTNAME` | `bield` | The name of Bield's node on the tailnet, and the first part of its MagicDNS name. Embedded mode only. |
| `--control-url` | `BIELD_CONTROL_URL` | Tailscale's | The control server that the embedded node logs in to, such as a [Headscale](headscale.md) server. It has to be an `http://` or `https://` address with a host and maybe a port, and no path. Bield refuses it in host mode, where `tailscale up --login-server` decides. |
| | `BIELD_TLS_CERT_FILE` | unset | PEM certificate chain for the node, leaf first. See [HTTPS](tailscale.md#https). |
| | `BIELD_TLS_KEY_FILE` | unset | Matching unencrypted PEM private key. Set both file paths together. |
| | `BIELD_HTTP_LISTEN` | unset | An extra IP address and port for a [reverse proxy](#a-reverse-proxy-outside-the-tailnet). Requires `BIELD_AUTH_MODE=oidc` or `both`. |
| `--setup-listen` | `BIELD_SETUP_LISTEN` | `127.0.0.1:4700` | Where the login page listens in embedded mode. It shows the login link until the node is on the tailnet, and a link to Bield after. Keep it on loopback, or anyone who reaches it can add Bield to their own tailnet. |
| `--port` | `BIELD_PORT` | `4700` | The port Bield serves on in host mode, on each of the machine's tailnet IPs. Embedded mode always uses 443 (80 without HTTPS). |
| `--data-dir` | `BIELD_DATA_DIR` | `~/.config/bield` | Where Bield keeps its data, listed under [the data directory](#the-data-directory). The default is `bield` in the user's config directory, which is `$XDG_CONFIG_HOME` if it's set, and `~/Library/Application Support` on macOS. |
| `--host-root` | `BIELD_HOST_ROOT` | `/` | The directory whose `proc/` and `sys/` Bield measures its machine from. Only for a container that mounts the host's under another path, such as `/host`. See [Docker](docker.md#measuring-the-host). |
| `--editor-ports` | `BIELD_EDITOR_PORTS` | `4710-4799` | The ports of Bield's tailnet name that [VS Code](vscode.md) is served on, one for each machine that has it, so each gets an origin of its own. A range such as `9000-9009`, or one port. It can't hold the port Bield is served on. |
| `--guacd` | `BIELD_GUACD` | | The address of guacd, Apache Guacamole's RDP proxy, on Bield's machine, such as `127.0.0.1:4822`, to open the desktops of [Windows machines](desktop.md#windows) through. Without it, Windows desktops say Bield needs it. |
| `--installed` | `BIELD_INSTALLED` | empty | How Bield was installed, which decides how it offers a newer release. The install script sets `script`, which shows an **Install** button that asks its `bield-upgrade` service (see [Upgrading from Bield](upgrading.md#from-bield)), and the Docker image sets `docker`. Empty shows how to upgrade by hand. |
| `--releases-url` | `BIELD_RELEASES_URL` | GitHub's | The page of Bield's releases, whose `/latest` Bield asks for the latest release, as the install script does. For a mirror. |
| `--admins` | `BIELD_ADMINS` | none | Logins to make Bield's first admins, separated by commas, along with the owner of Bield's node. Bield reads it only while it has no admins. See [Admins and viewers](tailscale.md#admins-and-viewers). |
| `--demo` | `BIELD_DEMO` | off | Run against a made-up tailnet. Takes `true` or `false`. See [Demo mode](demo.md). |
| `--demo-listen` | `BIELD_DEMO_LISTEN` | `127.0.0.1:4700` | Where the demo is served. |
| `--demo-devices` | `BIELD_DEMO_DEVICES` | `12` | How many machines the demo has, from 2 to 1000. |
| `--demo-days` | `BIELD_DEMO_DAYS` | `7` | Days of history the demo starts with, above 0 and up to 90. |
| `--dev-ui` | `BIELD_DEV_UI` | none | The address of a Vite dev server to proxy the web app to. For working on Bield, and only admins get it. `make dev` sets it. |

The Docker image sets `BIELD_DATA_DIR=/data`, and the install script sets it to `/var/lib/bield`.

### OpenID Connect

By default Bield asks Tailscale who opened the dashboard. To use your identity provider instead, register a confidential web client with the authorization code and refresh token grants. For the example below, register exactly `https://bield.example.org/auth/oidc/callback` as its redirect URI. Supply the client secret and encryption key separately through your secret manager.

```sh
BIELD_AUTH_MODE=oidc
BIELD_OIDC_PUBLIC_URL=https://bield.example.org
BIELD_OIDC_ISSUER=https://login.example.org/realms/ops
BIELD_OIDC_CLIENT_ID=bield
BIELD_OIDC_ADMIN_GROUPS='["/operators"]'
BIELD_OIDC_SESSION_TTL=24h
```

Only members of `/operators` can sign in with this configuration. To give another group read-only access, set `BIELD_OIDC_VIEWER_GROUPS` to a JSON array of group names. With no role mappings or explicit default, all OIDC sign-ins are denied.

| Environment variable | Meaning |
| --- | --- |
| `BIELD_AUTH_MODE` | `tailscale` (default), `oidc` for OIDC alone, or `both` to offer a choice. Demo mode only supports the default. |
| `BIELD_OIDC_PUBLIC_URL` | HTTPS origin of the dashboard, without a path. Open this address to sign in. |
| `BIELD_OIDC_TRUSTED_PROXIES` | Optional JSON array of direct proxy IP addresses, for example `["100.64.0.5"]`. Only these peers can supply a single client IP for login limits. Configure the proxy to overwrite `X-Forwarded-For` with the connection address. |
| `BIELD_OIDC_ISSUER` | Exact HTTPS issuer, including any realm path. |
| `BIELD_OIDC_CLIENT_ID`, `BIELD_OIDC_CLIENT_SECRET` | Bield's client credentials. |
| `BIELD_OIDC_TOKEN_ENCRYPTION_KEY` | A persistent base64-encoded 32-byte key. Generate it once with `openssl rand -base64 32`. Keep it separate from the database and its backups. Changing it invalidates stored sessions. |
| `BIELD_OIDC_SESSION_TTL` | Maximum session length from sign-in. Defaults to `24h`. Use `720h` for 30 days. Refresh does not reset this clock. |
| `BIELD_OIDC_OFFLINE_ACCESS_ENABLED` | Set to `true` to request `offline_access` with consent when the provider needs it to issue refresh tokens. Defaults to `false`. |
| `BIELD_OIDC_DEFAULT_ROLE` | `deny` (default), `viewer` (read-only) or `admin`. Applies to unmatched users only when both viewer lists are empty. Choosing `admin` gives those users shell-level access. |
| `BIELD_OIDC_GROUPS_CLAIM` | Top-level ID token claim. By default Bield reads `groups`, or `group` if absent. Accepts a string or an array of strings. |
| `BIELD_OIDC_ADMIN_GROUPS`, `BIELD_OIDC_ADMIN_SUBJECTS` | JSON arrays of group names or subject IDs. Any match grants admin. |
| `BIELD_OIDC_VIEWER_GROUPS`, `BIELD_OIDC_VIEWER_SUBJECTS` | JSON arrays. Any match grants viewer unless already an admin. If either list has entries, unmatched users are denied. Otherwise they get the default role. |
| `BIELD_MCP_ENABLED` | Enable [Streamable HTTP](mcp.md#streamable-http) on `/mcp` with `BIELD_AUTH_MODE=oidc` or `both`. Requires an OAuth access token. Defaults to `false`. |
| `BIELD_MCP_ALLOW_CHANGES` | Offer admin tools to admins with both `bield:read` and `bield:write`. Requires `BIELD_MCP_ENABLED`. Defaults to `false`. |

Match group names exactly, including case and any leading slash. Subjects are the issuer's `sub` values. Email addresses and tailnet ownership never grant an OIDC role. Make sure the provider includes the configured groups in ID tokens at sign-in and renewal.

Bield still joins the tailnet. If your proxy connects to Bield's tailnet port, use `oidc`. With `both`, people behind that proxy could sign in as the owner of the proxy machine. To keep Tailscale sign-in for direct connections, point the proxy at the [extra HTTP listener](#a-reverse-proxy-outside-the-tailnet) instead. Keep the setup page private.

By default, opening the dashboard on its tailnet name redirects your browser to the configured public URL. Alert links use that URL too. For VS Code, serve HTTPS on the same public hostname at each configured editor port. Forward that port to the matching listener with the original Host (including port), cookies and WebSocket upgrades. Each editor needs its own origin. Configure the proxy to accept only the public hostname on those ports. Editors on the public hostname require an OpenID Connect session. With `both`, a separate tailnet hostname still accepts Tailscale sign-in. If the two names are the same and `BIELD_HTTP_LISTEN` is set, editors require OpenID Connect.

Login allows a burst of ten attempts per client IP and refills one attempt every ten seconds. Without a trusted proxy setting, users sharing a proxy share its limit. If discovery is unavailable at startup, monitoring continues while Bield retries after one second, doubling the delay up to one minute.

The provider can end a session early. At the session deadline the browser starts authorization again, which may be automatic if the provider still has a sign-in session. Signing out of Bield ends the local session.

### A reverse proxy outside the tailnet

Bield can listen on a second address for a reverse proxy. For a proxy on the same machine, add this to the [OpenID Connect](#openid-connect) configuration above.

```sh
BIELD_HTTP_LISTEN=127.0.0.1:8080
```

| `BIELD_AUTH_MODE` | Dashboard on the tailnet | Dashboard on the extra HTTP listener |
| --- | --- | --- |
| `tailscale` (the default) | Tailscale | Can't be enabled |
| `oidc` | OpenID Connect | OpenID Connect |
| `both` | Tailscale or OpenID Connect | OpenID Connect |

With `both` and the extra listener enabled, open Bield's [HTTPS address on the tailnet](tailscale.md#https) to choose how to sign in. Choosing OpenID Connect takes you to the public URL. The extra listener never uses Tailscale to sign you in, even if your address belongs to a machine on the tailnet.

Have the proxy serve HTTPS at `BIELD_OIDC_PUBLIC_URL` and forward requests to `http://127.0.0.1:8080`. Keep the original `Host`, including the port if it isn't 443, and forward WebSocket upgrades. The listener only answers to the public name. It serves plain HTTP, even if you set certificate files for the tailnet.

By default everyone behind the proxy shares one sign-in limit and one MCP limit. One busy client can use up the allowance for everyone. Have the proxy overwrite `X-Forwarded-For` with the client's address. Then list the proxy addresses Bield sees so each client gets its own limits. For the local proxy above, set this on Bield.

```sh
BIELD_OIDC_TRUSTED_PROXIES='["127.0.0.1"]'
```

Only list proxies that overwrite the header. Bield uses the forwarded address for rate limits alone.

In Kubernetes, `0.0.0.0:8080` listens on every IPv4 interface in the pod. Restrict access to the proxy with a NetworkPolicy and protect the connection between the two. Anyone who can reach that port can reach the dashboard, use a Bield API token or connect to [MCP](mcp.md#streamable-http) if you've enabled it. MCP requires an OAuth access token on either listener. Your tailnet policy doesn't cover that connection.

Bield still joins the tailnet and serves the app there. Agents need a direct tailnet connection so Bield can check which machine is enrolling or reporting. While the extra listener is enabled, Bield uses its tailnet address in agent commands and scripts even if you've set a Public URL in Settings. The setup page and the ports for VS Code stay where they were.

Leave `BIELD_HTTP_LISTEN` unset to serve the app only on the tailnet. Bield refuses the extra listener in demo mode or with the development UI.

## bield admin, backup and healthcheck

| Command | Flag | Environment variable | What it does |
| --- | --- | --- | --- |
| `bield admin` | `--data-dir` | `BIELD_DATA_DIR` | Where the database is. It works while Bield is running. |
| `bield backup` | `--data-dir` | `BIELD_DATA_DIR` | Where the data is. |
| `bield healthcheck` | `--setup-listen` | `BIELD_SETUP_LISTEN` | The login page's address, as `bield serve` got it. |

The subcommands of `bield admin` are in [Admins and viewers](tailscale.md#admins-and-viewers), and `bield backup` is in [Upgrading, backups and rolling back](upgrading.md#backing-up).

## The command line

The commands that talk to a running Bield (see [The command line](cli.md)) read these.

| Variable | What it does |
| --- | --- |
| `BIELD_URL` | Where Bield is, if `--url` isn't given. Without either, the address `bield connect` saved. |
| `BIELD_TOKEN` | An [API token](cli.md#api-tokens) to send, which Bield acts on instead of who Tailscale says is asking. It beats a token `bield connect --with-token` saved. |
| `BIELD_TS_AUTHKEY` | An auth key, for a machine without Tailscale: `bield` joins the tailnet itself for the run (see [Machines without Tailscale](cli.md#machines-without-tailscale)). |
| `BIELD_TS_STATE_DIR` | Keeps that node's state, so later runs are the same node. Without it, each run is an ephemeral node that logs out at the end. |
| `BIELD_TS_HOSTNAME` | The node's name, `bield-cli` by default. |
| `BIELD_CONTROL_URL` | The control server for that node, for Headscale. |
| `NO_COLOR` | Leaves color out of the tables, as `--no-color` does. |

## Variables that Tailscale and the system read

These aren't Bield's, but Bield's behavior depends on them.

| Variable | What it does |
| --- | --- |
| `TS_AUTHKEY` (or `TS_AUTH_KEY`) | An [auth key](https://tailscale.com/kb/1085/auth-keys) or a Headscale pre-auth key. The embedded node uses it to log in without a link, but only while it has no saved node. After that, the variable does nothing, so it can go. |
| `TS_CONTROL_URL` | The control server of the embedded node, if `--control-url` isn't set. |
| `TS_NO_LOGS_NO_SUPPORT` | Set to `true` to stop the embedded node from uploading its logs to Tailscale. |
| `DOCKER_HOST` | Where Bield finds Docker on the machine it runs on. Only `unix://` addresses work. The default is `/var/run/docker.sock`. |
| `XDG_RUNTIME_DIR` | Where Bield finds the systemd session of the user it runs as, to watch that user's units. Without a session bus there, Bield watches system units only. |

## The data directory

| Path | What it holds |
| --- | --- |
| `bield.db`, `bield.db-wal`, `bield.db-shm` | The database: settings, roles, history, alerts, the activity log, and the secrets of notification channels. |
| `bield.db.bak` | The database as it was before the last upgrade that changed it. |
| `tailscale/` | The embedded node's identity. |
| `ssh/id_ed25519` | Bield's SSH key. |
| `backups/` | Backups that the install script saves before an upgrade. |

If the directory doesn't exist, Bield creates it so that only its own user can read it. It holds keys and secrets, so keep it that way. See [Upgrading, backups and rolling back](upgrading.md).

## The install script

`install.sh` reads these from its environment. Put them after `sudo`, which drops any that come before it. Bield's own settings from the list are saved in `/etc/bield/bield.env` the first time, and any other `bield serve` variable can go in that file too, one `NAME=value` per line. The script refuses values with spaces, quotes, backslashes or `$`, and systemd's rules for environment files apply to anything you add by hand.

| Variable | What it does |
| --- | --- |
| `BIELD_VERSION` | The release to install, such as `v0.1.0`. The default is the latest. |
| `BIELD_TAILSCALE` | `embedded` (the default) or `host`. |
| `BIELD_HOSTNAME` | The name of Bield's node, in embedded mode. |
| `BIELD_CONTROL_URL` | The address of a Headscale server, in embedded mode. |
| `BIELD_ADMINS` | Logins to make the first admins. |
| `TS_AUTHKEY` | An auth key, so Bield joins the tailnet without a login. |
| `BIELD_RELEASES_URL` | Where releases are downloaded from, if you mirror them. The default is the project's GitHub releases. Not saved in `bield.env`. |

More in [Installing Bield](install.md#the-install-script).

## The agent

The agent reads a file of `NAME=value` lines, which `~/.config/bield-agent/env` is unless `BIELD_AGENT_CONF` names another path. The install command writes it, so you rarely edit it. See [The agent](agent.md).

| Setting | Default | What it does |
| --- | --- | --- |
| `SERVER_URL` | none | Bield's address, such as `https://bield.example.ts.net`. Required. |
| `SECRET` | none | The agent's own secret, which it got when it enrolled. Required, and kept in a file only its user can read. |
| `INTERVAL` | `15` | Seconds between heartbeats. |
| `BIELD_SESSION_HOMES` | the agent's home | Home directories that the agent reads the AI tools' sessions in ([AI usage](coding.md)), separated by spaces, such as `/home/alice /root`. On [Windows](agent.md#choosing-whose-sessions-to-read) use a semicolon, as in `C:\Users\Alice;C:\Users\Bob`. It only reads them while an admin has turned AI usage on for the machine. The install command keeps it when you update. |
| `SESSIONS_INTERVAL` | `60` | Seconds between reading AI tool sessions. |
| `THREADS_INTERVAL` | `15` | Seconds between looking at which AI tool sessions are running. |
| `INFERENCE_INTERVAL` | `60` | Seconds between looking for model runners, while finding them is on ([AI usage](coding.md#what-it-sends)). The Windows agent reads it too. |
| `SESSIONS_DAYS` | `90` | How far back the agent reads AI tool sessions, by when a record was written. |
| `BIELD_AGENT_STATE` | `~/.local/state/bield-agent` | Where the agent remembers what it has read of the AI tool sessions, so it never reads a file twice. |

## For people working on Bield

| Variable | What it does |
| --- | --- |
| `BIELD_DEV_UI` | See `--dev-ui` above. |
| `BIELD_LOAD_DEVICES`, `BIELD_LOAD_DAYS`, `BIELD_LOAD_SECONDS` | How many devices (200) and days of history (7) `make load` runs Bield with, and how many seconds (30) it measures. See [Benchmarks](benchmark.md). |
