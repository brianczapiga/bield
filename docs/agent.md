# The agent

Tailscale tells Bield which machines exist, whether they're online, and how traffic reaches them. It says nothing about what a machine is doing. For that, a machine either runs Bield, or runs the agent.

The agent is one bash script, [`agent/agent.sh`](../agent/agent.sh), that sends a heartbeat to Bield every 15 seconds. It needs only `curl` and the tools every Linux or macOS system has, and it runs on macOS's bash 3.2. It's licensed under the [MIT License](../agent/LICENSE), so you can reuse it.

![The Agents page, with a reporting agent on most machines](images/agents.png)

## What you get

With an agent, a machine's page shows its CPU, memory, swap, disk, network traffic, temperature, battery, load, uptime and process count, with history charts of CPU, memory and network from the last hour to 90 days, and a list of what uses the CPU and memory. Bield can raise [alerts](settings.md#alerts) about disk, memory, CPU and a stopped agent. Without one, a machine only shows what Tailscale knows.

Bield doesn't need an agent for the machine it runs on. On Linux it measures that machine itself, and the Agents page lists it as **Built in**. If Bield runs on a Mac, it can't measure that machine, so install the agent on it like any other.

## What it sends

A heartbeat holds the agent's version, the machine's host name, OS, OS version, kernel, model and architecture, the figures above, and the processes that use the most CPU and memory, grouped by program, with a shortened command line (on macOS, only the program's path). Viewers don't see the command lines. Bield caps a heartbeat at 256 KiB.

To see exactly what a machine would send, run the script with `--print`. It writes the heartbeat to the terminal and sends nothing:

```sh
SERVER_URL=http://127.0.0.1 SECRET=x bash agent.sh --print
```

The agent doesn't read file contents or the environment of the processes it lists. The one exception is [AI usage](coding.md), which an admin turns on for each machine, and which makes the agent read the session files of AI tools such as Claude Code and Codex and send counts from them. It runs nothing that Bield sends back, since all it looks at in Bield's answer is whether the heartbeat was accepted, the error text if it wasn't, and whether to read coding sessions.

## Installing it

Open **Devices**, then **Agents**, and press **Add agent**. Or open the machine's own page and press **Install the agent**. Either way, Bield makes an install command like this:

```sh
curl -fsSL https://bield.example.ts.net/api/agent/install/<code> | bash
```

Run it on the machine, as the user that should run the agent. It needs no root and no `sudo`. The code in it works on one machine, for an hour. The dialog waits and tells you when the machine reports. For a Windows machine, the dialog shows a PowerShell command instead (see [Windows](#windows)), and **Add agent** on the Agents page shows both.

If Bield has [SSH access](ssh.md) to the machine, the dialog you open from the machine's page, or from its row on the Agents page, also offers **Install over SSH**, which runs the same install there for you.

Bield uses the **Public URL** in the install command if you've set one. If you leave it empty or enable the [extra HTTP listener](configuration.md#a-reverse-proxy-outside-the-tailnet), Bield uses its own address on the tailnet instead. The machine has to be able to reach that address, so it has to be on your tailnet and allowed to reach Bield. With a [tailnet policy](tailscale.md#tailnet-policy) that restricts traffic, allow it from the machines that run agents.

### What the installer does

1. Trades the code for a secret of the agent's own, by asking Bield, which also checks that the request comes from the machine the code is for.
2. Saves the script and the secret, with these paths on Linux and macOS:

   | | Linux | macOS |
   | --- | --- | --- |
   | The script | `~/.local/share/bield-agent/agent.sh` | `~/Library/Application Support/bield-agent/agent.sh` |
   | Its settings and secret | `~/.config/bield-agent/env`, readable only by you | the same |
   | How it runs | The systemd user service `bield-agent`, or the system service of that name if you install it as root | The LaunchAgent `dev.bield.agent` |
   | Its log | `journalctl --user -u bield-agent`, or `journalctl -u bield-agent` as root | `~/Library/Logs/bield-agent.log` |
   | What it has read of [coding sessions](coding.md) | `~/.local/state/bield-agent` | the same |

3. Sends a first heartbeat, and stops if that fails, with the reason.
4. Starts the service, which restarts the agent if it stops.

On Linux, a user service stops when the user logs out, unless lingering is on. The installer reminds you: `sudo loginctl enable-linger $USER`. A system service keeps running.

A user service also needs a systemd session, which some logins don't start, such as Dropbear's on DietPi. Without one the installer stops before it changes anything, and says so. Turn lingering on and run the command again, or run it as root, with `sudo bash` in place of `bash`.

The agent reads `SERVER_URL`, `SECRET` and `INTERVAL` from its settings file. [The configuration reference](configuration.md#the-agent) lists them.

## Windows

On Windows the agent is a PowerShell script, [`agent/agent.ps1`](../agent/agent.ps1), that sends the same heartbeat as `agent.sh` every 15 seconds. It runs on Windows PowerShell 5.1, which comes with Windows 10, Windows 11 and Windows Server 2016 and later, and needs nothing installed. It reads the figures from CIM and the performance counters. Windows has no load average, so it sends none. From 1.7.0 it can read [AI usage](coding.md) and [live threads](threads.md) for Claude Code and Codex. It does find model runners, as `agent.sh` does ([what it sends](coding.md#what-it-sends)).

In the loop the agent looks up the users of the busiest processes in the background. A single run with `-Print` or `-Once` waits for the lookups to finish. A new process can have a blank user until a later heartbeat. Windows can also deny the lookup, in which case the agent leaves the user blank and tries again.

### Choosing whose sessions to read

The scheduled task runs as SYSTEM. To watch Claude Code and Codex, open `C:\Program Files\bield-agent\env` as administrator and add a line naming the Windows profiles you want to watch. For example, to watch just Alice, add `BIELD_SESSION_HOMES=C:\Users\Alice`. Separate profiles with a semicolon. Spaces in a profile name are fine. Leave the other lines alone, especially the secret.

Restart the **bield-agent** task in Task Scheduler and turn on **Watch** on the machine's **AI usage** card. With no profiles set, the task only looks in SYSTEM's own home. Running the script yourself looks in your own home by default. The agent skips junctions and symbolic links. Use the full physical path to each profile. If the path Windows returns after opening a file differs, the agent skips it and logs a hint. Check for drive aliases and short (8.3) names. The installer keeps your choice on update.

If you see no sessions, check `BIELD_SESSION_HOMES` and run `-SessionsPrint` and `-ThreadsPrint` with the [same settings](coding.md#what-it-sends).

When it first finds a session directory, the agent uses PowerShell's `Add-Type` to compile a small C# helper once per process. It checks the path of the open file before reading it, even if a directory changed since the scan began. It also asks Windows which process has each Codex writer lock file open. If policy blocks compilation, the agent logs the failure once and skips files it can't verify. Heartbeats still run.

### Installing it on Windows

**Add agent** shows a second command, for Windows, with the same code in it:

```powershell
powershell -NoProfile -Command "[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor 3072; irm -UseBasicParsing 'https://bield.example.ts.net/api/agent/windows/install/<code>' | iex"
```

Run it in PowerShell as administrator (right-click **Windows PowerShell** and choose **Run as administrator**), or in a Command Prompt opened the same way. It needs an administrator because the agent runs from boot as a scheduled task, whoever is logged in, which only an administrator can set up. Without one, it stops before it changes anything, and says so. The machine's page shows only this command for a Windows machine, and **Install over SSH** runs it there if Bield logs in as an administrator.

The installer:

1. Trades the code for a secret, as on Linux and macOS.
2. Saves `agent.ps1` and its settings and secret, `env`, in `C:\Program Files\bield-agent`. Only SYSTEM and administrators can read that folder.
3. Sends a first heartbeat, and stops if that fails, with the reason.
4. Sets up the scheduled task `bield-agent`, which runs the agent as SYSTEM at startup, with no time limit, and tries again every minute if the task fails, and starts it.

There's no log file. To see how the agent is doing, in PowerShell as administrator:

```powershell
Get-ScheduledTask bield-agent
Get-ScheduledTaskInfo bield-agent
```

The first says whether the task is running, and the second when it last ran and how it ended. To send one heartbeat and see what Bield answers:

```powershell
$env:BIELD_AGENT_CONF = "$env:ProgramFiles\bield-agent\env"
powershell -NoProfile -ExecutionPolicy Bypass -File "$env:ProgramFiles\bield-agent\agent.ps1" -Once
```

The installer and the uninstaller have run on Windows Server 2022 and 2025 in Bield's CI, but not yet on a real Windows 10 or 11 machine. If they fail on one, [open an issue](https://github.com/manasseh-fikadu/bield/issues) with what they printed.

To try the agent without installing it, copy `agent/agent.ps1` from the Bield repository to the machine, and run this in PowerShell, in the folder you put it in:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File agent.ps1 -Print
```

`-Print`, or `--print`, writes the heartbeat to the terminal and sends nothing, so it needs no address or secret, and `-InferencePrint` does the same with the report of the model runners. `-Once` sends one heartbeat and prints the result, and with neither, the script sends one every 15 seconds. Those two read `SERVER_URL`, `SECRET`, `INTERVAL` and `INFERENCE_INTERVAL` from the environment, or from a settings file, with one `NAME=value` a line, which wins: the file `BIELD_AGENT_CONF` names, which the scheduled task sets to the one in `C:\Program Files\bield-agent`, or else `%LOCALAPPDATA%\bield-agent\env`.

## The Agents page

| State | What it means |
| --- | --- |
| Built in | Bield runs here and measures the machine itself. |
| Not installed | The machine can run an agent, and has none. |
| Not supported | Bield has no agent for this operating system. Agents run on Linux, macOS and Windows, so phones and tablets show this. |
| Waiting for a heartbeat | The code was used, and nothing has arrived yet. |
| Reporting | Heartbeats arrive. |
| Stopped reporting | The machine is online, and no heartbeat has come for 90 seconds. The Agent stopped rule opens an alert. |
| Offline | The machine is off the tailnet. |
| Update available | The agent is an older version than the one Bield has. |
| Not enrolled | An agent from before enrollment existed. Bield no longer takes its heartbeats, so install it again. |

Each machine has three actions:

- **Re-enroll**, or **Update**, makes a new install command for it. Run that command on the machine, which replaces the script and the secret. This is also how you update an agent, since a new Bield carries a new script.
- **Uninstall** runs the uninstall for you over SSH on a machine Bield has [SSH access](ssh.md) to. For any other machine, the page shows the command to run there.
- **Revoke** makes Bield forget the machine's agent, and its secret stops working at once. Do this for a machine you've lost, or when its secret leaked. Bield burns the codes the machine used, so the old install command doesn't work again.

### Uninstalling

On the machine:

```sh
curl -fsSL https://bield.example.ts.net/api/agent/uninstall.sh | bash
```

It stops the service, tells Bield to forget the agent, and removes the script and its settings. If Bield can't be reached, it says so, and you revoke the agent on the Agents page.

On Windows, in PowerShell as administrator:

```powershell
powershell -NoProfile -Command "[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor 3072; irm -UseBasicParsing 'https://bield.example.ts.net/api/agent/windows/uninstall' | iex"
```

It removes the scheduled task and `C:\Program Files\bield-agent`, and tells Bield to forget the agent. The Agents page shows both commands.

## How Bield knows who is talking

An agent's heartbeat carries its secret, and Bield checks two things: the secret, and the machine it comes from. Bield asks Tailscale which machine each connection is from. It never believes an IP address or host name in the heartbeat. A secret copied to another machine is refused. Bield keeps only a hash of codes and secrets, so a copy of the database doesn't give anyone a secret.

An agent that gets a 401, 403 or 409 waits 5 minutes before it tries again, because Bield isn't going to change its mind soon. A machine that has only just joined the tailnet may get a 404 for up to ten seconds, until Bield's next look at the tailnet. The agent keeps trying.

Bield refuses an agent on a machine it measures itself, with a 409. If you run Bield on a Linux machine, don't install an agent there. Such a machine can use an agent for two things that Bield can't do itself: [AI usage](coding.md), and finding model runners such as Ollama. While an admin has AI usage on for that machine, or **Find local model runners** on in Settings, Bield lets an agent enroll there. It answers that agent's heartbeats without keeping their metrics. The Agents page still lists the machine as **Built in**, with the agent's version, and an admin can update or revoke it there.

## When a machine doesn't report

- Run the installer again, and read what it prints. It says why a code fails: expired, used by another machine, or revoked.
- Check the machine can reach Bield: `curl -I https://bield.example.ts.net` from it.
- Read the log (see the table above).
- Run `bash ~/.local/share/bield-agent/agent.sh --once` on Linux. It sends one heartbeat and prints the result, which includes Bield's error message. On Windows, run `agent.ps1 -Once` as in [Installing it on Windows](#installing-it-on-windows).
- Look at the [FAQ](faq.md).
