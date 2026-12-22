// How the Inference page shows the model runners on the tailnet's machines,
// from GET /api/inference: which runners and models the search and filters
// pick, grouped by machine, and what the page counts. The hub leaves a
// runner's port, process, unit and container out for viewers.

import type { InferenceList, InferenceModel, InferenceRunner } from '#lib/api/types.js';

/** The runners Bield looks for, as inference.Labels names them. */
export const runnerNames = [
	'Ollama',
	'LM Studio',
	'vLLM',
	'SGLang',
	'llama.cpp',
	'llamafile',
	'llama-swap',
	'LocalAI',
	'text-generation-webui',
	'TGI',
	'Jan',
	'KoboldCpp',
	'Xinference',
	'MLX LM',
	'TabbyAPI',
	'Aphrodite',
	'LMDeploy',
	'Docker Model Runner',
	'NVIDIA NIM',
	'MLC LLM',
	'Lemonade'
];

/** The states the filter picks: a model's, and then a runner's without models. */
export const states = {
	loaded: 'Loaded',
	available: 'Available',
	'not-served': 'Not served',
	'needs-key': 'Needs a key',
	stopped: 'Stopped',
	error: 'Error',
	gone: 'Went away'
} as const;

export type State = keyof typeof states;

/** The search and filters, which the page keeps in its URL. '' is any. */
export interface InferenceFilter {
	q: string;
	device: string;
	kind: string;
	state: State | '';
}

export function parseFilter(params: Pick<URLSearchParams, 'get'>): InferenceFilter {
	const state = params.get('state') ?? '';
	return {
		q: params.get('q') ?? '',
		device: params.get('device') ?? '',
		kind: params.get('kind') ?? '',
		state: state in states ? (state as State) : ''
	};
}

/** A model's state: not served when Bield can't reach its runner, else what the runner says. */
export function modelState(r: InferenceRunner, m: InferenceModel): string {
	return r.served === 'no' ? 'not-served' : m.state || 'up';
}

/**
 * The models of r that filter f picks, or null if it picks none of r. A
 * runner without picked models shows when no search is on and the state
 * filter is its own.
 */
export function pickModels(r: InferenceRunner, f: InferenceFilter): InferenceModel[] | null {
	if ((f.device && r.device !== f.device) || (f.kind && r.kind !== f.kind)) {
		return null;
	}
	const q = f.q.trim().toLowerCase();
	const models = r.models.filter(
		(m) => (!q || m.id.toLowerCase().includes(q)) && (!f.state || modelState(r, m) === f.state)
	);
	if (models.length) {
		return models;
	}
	const own =
		!f.state ||
		f.state === r.status ||
		(f.state === 'not-served' && r.served === 'no' && r.status !== 'gone');
	return !q && own ? r.models : null;
}

export interface MachineGroup {
	device: string;
	name: string;
	stale: boolean;
	lastSeenAt: string;
	/** How many runners or models its agent left out of its report. */
	leftOut: number;
	runners: { runner: InferenceRunner; models: InferenceModel[] }[];
}

/** The machines with runners the filter picks, in the list's order, by machine name. */
export function machineGroups(list: InferenceList, f: InferenceFilter): MachineGroup[] {
	const groups = new Map<string, MachineGroup>();
	for (const runner of list.runners) {
		const models = pickModels(runner, f);
		if (!models) {
			continue;
		}
		let g = groups.get(runner.device);
		if (!g) {
			g = {
				device: runner.device,
				name: runner.deviceName,
				stale: runner.stale,
				lastSeenAt: runner.lastSeenAt,
				leftOut: list.leftOut.find((l) => l.device === runner.device)?.count ?? 0,
				runners: []
			};
			groups.set(runner.device, g);
		}
		g.runners.push({ runner, models });
	}
	return [...groups.values()];
}

/** The runners, models and loaded models, leaving out runners that went away. */
export function counts(list: InferenceList) {
	const here = list.runners.filter((r) => r.status !== 'gone');
	const models = here.flatMap((r) => r.models);
	return {
		runners: here.length,
		models: models.length,
		loaded: models.filter((m) => m.state === 'loaded').length
	};
}

/**
 * The name a client asks for a model by: its ID, and model@machine when the
 * ID is on more than one machine.
 */
export function clientNames(
	list: InferenceList
): (r: InferenceRunner, m: InferenceModel) => string {
	const machines = new Map<string, Set<string>>();
	for (const r of list.runners) {
		for (const m of r.models) {
			machines.set(m.id, (machines.get(m.id) ?? new Set()).add(r.device));
		}
	}
	return (r, m) => ((machines.get(m.id)?.size ?? 0) > 1 ? `${m.id}@${r.deviceName}` : m.id);
}

/**
 * The requests Bield sent a model in the last hour, such as "12,500 requests
 * in the last hour, 1,200 failed", or '' if it sent none. The numbers have
 * separators, as the model's context does.
 */
export function requestsText(m: Pick<InferenceModel, 'requests1h' | 'errors1h'>): string {
	if (!m.requests1h) {
		return '';
	}
	const n = (count: number) => count.toLocaleString('en');
	const text = `${n(m.requests1h)} ${m.requests1h === 1 ? 'request' : 'requests'} in the last hour`;
	return m.errors1h ? `${text}, ${n(m.errors1h)} failed` : text;
}

/** The machines and kinds of runner the filters can pick, in the list's order. */
export function choices(list: InferenceList) {
	const machines = new Map<string, string>();
	const kinds = new Map<string, string>();
	for (const r of list.runners) {
		machines.set(r.device, r.deviceName);
		kinds.set(r.kind, r.name.replace(/ \d+$/u, ''));
	}
	return { machines: [...machines], kinds: [...kinds].sort((a, b) => a[1].localeCompare(b[1])) };
}
