// How the Threads page shows the live threads of the coding tools, from GET
// /api/threads: which ones the search and filters pick, and in what order.
// The hub decides what a viewer may see, so a viewer's threads come with the
// tool and the start of the ID as their title, and no project.

import type { Thread, ThreadDevice, ThreadList } from '#lib/api/types.js';

export type ThreadState = 'waiting' | 'working' | 'idle';

/** The states in the order the page shows them: what needs someone first. */
export const threadStates: ThreadState[] = ['waiting', 'working', 'idle'];

export const stateLabels: Record<ThreadState, string> = {
	waiting: 'Waiting on you',
	working: 'Working',
	idle: 'Idle'
};

function isState(s: string | null): s is ThreadState {
	return s !== null && (threadStates as string[]).includes(s);
}

/** The search and filters, which the page keeps in its URL. '' is any. */
export interface ThreadFilter {
	q: string;
	state: ThreadState | '';
	tool: string;
	device: string;
}

/** The filter that a URL's query has, with q, state, tool and device. */
export function parseThreadFilter(params: Pick<URLSearchParams, 'get'>): ThreadFilter {
	const state = params.get('state');
	return {
		q: params.get('q') ?? '',
		state: isState(state) ? state : '',
		tool: params.get('tool') ?? '',
		device: params.get('device') ?? ''
	};
}

/** Whether a filter picks some threads rather than all. */
export function filtering(f: ThreadFilter): boolean {
	return f.q.trim() !== '' || f.state !== '' || f.tool !== '' || f.device !== '';
}

/** Whether filter f picks thread t. The search is in its title and project, as the hub's q is. */
export function threadMatches(t: Thread, f: ThreadFilter): boolean {
	const q = f.q.trim().toLowerCase();
	return (
		(!f.state || t.state === f.state) &&
		(!f.tool || t.tool === f.tool) &&
		(!f.device || t.deviceId === f.device) &&
		(!q || t.title.toLowerCase().includes(q) || t.project.toLowerCase().includes(q))
	);
}

/**
 * How long a working thread can go without activity before the page says
 * it's quiet: the time after which the "may be waiting" alert opens.
 */
export const quietAfter = 10 * 60_000;

/**
 * How many whole minutes a working thread has had no activity, if it's at
 * least quietAfter, or else 0. Its state stays working: no tool writes down a
 * permission prompt, so a long quiet may be one.
 */
export function quietMinutes(t: Thread, now: number): number {
	const quiet = now - Date.parse(t.lastActivityAt);
	return t.state === 'working' && quiet >= quietAfter ? Math.floor(quiet / 60_000) : 0;
}

/**
 * Where a thread runs in tmux, from its target such as work:2.1: the session,
 * and its window and pane, which the terminal opens it at. null if it isn't
 * in tmux, or the target isn't one the terminal takes.
 */
export function tmuxPane(t: Pick<Thread, 'tmux'>): { session: string; pane: string } | null {
	const m = /^([^:.#\\]{1,64}):([0-9]{1,6}\.[0-9]{1,6})$/u.exec(t.tmux ?? '');
	return m ? { session: m[1], pane: m[2] } : null;
}

/** Stop sends a Unix signal over SSH. Windows reports the PID too. */
export function canStopThread(t: Thread, machine: ThreadDevice): boolean {
	return !!t.pid && machine.os !== 'windows';
}

function stateRank(state: string): number {
	const i = threadStates.indexOf(state as ThreadState);
	return i < 0 ? threadStates.length : i;
}

/** One machine's card: the machine, and the threads of it that the filter picks, in order. */
export interface MachineThreads {
	device: ThreadDevice;
	threads: Thread[];
}

/** Whether a machine has threads to show, now or from before it went quiet. */
export function reports(d: ThreadDevice): boolean {
	return d.reporting || d.stale;
}

/**
 * The cards of the page: every machine with an agent that is watched, or
 * would need something to be, as Watch-off machines are left out. Threads go
 * waiting, then working, then idle, the newest activity first. Machines with
 * a thread waiting on you come first, then those with one working, then the
 * stale ones and those that don't report, by name. While a filter picks some
 * threads, machines with none of them are left out.
 */
export function machineCards(list: ThreadList, f: ThreadFilter): MachineThreads[] {
	const picked = filtering(f);
	const cards: MachineThreads[] = [];
	for (const device of list.devices) {
		if (device.reason === 'watch-off') {
			continue;
		}
		const threads = list.threads
			.filter((t) => t.deviceId === device.id && threadMatches(t, f))
			.sort(
				(a, b) =>
					stateRank(a.state) - stateRank(b.state) ||
					Date.parse(b.lastActivityAt) - Date.parse(a.lastActivityAt)
			);
		if (picked && threads.length === 0) {
			continue;
		}
		cards.push({ device, threads });
	}
	const rank = (c: MachineThreads) =>
		c.device.reporting
			? stateRank(c.threads[0]?.state ?? '')
			: threadStates.length + (c.device.stale ? 1 : 2);
	return cards.sort((a, b) => rank(a) - rank(b) || a.device.name.localeCompare(b.device.name));
}

/** The tools that threads are of, for the tool filter, with the one picked even if it has none now. */
export function threadTools(list: ThreadList, picked: string): string[] {
	const tools = new Set(list.threads.map((t) => t.tool));
	if (picked) {
		tools.add(picked);
	}
	return [...tools].sort();
}

/**
 * The machines of the machine filter: those that report threads, and the one
 * picked even if it doesn't, so the filter still shows what a link picked. A
 * picked machine the hub doesn't know goes by its ID.
 */
export function threadMachines(
	list: ThreadList,
	picked: string
): Pick<ThreadDevice, 'id' | 'name'>[] {
	const machines: Pick<ThreadDevice, 'id' | 'name'>[] = list.devices.filter(
		(d) => reports(d) || d.id === picked
	);
	if (picked && !machines.some((d) => d.id === picked)) {
		machines.push({ id: picked, name: picked });
	}
	return machines;
}
