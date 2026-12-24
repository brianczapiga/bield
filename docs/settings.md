# Settings

**Settings** is for admins. It has eight tabs, and `/settings?tab=alerts` (or `notifications`, `units`, `retention`, `inference`, `access`, `tokens`) links to one. Each tab saves on its own, Bield uses a change at once, and every change is a line in the [activity log](pages.md#activity). Viewers don't see the page. If two admins edit at the same time, each save only writes the fields its admin changed.

Environment variables and flags are a separate thing. They set up how Bield starts, and they're in the [configuration reference](configuration.md).

## General

| Setting | Default | What it does |
| --- | --- | --- |
| Name | `Bield` | What this Bield is called. It's in the sidebar and in the title of every page, and notification messages say it. Up to 40 characters on one line, with no space at either end. |
| Public URL | empty | The address that people and agents reach Bield at, if it differs from Bield's own address on the tailnet, such as a name of your own that points at it. Bield answers to that host as well as to its own names, and writes it into the agent's install command and into the links in notifications. With the [extra HTTP listener](configuration.md#a-reverse-proxy-outside-the-tailnet) enabled, agent commands always use Bield's tailnet address. It doesn't change who a caller is: that still comes from the tailnet connection, or an [API token](#api-tokens) the request carries. Only a person can change it, not a token. Empty means Bield's own address on the tailnet. It takes a scheme, a host and maybe a port, such as `https://bield.example.ts.net`, and no path. |
| Sites that can show the map | none | The sites, such as a Home Assistant dashboard, that can show [the network map in a frame](pages.md#the-map-in-another-dashboard). One address per line, up to 20, each with a scheme, a host and maybe a port, such as `http://homeassistant.local:8123`, and no path, wildcard or IPv6 address. Only a person can change it, not a token. |
| Check for new releases | on | Bield asks GitHub every 6 hours which release is the latest, and shows admins a banner when there's a newer one, with what changed and how to install it. **Check for updates**, under the switch, looks right away. See [Upgrading from Bield](upgrading.md#from-bield). The request says nothing about your tailnet. |

The **First-run setup** card on this tab reopens [the setup](pages.md#first-run-setup).

## Alerts

Bield raises an alert when a rule's condition is true, and resolves it after the condition has been gone for a minute. Turning a rule off resolves its open alerts and hides the matching warning from the dashboard. The thresholds apply to every device unless [a device overrides them](#per-device-thresholds).

| Rule | Alert | Setting | Default | Severity |
| --- | --- | --- | --- | --- |
| Device offline | A device has left the tailnet. | Minutes offline before an alert (1 to 10080) | 10 | Warning |
| Relayed connection | A device that was direct is reached through a relay. | | | Warning |
| Key expiring | A device's Tailscale key is about to expire. | Days left before it does (1 to 365) | 14 | Warning, critical in the last 48 hours |
| Agent stopped | An [agent](agent.md) hasn't sent a heartbeat for 90 seconds. | | | Warning |
| Disk full | A device's disk is filling up. | Warning at, critical at (percent) | 85, 95 | Warning, then critical |
| Memory | A device uses most of its memory. | Threshold (percent) | 92 | Warning |
| CPU | A device has been busy for a while. | Threshold (percent), over minutes (1 to 60) | 90, 5 | Warning |
| Checks | A [check](pages.md#checks) keeps failing. | Failures in a row before an alert (1 to 100) | 2 | Critical, and warning for a device that doesn't answer pings |
| Containers | A Docker container on Bield's machine stopped unexpectedly. | | | Critical or warning, see below |
| Systemd units | A unit on Bield's machine failed, or a watched one isn't running. | | | Warning |
| Bield's own jobs | Something Bield gathers, such as the Tailscale status or Docker, keeps failing. | | | Warning |
| AI usage budget | The [AI tools](coding.md) used 80% of a budget, or all of it. | The [AI usage budget](#ai-usage-budget) card | no budget | Warning at 80%, critical at 100% |
| Thread waiting on you | A thread of Claude Code, Codex or OpenCode has asked a question 2 minutes ago, or any thread has been working with no activity for 10 minutes, which is how permission prompts show. | | | Warning |

All thirteen rules are on by default, and the AI usage budget raises nothing until you set a budget. A few details:

- A device only alerts when it's offline if it has been seen before and its **Alert when offline** switch is on. That switch is on for everything except phones and tablets.
- A device that is online but misses its pings alerts if its **Alert on missed pings** switch is on. It takes as many missed pings in a row, a minute apart, as the checks' failures before an alert. That switch is on for everything except phones and tablets, which can stay on the tailnet while they sleep and don't answer. With it off, the device's ping check still fails on the Checks page, and the device says it isn't answering pings without needing attention.
- A device alerts when it's relayed if Bield's last five pings to it, a minute apart, came back through a DERP server or a peer relay, it was direct at some point in the last week, and its **Alert when relayed** switch is on. That switch is on for servers only, since laptops and phones move between networks and some networks only let relays through. A device that has never been direct, such as one behind a strict NAT, doesn't alert. The alert stays open while the device is offline, and resolves a minute after a ping comes back direct. Bield only sees its own connection to each device, so two other machines can be relayed to each other while both are direct to Bield.
- Disk, memory and CPU alerts need measurements. Bield measures the machine it runs on if that's Linux, and every other machine needs [the agent](agent.md). The CPU figure is the average over the window you set.
- Container alerts are about the containers on the machine Bield runs on. A container that is unhealthy or restarting alerts as a warning. One that is dead, was killed for using too much memory, or exited with an error alerts as critical. One that exited cleanly (exit code 0, 130, 137 or 143) alerts as a warning only if its restart policy is `always` or `unless-stopped`, so a one-shot job that finishes doesn't alert.
- A thread is a live session of a coding tool on a machine whose [AI tools](coding.md) Bield watches. No tool writes down a permission prompt, and Pi doesn't write down its questions, so those show as a thread working with no activity: the alert says it "may be waiting", since a long command with no output looks the same. A finished turn never alerts. The alert names the tool, the machine and the project folder, not the thread's title; viewers get it without the folder, here and in the activity log, as they don't see project names elsewhere either. It resolves a minute after the thread has new activity, stops waiting, ends, or its agent stops reporting.
- A unit alerts as failed whether Bield watches it or not. A [watched unit](#watched-units) that is inactive also alerts.
- **Restore defaults**, on the Alerts and Retention tabs, puts that tab's values back. It doesn't save until you press **Save changes**.

### AI usage budget

The **AI usage budget** card, under the rules, sets what the [AI tools](coding.md#budgets) on your machines can use before an alert. Every budget is 0 by default, which is no budget.

| Setting | Default | What it does |
| --- | --- | --- |
| Over | 30 days | The time a budget is for: 24 hours, 7 days or 30 days, as the AI usage page counts them. 7 and 30 days are today and the days before it. |
| Time zone | your browser's | The zone the days start in, such as `Europe/Berlin`, for 7 and 30 days. If you empty the field, it's the zone Bield's machine is in. |
| Every machine together | 0 dollars, 0 million tokens | A budget for the AI tools on all the machines added up. Dollars are the API estimate the AI usage page shows, and tokens are the tokens processed. |
| Each machine | 0 dollars, 0 million tokens | The same, for each machine on its own. |

From the command line, `bield settings set aiBudget.cost=100 aiBudget.window=7d` sets them, with tokens as a whole number (`aiBudget.machineTokens=5000000`).

### Per-device thresholds

A device's page has an **Edit** button, which opens its settings: a display name, its type, notes (viewers can read them), the **Alert when offline**, **Alert when relayed** and **Alert on missed pings** switches, and thresholds for **Disk warning**, **Disk critical**, **Memory**, **CPU** and **Offline after**. A field you leave empty uses the setting above. A critical disk level below the warning one is raised to the warning one. The CPU window and the other thresholds aren't a device's to change.

## Notifications

Channels, reminders and quiet hours. See [Notifications](notifications.md).

| Setting | Default | What it does |
| --- | --- | --- |
| Remind every N hours | 0 (off) | Sends another message about an alert that is still open and not acknowledged. From 1 to 168. |
| Quiet hours | off | Holds messages back from a start time to an end time. Defaults to 22:00 until 07:00 when you turn it on. |
| Time zone | your browser's | The zone the quiet hours are in, such as `Europe/Berlin`. If you empty the field, it's the zone Bield's machine is in. |
| Still send critical alerts | on | Lets critical messages through the quiet hours. |

## Watched units

Bield lists the systemd units of the machine it runs on on the hub's page, and alerts when a watched one isn't running. Failed units always show, watched or not. The tab lists the services the machine has, with a search box, so you can pick from them. A unit is either a system unit, such as `ssh.service`, or one of the user Bield runs as, which Bield writes as `user:app.service` in the settings.

The default list is `ssh.service`, `sshd.service`, `docker.service`, `tailscaled.service` and `cron.service`. Bield leaves out the ones the machine doesn't have, since `ssh` is `sshd` on some systems.

This needs systemd, and for user units a running user session. On a machine without systemd, such as macOS or a container, the tab says Bield can't read systemd and the rule has nothing to do.

## Retention

Bield deletes history older than these limits within the hour. Shortening one asks you to confirm, because the deletion can't be undone.

| History | Default | Most | What it covers |
| --- | --- | --- | --- |
| Activity log | 30 days | 365 | Events, and resolved alerts with their notes. |
| Device history | 7 days | 90 | What devices used, and the round-trip times to them. |
| Check results | 7 days | 90 | Each result of every check, and the health score. |
| AI tools' usage | 365 days | 1095 | What [AI tools](coding.md) used, by the hour, and their sessions. |

Device history keeps the last 48 hours as measured and averages of 5 minutes and of an hour for the rest. The per-process breakdown (what used a machine's CPU) and what each container used are kept for 7 days at most, whatever you set. [Benchmarks](benchmark.md) says what 90 days costs.

## Inference

**Find local model runners**, off by default, has agents 1.7.0 and newer look for the model runners on their machines and report them, for the Inference page and Bield's `/v1`. Turning it off drops what they reported, and the agents stop asking. [Local inference](inference.md) has the rest.

## Access

Who can use Bield: the people with a role, and **Who can view**. It's the same as `bield admin` on the command line, and it's explained in [Admins and viewers](tailscale.md#admins-and-viewers). You can add a login as an admin or a viewer, change someone's role, or remove it. Bield always keeps one admin, and asks you to confirm before you demote yourself.

**Who can view** is `listed` by default, which means only people with a role. `tailnet` makes anyone who signs in from the tailnet a viewer.

The **Tailscale** card shows the mode Bield joined the tailnet in. It's read only, since it's set when Bield starts.

## API tokens

API tokens let a script, a CI job or an AI agent on a machine no person is logged in to, such as a tagged server, use Bield's API and the [command line](cli.md#api-tokens). Make one with a name, a role (viewer unless you pick admin) and how long it works: 7, 30, 90 or 365 days. Bield shows the token once, when you make it, and keeps only its hash, so copy it then.

The list shows each token's role, who made it, when it expires, and when and from which device it was last used. Tokens created through Tailscale follow their maker's current role. Tokens created through OIDC are marked **Fixed role** and keep their selected role until expiry or revocation. Signing out, losing access or changing groups leaves these tokens active. Any signed-in admin can revoke them. Review them when someone leaves. It stays in the list as revoked, and no new token can take its name, so a name in the activity log always means one token. Tokens can't open terminals, make tokens, change who has access or change the Public URL, and only people can see this tab's list. An admin token can still write files on your machines, which is as good as a shell, so prefer viewer tokens. Making and revoking tokens is in the activity log, and so is every change made with one, under its maker's login and with its name.
