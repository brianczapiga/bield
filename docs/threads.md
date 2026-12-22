# Threads

The **Threads** page lists the sessions of Claude Code, Codex, OpenCode and Pi that are running now on your machines, and says which of them are waiting on you. Each session is a thread.

![The Threads page, with the threads of each machine and the ones waiting on you first](images/threads.png)

## What it needs

- **Watch** on for the machine, the same switch as for [AI usage](coding.md#turning-it-on): on the machine's **AI usage** card, **Watch all** on the AI usage page, or `bield ai watch`.
- [The agent](agent.md) 1.6.0 or newer on Linux or macOS, or 1.7.0 or newer on [Windows](agent.md#choosing-whose-sessions-to-read) for Claude Code and Codex. A machine with an older agent says to update it.

On Windows the agent matches Claude Code's session file to the running process and checks which Codex process has the thread's writer lock open. For Claude Code run through npm, the process ID, start time and Node script must match. If Windows can't identify a lock holder, the agent leaves that Codex thread out.

When a thread opens or grows by more than 512 KiB between reads, the Windows agent reads the latest 512 KiB for activity. It also reads the first Codex record to identify sub-agents. A question or custom title further back can be missed. In that case the agent uses the available session status, recent activity and session name. Windows reports have no tmux pane.

The agent looks at most every 15 seconds (`THREADS_INTERVAL` in [its settings](configuration.md#the-agent)) and sends what it finds with its heartbeat. Bield keeps threads in memory only, so after Bield restarts the page fills again within about 15 seconds.

## What the page shows

One card per machine, with threads waiting on you first, then working, then idle. The counts at the top are of every thread that's up to date. The search and the state, tool and machine filters are in the page's address, so a link keeps them. The page updates with the live stream.

A thread shows only while its tool's process runs, and a sub-agent counts as part of the thread that started it. Its ID is the tool's own session ID. Its title is the name the tool or you gave the session, or the project folder and the first 8 characters of the ID, cut to 120 characters. A machine can have up to 100 threads. When a machine's agent stops reporting, its threads are greyed with when they were last seen, and they go an hour later.

## The three states

| State | What it means |
| --- | --- |
| **Waiting on you** | The tool asked you a question and is waiting for the answer |
| **Working** | The tool is busy on a turn |
| **Idle** | The turn finished and the tool is still open. A finished turn is idle, not waiting |

When a tool's files don't say which it is, a thread whose file changed in the last 30 seconds is working, and otherwise idle.

## What each tool shows

No tool writes down that it shows a permission prompt, so a thread waiting on one looks like it's working. A working thread with no activity for 10 minutes or more says how long it has been quiet instead. A long command with no output looks the same, so it may not be waiting.

| Tool | A question | A permission prompt |
| --- | --- | --- |
| Claude Code | Waiting on you (`AskUserQuestion`) | Quiet for 10 minutes |
| Codex | Waiting on you (`request_user_input`) | Quiet for 10 minutes |
| OpenCode | Waiting on you (its `question` tool) | Quiet for 10 minutes |
| Pi | Quiet for 10 minutes: Pi asks questions only through extensions | Pi has no permission prompts of its own |

## Notifications

The **Thread waiting on you** [alert](settings.md#alerts) opens when a thread has been waiting on a question for 2 minutes, or has been working with no activity for 10 minutes, and says it "may be waiting" then. So permission prompts, and anything Pi waits for, notify only through the 10 minutes. A finished turn never alerts. The alert names the tool, the machine and the project folder, not the thread's title. It resolves a minute after the thread has new activity, stops waiting, ends, or its agent stops reporting. It's sent through your [notifications](notifications.md) like any other alert.

## Open

**Open** opens the browser [terminal](ssh.md#terminal) at the thread's tmux pane, so you can answer it. It shows for admins, when the tool runs in tmux, and the machine needs [SSH access](ssh.md).

## Stop

Bield can't stop threads on Windows, including from the command line or MCP. The Windows agent still reports the process ID to admins.

**Stop** shows for admins on Linux and macOS when Bield knows the thread's process. It sends the process SIGTERM over SSH, once it has checked that the process ID still belongs to that thread: it started when the agent said, and runs the tool. A process of another user takes root or `sudo -n`, as in [Stopping what runs](ssh.md#stopping-what-runs). Bield waits 5 seconds. A thread still running then says so, and the button becomes **Force stop**, which sends SIGKILL. That lasts 10 minutes: a Stop after that sends SIGTERM again. Each Stop is in the [activity log](pages.md#activity).

## The command line and MCP

`bield threads` lists the threads, with `--state`, `--tool` and `--device` to pick some, and `bield threads stop <thread> --yes` stops one by its ID or its first 8 or more characters, as Stop does. [The command line](cli.md) has the details. `bield mcp` has them as the `threads` and `threads_stop` tools, the second only with `--allow-changes` ([MCP server](mcp.md)).

## Who sees what

Viewers see the page, the CLI list and the alerts, with each thread's machine, ID, tool, state and last activity. Titles, project folders, tmux panes and process IDs are for admins only, and so are Open and Stop. The title is the first text from a session that leaves the machine, so the agent sends it only to Bield.

## What hasn't been tried

- Everything on macOS.
- Codex, OpenCode and Pi haven't been run: what Bield reads of them comes from their code.
- Claude Code's plan approval (`ExitPlanMode`) counting as waiting on you.
- Tools started through Node or Bun, and Codex sub-agents.
- tmux of another user, tmux as root, and tmux sockets other than the default one.

## When nothing shows up

- Check **Watch** is on for the machine, and that its agent is 1.6.0 or newer on Linux or macOS, or 1.7.0 or newer on Windows (**Update** on the [Agents page](agent.md#the-agents-page)).
- Run the agent with `--threads-print` on the machine. It prints the threads it would send and sends nothing:

  ```sh
  bash ~/.local/share/bield-agent/agent.sh --threads-print
  ```

- If the agent runs as root, or as another user than the tools, set `BIELD_SESSION_HOMES` as for [AI usage](coding.md#what-the-agent-reads).
