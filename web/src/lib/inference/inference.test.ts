import { describe, expect, test } from 'bun:test';
import type { InferenceList, InferenceRunner } from '#lib/api/types.js';
import {
	choices,
	clientNames,
	counts,
	machineGroups,
	modelState,
	parseFilter,
	pickModels,
	requestsText,
	type InferenceFilter
} from './inference.js';

const any: InferenceFilter = { q: '', device: '', kind: '', state: '' };
const at = '2026-12-17T12:00:00Z';

function runner(over: Partial<InferenceRunner>): InferenceRunner {
	return {
		device: 'desk',
		deviceName: 'Desktop',
		name: 'Ollama',
		kind: 'ollama',
		status: 'up',
		stale: false,
		lastSeenAt: at,
		served: 'ssh',
		lastEvent: { text: 'found', at },
		models: [],
		...over
	};
}

const model = (id: string, state = '') => ({ id, state, requests1h: 0, errors1h: 0 });

const ollama = runner({ models: [model('llama3.2:3b', 'loaded'), model('qwen3:8b', 'available')] });
const keyed = runner({
	device: 'ny',
	deviceName: 'New York VPS',
	name: 'LocalAI',
	kind: 'localai',
	status: 'needs-key',
	served: 'no',
	servedReason: 'it needs its own key'
});
const stopped = runner({ device: 'nas', deviceName: 'NAS', status: 'stopped', served: 'no' });
const gone = runner({
	name: 'llama.cpp',
	kind: 'llama-server',
	status: 'gone',
	served: 'no',
	lastEvent: { text: 'went away', at }
});
const far = runner({
	device: 'lab',
	deviceName: 'Homelab',
	name: 'vLLM',
	kind: 'vllm',
	served: 'no',
	servedReason: 'set up SSH for this machine',
	models: [model('llama3.2:3b')]
});
const list: InferenceList = {
	find: true,
	baseUrl: 'https://bield.example.ts.net/v1',
	leftOut: [{ device: 'lab', count: 3 }],
	runners: [ollama, gone, far, stopped, keyed]
};

describe('parseFilter', () => {
	test('reads the query, and drops a state it does not know', () => {
		expect(parseFilter(new URLSearchParams('q=llama&device=d1&kind=vllm&state=gone'))).toEqual({
			q: 'llama',
			device: 'd1',
			kind: 'vllm',
			state: 'gone'
		});
		expect(parseFilter(new URLSearchParams('state=asleep')).state).toBe('');
	});
});

describe('modelState', () => {
	test('is not served when Bield cannot reach the runner, else what the runner says', () => {
		expect(modelState(ollama, ollama.models[0])).toBe('loaded');
		expect(modelState(ollama, model('x'))).toBe('up');
		expect(modelState(far, far.models[0])).toBe('not-served');
	});
});

describe('pickModels', () => {
	test.each([
		[ollama, {}, ['llama3.2:3b', 'qwen3:8b']],
		[ollama, { q: 'QWEN' }, ['qwen3:8b']],
		[ollama, { q: 'mistral' }, null],
		[ollama, { state: 'loaded' }, ['llama3.2:3b']],
		[ollama, { state: 'stopped' }, null],
		[ollama, { device: 'nas' }, null],
		[ollama, { kind: 'vllm' }, null],
		[far, { state: 'not-served' }, ['llama3.2:3b']],
		[keyed, {}, []],
		[keyed, { state: 'needs-key' }, []],
		[keyed, { state: 'not-served' }, []],
		[keyed, { q: 'llama' }, null],
		[stopped, { state: 'stopped' }, []],
		[stopped, { state: 'error' }, null],
		[gone, { state: 'gone' }, []],
		[gone, { state: 'not-served' }, null]
	] as [InferenceRunner, Partial<InferenceFilter>, string[] | null][])(
		'%#: picks %o',
		(r, over, want) => {
			expect(pickModels(r, { ...any, ...over })?.map((m) => m.id) ?? null).toEqual(want);
		}
	);
});

describe('machineGroups', () => {
	test('groups runners by machine in the list order, with what its agent left out', () => {
		const groups = machineGroups(list, any);
		expect(groups.map((g) => [g.name, g.leftOut, g.runners.map((r) => r.runner.name)])).toEqual([
			['Desktop', 0, ['Ollama', 'llama.cpp']],
			['Homelab', 3, ['vLLM']],
			['NAS', 0, ['Ollama']],
			['New York VPS', 0, ['LocalAI']]
		]);
	});

	test('leaves out machines the filter picks nothing on', () => {
		expect(machineGroups(list, { ...any, q: 'llama3' }).map((g) => g.name)).toEqual([
			'Desktop',
			'Homelab'
		]);
		expect(machineGroups(list, { ...any, q: 'nothing' })).toEqual([]);
	});
});

describe('counts', () => {
	test('leaves out runners that went away', () => {
		const withGoneModels = {
			...list,
			runners: [...list.runners, { ...gone, models: [model('m', 'loaded')] }]
		};
		expect(counts(withGoneModels)).toEqual({ runners: 4, models: 3, loaded: 1 });
		expect(counts({ find: true, baseUrl: '', leftOut: [], runners: [] })).toEqual({
			runners: 0,
			models: 0,
			loaded: 0
		});
	});
});

describe('clientNames', () => {
	test('pins the machine only for a name on more than one', () => {
		const name = clientNames(list);
		expect(name(ollama, ollama.models[0])).toBe('llama3.2:3b@Desktop');
		expect(name(far, far.models[0])).toBe('llama3.2:3b@Homelab');
		expect(name(ollama, ollama.models[1])).toBe('qwen3:8b');
	});

	test('takes two runners on one machine as one', () => {
		const twice = runner({ name: 'Ollama 2', models: [model('qwen3:8b')] });
		const name = clientNames({ ...list, runners: [ollama, twice] });
		expect(name(twice, twice.models[0])).toBe('qwen3:8b');
	});
});

describe('requestsText', () => {
	test('counts the requests of the last hour, and the failed ones if any', () => {
		expect(requestsText({ requests1h: 0, errors1h: 0 })).toBe('');
		expect(requestsText({ requests1h: 1, errors1h: 0 })).toBe('1 request in the last hour');
		expect(requestsText({ requests1h: 247, errors1h: 5 })).toBe(
			'247 requests in the last hour, 5 failed'
		);
		expect(requestsText({ requests1h: 12500, errors1h: 1200 })).toBe(
			'12,500 requests in the last hour, 1,200 failed'
		);
	});
});

describe('choices', () => {
	test('lists each machine and kind once, kinds by name', () => {
		const twice = runner({ name: 'Ollama 2', models: [] });
		expect(choices({ ...list, runners: [...list.runners, twice] })).toEqual({
			machines: [
				['desk', 'Desktop'],
				['lab', 'Homelab'],
				['nas', 'NAS'],
				['ny', 'New York VPS']
			],
			kinds: [
				['llama-server', 'llama.cpp'],
				['localai', 'LocalAI'],
				['ollama', 'Ollama'],
				['vllm', 'vLLM']
			]
		});
	});
});
