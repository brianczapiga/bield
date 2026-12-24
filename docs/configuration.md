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

## Prometheus

Scraping is off by default. Set `BIELD_METRICS_AUTH` explicitly to enable it. Scrape `/metrics` for all enabled metrics or `/metrics/bield` for Bield's own observations. The two return the same series unless you enable client passthrough. Scrape only one to avoid duplicates.

### Who can scrape Bield?

Every metrics path uses the same policy. Bield checks the **direct source IP** first, then applies **one authentication method**. When both checks are configured, both must pass. Dashboard roles, cookies and API tokens grant no metrics access.

| `BIELD_METRICS_AUTH` | Without `BIELD_METRICS_ALLOW_CIDRS` | With `BIELD_METRICS_ALLOW_CIDRS` |
| --- | --- | --- |
| Unset | Export disabled | Configuration error |
| `none` | Any caller that can reach the listener | An allowed address alone suffices |
| `static` | Valid bearer key | Allowed address and valid bearer key |
| `oidc` | Valid JWT for an allowed subject | Allowed address and valid JWT for an allowed subject |
| `tailscale` | Matching direct peer identity | Allowed address and matching direct peer identity |

Set `BIELD_METRICS_ALLOW_CIDRS` to a comma-separated list of IPv4 or IPv6 addresses and networks. A match against **any** entry passes the address check. A bare address allows a single host, equivalent to `/32` or `/128`. An unset or empty value applies no address filter. Malformed entries, empty items and networks with host bits set (such as `192.0.2.9/24`) prevent startup. Use `192.0.2.0/24` for the network or `192.0.2.9` for just that host.

Bield checks the connection it receives. It ignores `Forwarded`, `X-Forwarded-For` and dashboard proxy settings. If a proxy or Kubernetes source NAT changes the address, the allowlist checks the proxy or translated address. Anyone using that same address passes the same IP check. Use bearer authentication when the address alone cannot distinguish readers.

### Authentication and listeners

| Method | Credentials |
| --- | --- |
| `none` | Bield requests no credentials and does no identity lookup. Tailnet network policy still applies to connections over Tailscale. |
| `static` | Set `BIELD_METRICS_KEY` to a dedicated random secret. Send it as `Authorization: Bearer <key>`. |
| `tailscale` | Set `BIELD_METRICS_AUTH_TAGS` (such as `tag:prometheus`) or `BIELD_METRICS_AUTH_LOGINS`, or both. Use comma-separated lists. Bield asks WhoIs about the direct peer. Tagged nodes need a matching tag and untagged nodes need a matching login. Bield's own node is excluded. |
| `oidc` | Set `BIELD_METRICS_OIDC_ISSUER` to an HTTPS issuer, `BIELD_METRICS_OIDC_AUDIENCE` to an audience reserved for metrics, and `BIELD_METRICS_OIDC_SUBJECTS` to comma-separated subject IDs. Send a signed bearer JWT. Bield discovers keys in the background, answering scrapes with a 503 until the issuer responds, and verifies the signature, issuer, audience, expiry and subject. Configure the scraper to obtain and renew tokens. Opaque tokens are unsupported. |

By default the endpoint shares the tailnet dashboard listener and its Host checks. If you use [a reverse proxy outside the tailnet](#a-reverse-proxy-outside-the-tailnet), the extra HTTP listener returns 404 for these metrics unless you opt in. To scrape through the same HTTPS address as the dashboard, add these settings to your existing proxy configuration.

```sh
BIELD_METRICS_EXTERNAL_ENABLED=true
BIELD_METRICS_AUTH=static
BIELD_METRICS_KEY="${PROMETHEUS_SCRAPE_SECRET}"
```

Forward the original Host and Authorization headers. Both listeners use the same scrape policy. The proxy connection can use `static`, `oidc` or `none`. With `none`, anyone who can reach the proxy route can scrape unless you restrict access. The proxy address must match any configured CIDR list. Bield never uses WhoIs on this listener.

To serve metrics alone on another port, leave `BIELD_METRICS_EXTERNAL_ENABLED` unset and choose one option.

- Set `BIELD_METRICS_PORT=9090` for another port on Bield's tailnet node. This uses the same transport as the app. Use a free port outside the editor range.
- Set `BIELD_METRICS_LISTEN=127.0.0.1:9090` for a plain HTTP listener on the host or pod. This bypasses the tailnet and cannot use `tailscale` authentication. Binding to `0.0.0.0:9090` exposes metrics on every IPv4 interface. In Kubernetes, restrict ingress with a NetworkPolicy and protect bearer credentials in transit with a TLS proxy or encrypted network.

### Examples

**Address only on a host or pod.** This example accepts scrapes from two addresses without a key. Bind to an interface reachable by the scraper and restrict ingress. Use the source addresses Bield actually sees.

```sh
BIELD_METRICS_LISTEN=0.0.0.0:9090
BIELD_METRICS_AUTH=none
BIELD_METRICS_ALLOW_CIDRS=192.0.2.9,192.0.2.10
```

**Address and bearer key.** On the shared HTTPS listener, only a caller in one of these networks with the dedicated key can scrape. A valid key from outside both networks gets 403. A missing or incorrect key from inside gets 401.

```sh
BIELD_METRICS_AUTH=static
BIELD_METRICS_KEY="${PROMETHEUS_SCRAPE_SECRET}"
BIELD_METRICS_ALLOW_CIDRS=100.64.0.42/32,fd7a:115c:a1e0::42/128
```

**Direct Tailscale identity.** A machine can have permission to reach Bield over the tailnet without having permission to scrape. This example checks the scraper's identity through WhoIs and requires `tag:prometheus`. Prometheus sends no bearer token. The scraper can use either of its tailnet addresses.

```sh
BIELD_METRICS_AUTH=tailscale
BIELD_METRICS_AUTH_TAGS=tag:prometheus
BIELD_METRICS_PORT=9090
```

To restrict that tag to one IPv4 address as well, add `BIELD_METRICS_ALLOW_CIDRS=100.64.0.42`. A different node with the same tag gets 403. A connection over IPv6 also gets 403 unless you include its IPv6 address. To rely only on the tailnet address, use `none` with the address list and remove the tag setting. With `static` or `oidc`, even a tailnet peer must supply the bearer credential. A single listener cannot exempt tailnet clients from its authentication method.

### Prometheus scrape job

For static authentication on a shared HTTPS listener, put the matching key in a file mounted inside Prometheus and configure a scrape job.

```yaml
scrape_configs:
  - job_name: bield
    scheme: https
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/secrets/bield
    static_configs:
      - targets: ["bield.example.ts.net:443"]
```

The exporter limits authentication and collection together to four concurrent requests. It allows 10 requests per second with a burst of 20 across all callers. Invalid credentials count toward these limits. Rate and concurrency limits return 429 and 503 respectively, with `Retry-After: 1`. An Authorization header over 8 KiB returns 431. Use a single combined scrape for large fleets.

Scrapes read the latest observations without running probes. Names and subnet prefixes can reveal network topology. Keep secrets out of check names. Check targets and error details are omitted.

| Gauge | Meaning |
| --- | --- |
| `bield_tailnet_poll_success` | 1 when the last status poll succeeded. Failed polls omit node and route samples. |
| `bield_node_online` | Whether the control plane reports the node online. |
| `bield_node_last_seen_timestamp_seconds` | Last known connection time for an offline node, when available. |
| `bield_node_ping_success` | Whether the last ping received a reply. Omitted for offline nodes and results five minutes old or older. |
| `bield_node_ping_timestamp_seconds` | Time of the last ping attempt, including retained observations for offline peers. |
| `bield_route_primary` | One sample with value 1 for each visible primary assignment. A lost assignment removes the series. Use `absent_over_time(bield_route_primary{prefix="192.0.2.0/24"}[5m])` to detect a missing route. Actual forwarding needs a separate probe. |
| `bield_check_success`, `bield_check_duration_seconds`, `bield_check_timestamp_seconds` | Result, latency and start time of each active check's latest completed run. Paused and untested checks are omitted. |

## Tailscale client metrics

Bield can read [Tailscale client metrics](https://tailscale.com/docs/reference/tailscale-client-metrics) without a Bield agent or Prometheus server. On each participating peer, run `tailscale set --webclient` and allow Bield to reach it on TCP port 5252 in your tailnet policy. That port also serves the device web interface. Only allow callers you trust.

On Bield, enable collection and name the existing Tailscale tags of the peers to poll.

```sh
BIELD_TAILSCALE_METRICS_ENABLED=true
BIELD_TAILSCALE_METRICS_TAGS=tag:server,tag:router
BIELD_TAILSCALE_METRICS_INTERVAL=30s
```

Bield requests `/metrics` on port 5252 from visible online peers with **any** listed tag. At least one tag is required. Untagged peers and Bield itself are skipped. The interval defaults to 30 seconds and accepts 5 seconds to 24 hours. Collection is off by default. The device page shows the most recent client counters by path, total packet drops and current warning count when reported. Traffic covers the whole client since it started, including connections to other peers. Bield keeps these samples in memory.

### Optional passthrough

To include native counters and gauges in Prometheus, also configure [Prometheus](#prometheus) and set `BIELD_TAILSCALE_METRICS_PASSTHROUGH=true`. This is off by default. The collection tags select **sources**. `BIELD_METRICS_AUTH_TAGS` and `BIELD_METRICS_ALLOW_CIDRS` restrict **readers** of Bield’s exporter. Neither selects peers for collection.

| Path | Contents |
| --- | --- |
| `/metrics` | Bield observations plus enabled client samples |
| `/metrics/bield` | Bield observations only |
| `/metrics/tailscale` | Native client samples only |
| `/metrics/tailscale/<node_id>` | Native samples for one stable node ID |

All views share the configured metrics listener and access policy. The last two require passthrough. Native `tailscaled_*` samples keep their names and labels, with `bield_node_id` and `bield_node` added. Avoid collecting the same data directly and through Bield.

A scrape reads cached data. Bield polls up to eight peers at a time and publishes each result as soon as it arrives. If a round runs long, Bield refreshes reporting peers first and keeps queued peers ahead of retries. Failed or offline peers lose their samples on the next collection. Unrefreshed samples expire after two intervals. A known peer without fresh samples returns 503 on its individual path. Unknown IDs return 404. Other peers remain available. With collection enabled, Bield reports `bield_tailscale_scrape_success` and, after a successful read, `bield_tailscale_last_success_timestamp_seconds` even when passthrough is off.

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
