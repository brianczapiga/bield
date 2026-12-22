# A tour of Bield

The sidebar has ten pages, in this order. Press `g` and then a number to jump to one, `Ctrl+K` (`⌘K` on a Mac) to search pages, devices and actions, and `?` for every shortcut. Admins see all ten. Viewers don't see Terminal, Files or Settings, and [some fields are left out](#what-viewers-see) of the others.

You can look at all of this without installing anything: `bield serve --demo` runs a made-up tailnet ([Demo mode](demo.md)).

## Overview

![The Overview page: a network map, the health score and open alerts](images/overview.png)

How the tailnet is doing, at a glance. The headline says how many machines are online and how many things need you, next to the health score, how many checks pass, how many containers are up and the home relay. Under it is a map: the internet and Tailscale's relay at the top, the hub in the middle, and every other machine below it, nearest first, with the kind of path to each and its round-trip time. A solid line is direct, a dashed one goes through a relay, and a dotted one isn't observed. Color means something's wrong: a healthy machine stays pale, one that needs attention is amber, and one that's offline with an alert is red.

**Needs you** lists the open alerts, which you can act on right there, with the health score over the last day under them. A table of machines sits below, with the ones in trouble first. If one of Bield's sources is failing (Tailscale, the hub's own metrics, the network check, Docker, systemd), a line under the headline says so, and [Activity](#activity) has all of them.

The first time an admin opens Bield, the Overview sends them to the [first-run setup](#first-run-setup).

### The map in another dashboard

`/embed/map` is the network map on its own, for a frame in another dashboard. To show it in Home Assistant:

1. In Bield, open **Settings**, **General**, and add Home Assistant's address to **Sites that can show the map**, with its port. If you open Home Assistant at more than one address, add each, such as `http://192.168.1.20:8123`, `http://homeassistant.local:8123` and `https://homeassistant.example.ts.net`.
2. In Home Assistant, add a **Webpage** card with Bield's address and `/embed/map`, such as `https://bield.example.ts.net/embed/map`. The settings show the address to copy.

In a narrow card the machines are a list, and in a wide one they're the map from the Overview. Clicking a machine opens it in Bield, in a new tab. The map is light or dark as the browser prefers. To pick one yourself, such as when Home Assistant has a theme of its own, add `?theme=light` or `?theme=dark` to the address.

If the card stays empty or says you can't view Bield:

- **The device showing the dashboard has to be on the tailnet**, signed in as someone who can view Bield. A phone at home still needs Tailscale connected, even if it reaches Home Assistant without it. A device with a Tailscale tag, such as a wall tablet, belongs to no one, so Bield doesn't show it anything.
- **If Home Assistant is on HTTPS, Bield has to be too**, or the browser blocks the frame. [HTTPS](tailscale.md#https) says how to turn it on.
- **The address has to match exactly**, with the scheme and the port that the browser shows for Home Assistant.

No other page of Bield can be shown in a frame, whatever the setting says.

## Devices

A table of every machine on the tailnet with its status, how traffic reaches it (the route), its tailnet IP, and, for machines that report, its CPU, memory and disk, and how long it has been up or offline. If any machine has Tailscale tags, all of them show under its name, or in a column of their own on a wide screen. In the corner, **Tag** shows only the machines with one tag, **Route** only those reached one way (directly, through a DERP relay or through a peer relay), and the status buttons count what those two leave. **Agents** in the corner opens [the agent page](agent.md).

When Bield reaches some machines through DERP, a line under the table links to **Peer relay**. That page lists them and suggests a machine of yours that could relay for them instead, a [peer relay](https://tailscale.com/kb/1591/peer-relays), which is often faster than Tailscale's shared DERP servers. It picks a computer Bield reaches directly, best a server at a public address that hasn't just restarted and is close to Bield, and you can pick another, such as when its pick is an app's built-in node, like Bield's own, which has no `tailscale` command to run. It gives the command to run on that machine and the grant to add to your tailnet policy file, since Bield can't do either for you. Bield only sees its own connections, so it can't tell whether the relay will help the machines reach each other. It doesn't suggest one on Headscale, which has no released support for peer relays yet. `bield relay` does the same from the command line.

![A device's page, with its metrics, an alert and history charts](images/device.png)

A machine's page has:

- Buttons for **Terminal**, **Files** and **Docker**, when Bield has [SSH access](ssh.md).
- CPU, memory, disk, network and uptime across the top, and one more for battery, temperature or swap, if it has an agent or Bield measures it.
- A line for each open alert, which you can acknowledge or snooze there.
- **History**, with charts for 1 hour to 90 days: CPU and memory, network, and the round-trip time. Point at the first to see what was running then, and click for all of it.
- **Running now**: what uses its CPU and memory, the busiest first, with a link to all of it and the trend over days. Admins can [stop or restart](ssh.md#stopping-what-runs) a container, service or process from its row.
- **Disks**: each file system and how full it is, with [SSH access](ssh.md#disks). Admins open one to see which folders fill it.
- Its **Tailscale** details: addresses, tags, the route (with a link to **Peer relay** when it's through DERP) and endpoint, the home relay, the key's expiry, and how much traffic has passed. Tags are set in Tailscale, not in Bield, and viewers see them too.
- Your note on it, the **System** details the agent reports, and the cards for [SSH access](ssh.md), [VS Code](vscode.md) and the agent.

**Edit** changes the machine's name, its type, its thresholds and its notes. See [per-device thresholds](settings.md#per-device-thresholds).

## Alerts

![The Alerts page, with four open alerts](images/alerts.png)

Problems Bield found on devices, checks, containers and services. An alert opens when a rule's condition becomes true, and resolves a minute after it stops. The rules and their thresholds are in [Settings](settings.md#alerts).

The tabs are **Open**, **Snoozed** and **Resolved**. On an alert, an admin can:

- **Acknowledge** it, which says someone has seen it and stops notifications and reminders. **Unacknowledge** takes that back.
- **Snooze** it for 1 hour, 4 hours, 1 day or 1 week. It comes back when the time is up if the problem is still there.
- Add **Notes**, such as what you did. They stay with the alert after it resolves.

Each alert has its own link, `/alerts?alert=<id>`, which [notifications](notifications.md) use.

## Checks

![The Checks page, in groups, with a failing HTTP check](images/checks.png)

Checks run from the hub, on a schedule. There are three kinds:

| Kind | What it does | Target |
| --- | --- | --- |
| HTTP | Makes a request, and passes if the status is the one you expect, or any status below 400. It doesn't follow redirects. **Skip TLS check** accepts a certificate of its own. | A URL |
| TCP | Opens a connection. | `host:port` |
| DNS | Looks the name up, with the hub's own resolver. | A name |

Each check has a name, a group, an interval (from 10 seconds to a day, 1 minute by default), and a timeout (from 200 ms up to a minute, 5 seconds by default, and shorter than the interval). The hub runs up to six checks at once. A check can be paused, and run on demand. A check's target is a name or address that the hub can reach, so use `127.0.0.1` for the hub's own machine, or a tailnet name for another. Bield keeps only the status line of an answer, never the body.

Every device on the tailnet also has a ping check, made by Bield, which fails when the device is online and doesn't answer pings. A new Bield has three checks in a group called Internet: TCP to `1.1.1.1:443`, a DNS lookup of `cloudflare.com`, and an HTTPS request to `https://www.google.com/generate_204`. They show whether the hub can get online. Delete them if you don't want Bield to make those requests.

The **health score** is the share of live checks that pass, rounded down. It's healthy from 90 and degraded from 70. The Overview shows it with its last day. A check that keeps failing opens an [alert](settings.md#alerts).

## Threads

Bield shows live sessions on the machines whose AI tools it watches. On Linux and macOS, agent 1.6.0 or newer reports Claude Code, Codex, OpenCode and Pi. On Windows, agent 1.7.0 or newer reports Claude Code and Codex. Each machine has a card with threads waiting on you first, then working, then idle. The counts at the top are of every thread that's up to date, and the search and filters are in the page's address, so a link keeps them. A working thread with no activity for 10 minutes or more says how long it has been quiet, since no tool writes down a permission prompt. A machine whose agent stopped reporting is greyed, with when it was last seen. The page updates with the live stream. See [Threads](threads.md).

## Inference

The model runners on the machines, such as Ollama, LM Studio and vLLM, and their models, while an admin has turned on **Find local model runners**: one card per machine, with each model's state, type and size, and how Bield reaches the runner. The search and filters are in the page's address. See [Local inference](inference.md).

## Docker

![The Docker page, with the containers of the hub grouped by Compose project](images/docker.png)

The containers, volumes, images and networks of one machine, picked at the top. The machine Bield runs on works when it can use the Docker socket ([Docker on the same machine](install.md#docker-on-the-same-machine), [Docker](docker.md#managing-the-machines-containers)). Another machine needs [SSH access](ssh.md#docker-on-other-machines).

The headline says how many containers run and how many are unhealthy or crashed, with their CPU, memory and disk use and the engine version. Containers are grouped by Compose project, with what's wrong, their CPU, memory, port and uptime. On a wide screen, clicking one opens it beside the list, with its logs, its stats and what an admin can do to it. Volumes, images and networks have their own tabs, and each says what uses it.

![A container's page, with its state, resources and configuration](images/container.png)

A container's page has tabs for **Logs** (which follow live, and can be searched), **Stats** (live charts, and history), **Processes**, **Mounts**, **Network**, **Environment**, **Labels** and **Inspect**. Admins can **Start**, **Stop** and **Restart** it. Those are the only things Bield does to Docker. There's no create, exec or prune.

## Terminal

A shell on a machine, in the browser, in tabs. With tmux on the machine, a session keeps running after you close its tab. Admins only. See [Terminal](ssh.md#terminal).

## Files

A file manager for a machine's disk: browse, preview, edit, upload, download, rename, copy, move, delete and search. **Open in VS Code** opens the folder you're in, if the machine has [VS Code](vscode.md). On a wide screen, a file opens beside the list. The side has shortcuts to folders, your bookmarks and the machine's Docker volumes. Admins only. See [Files](ssh.md#files).

## Activity

Devices coming and going, alerts opening and resolving, and what people did in Bield. Filter it by **Devices**, **Agents**, **Alerts**, **Checks**, **Containers**, **Access**, **Settings**, **SSH**, **Terminals**, **Files**, **VS Code** or **Notifications**. It records who did what and when: terminals opened, files changed, containers started, settings changed, roles given. It doesn't record what was typed in a terminal or what a file held. How long it keeps events is the **Activity log** setting under [Retention](settings.md#retention).

## Settings

How Bield behaves and who can use it, in six tabs. See [Settings](settings.md).

## First-run setup

The first time an admin opens the Overview, Bield opens `/setup`: a few checks and choices. It shows whether Bield sees Tailscale, Docker and systemd, with the fix for any that it doesn't, lets you name this Bield and confirm the admins, and points to the next steps: connecting more machines and setting up notifications. Skip any step. **Settings, General** brings it back.

## On a phone

The sidebar becomes a menu, tables become lists, and buttons and menus are sized for a finger.

<img src="images/phone.png" alt="The Alerts page on a phone" width="280">

## What viewers see

A viewer sees the Overview, Devices, Alerts, Checks, Threads, Docker and Activity, without logs, files, terminals or secrets. Container environment variables, commands, health check output, and process command lines are left out. So are check targets, which can hold tokens, the titles, projects and tmux panes of threads, and the activity lines about access, SSH, terminals and files. Viewers can't acknowledge alerts or change anything. [Admins and viewers](tailscale.md#admins-and-viewers) says how to give someone a role.
