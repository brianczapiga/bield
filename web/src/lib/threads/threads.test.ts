import { describe, expect, test } from 'bun:test';
import type { Thread, ThreadDevice, ThreadList } from '#lib/api/types.js';
import {
	canStopThread,
	machineCards,
	parseThreadFilter,
	quietMinutes,
	threadMachines,
	threadMatches,
	threadTools,
	tmuxPane,
	type ThreadFilter
} from './threads.js';

const now = Date.parse('2026-12-17T12:00:00Z');
const at = (minutesAgo: number) => new Date(now - minutesAgo * 60_000).toISOString();
const any: ThreadFilter = { q: '', state: '', tool: '', device: '' };

function thread(over: Partial<Thread>): Thread {
	return {
		deviceId: 'mac',
		id: 'id',
		tool: 'claude',
		state: 'idle',
		lastActivityAt: at(1),
		stale: false,
		title: 'Fix flaky login test',
		project: 'bield',
		...over
	};
}

function device(id: string, over: Partial<ThreadDevice> = {}): ThreadDevice {
	return { id, name: id, os: 'linux', reporting: true, stale: false, ...over };
}

describe('parseThreadFilter', () => {
	test('reads the query, and drops a state it does not know', () => {
		const f = parseThreadFilter(new URLSearchParams('q=login&state=waiting&tool=codex&device=d1'));
		expect(f).toEqual({ q: 'login', state: 'waiting', tool: 'codex', device: 'd1' });
		expect(parseThreadFilter(new URLSearchParams('state=asleep')).state).toBe('');
	});
});

describe('threadMatches', () => {
	const t = thread({ state: 'waiting', tool: 'codex', deviceId: 'd1' });

	test.each([
		[{}, true],
		[{ q: 'FLAKY' }, true],
		[{ q: 'bie' }, true],
		[{ q: 'deploy' }, false],
		[{ state: 'waiting' }, true],
		[{ state: 'idle' }, false],
		[{ tool: 'claude' }, false],
		[{ device: 'd2' }, false],
		[{ q: 'login', state: 'waiting', tool: 'codex', device: 'd1' }, true]
	] as [Partial<ThreadFilter>, boolean][])('%o picks it: %p', (over, want) => {
		expect(threadMatches(t, { ...any, ...over })).toBe(want);
	});

	test("a viewer's thread is found only by what the viewer sees", () => {
		// The hub sends a viewer the tool and the start of the ID, and no project.
		const seen = thread({ title: 'claude · 7c1a3f20', project: '' });
		expect(threadMatches(seen, { ...any, q: '7c1a' })).toBe(true);
		expect(threadMatches(seen, { ...any, q: 'bield' })).toBe(false);
	});
});

describe('quietMinutes', () => {
	test.each([
		['working', 9.9, 0],
		['working', 10, 10],
		['working', 74.5, 74],
		['waiting', 30, 0],
		['idle', 30, 0]
	])('%s for %p min is quiet for %p', (state, minutes, want) => {
		expect(quietMinutes(thread({ state, lastActivityAt: at(minutes) }), now)).toBe(want);
	});
});

test('Stop needs a process ID and a machine that accepts Unix signals', () => {
	const t = thread({ pid: 123 });
	expect(canStopThread(t, device('pc', { os: 'windows' }))).toBe(false);
	expect(canStopThread(t, device('mac', { os: 'macos' }))).toBe(true);
	expect(canStopThread(t, device('linux'))).toBe(true);
	expect(canStopThread(thread({}), device('linux'))).toBe(false);
});

describe('tmuxPane', () => {
	test.each<[string | undefined, ReturnType<typeof tmuxPane>]>([
		['work:2.1', { session: 'work', pane: '2.1' }],
		["it's mine:0.0", { session: "it's mine", pane: '0.0' }],
		[undefined, null],
		['', null],
		// What the terminal would refuse: no pane, more than one colon, or a name tmux reads as a format.
		['work:2', null],
		['a:b:1.0', null],
		['a#{host}:1.0', null],
		['work:2.1;ls', null],
		[':1.0', null]
	])('%p', (tmux, want) => {
		expect(tmuxPane({ tmux })).toEqual(want);
	});
});

describe('machineCards', () => {
	const list: ThreadList = {
		counts: { working: 2, waiting: 1, idle: 2, machines: 3 },
		devices: [
			device('alpha'),
			device('beta'),
			device('gamma'),
			device('old', { reporting: false, stale: true }),
			device('off', { reporting: false, reason: 'watch-off' }),
			device('win', { reporting: false, os: 'windows', reason: 'windows' }),
			device('pi', { reporting: false, reason: 'agent-too-old' })
		],
		threads: [
			thread({ deviceId: 'alpha', id: 'a1', state: 'idle', lastActivityAt: at(1) }),
			thread({ deviceId: 'alpha', id: 'a2', state: 'working', lastActivityAt: at(5) }),
			thread({ deviceId: 'beta', id: 'b1', state: 'idle', lastActivityAt: at(2) }),
			thread({
				deviceId: 'beta',
				id: 'b2',
				state: 'working',
				lastActivityAt: at(0),
				tool: 'codex'
			}),
			thread({ deviceId: 'beta', id: 'b3', state: 'waiting', lastActivityAt: at(9) }),
			thread({ deviceId: 'beta', id: 'b4', state: 'idle', lastActivityAt: at(0) }),
			thread({ deviceId: 'old', id: 'o1', state: 'working', stale: true })
		]
	};

	test('one card per machine, the urgent first, and threads waiting, working, then idle', () => {
		const cards = machineCards(list, any);
		expect(cards.map((c) => c.device.id)).toEqual(['beta', 'alpha', 'gamma', 'old', 'pi', 'win']);
		expect(cards[0].threads.map((t) => t.id)).toEqual(['b3', 'b2', 'b4', 'b1']);
		expect(cards[1].threads.map((t) => t.id)).toEqual(['a2', 'a1']);
		expect(cards[2].threads).toEqual([]);
	});

	test('a filter leaves out the machines with none of its threads', () => {
		const cards = machineCards(list, { ...any, tool: 'codex' });
		expect(cards.map((c) => [c.device.id, c.threads.map((t) => t.id)])).toEqual([['beta', ['b2']]]);
		expect(machineCards(list, { ...any, q: 'nothing like it' })).toEqual([]);
	});

	test('the tool filter lists the tools there are, and the one picked', () => {
		expect(threadTools(list, '')).toEqual(['claude', 'codex']);
		expect(threadTools(list, 'pi')).toEqual(['claude', 'codex', 'pi']);
	});

	test('the machine filter lists the machines that report, and the one picked', () => {
		const ids = (picked: string) => threadMachines(list, picked).map((d) => d.id);
		expect(ids('')).toEqual(['alpha', 'beta', 'gamma', 'old']);
		expect(ids('off')).toEqual(['alpha', 'beta', 'gamma', 'old', 'off']);
		expect(threadMachines(list, 'gone').at(-1)).toEqual({ id: 'gone', name: 'gone' });
	});
});
