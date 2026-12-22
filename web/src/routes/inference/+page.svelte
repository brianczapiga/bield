<script lang="ts">
	import Cpu from '@lucide/svelte/icons/cpu';
	import { untrack } from 'svelte';
	import { afterNavigate, goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { isAdmin } from '#lib/access.js';
	import { request } from '#lib/api/client.js';
	import type { InferenceList, InferenceModel, InferenceRunner } from '#lib/api/types.js';
	import AddAgent from '#lib/devices/AddAgent.svelte';
	import { ago, bytes, timeOfDay } from '#lib/format.js';
	import {
		choices,
		clientNames,
		counts,
		machineGroups,
		modelState,
		parseFilter,
		requestsText,
		runnerNames,
		states
	} from '#lib/inference/inference.js';
	import { live } from '#lib/live.svelte.js';
	import type { Tone } from '#lib/status.js';
	import Badge from '#lib/ui/Badge.svelte';
	import Button from '#lib/ui/Button.svelte';
	import { buttonClass } from '#lib/ui/button.js';
	import Card from '#lib/ui/Card.svelte';
	import CopyButton from '#lib/ui/CopyButton.svelte';
	import EmptyState from '#lib/ui/EmptyState.svelte';
	import ErrorState from '#lib/ui/ErrorState.svelte';
	import Input from '#lib/ui/Input.svelte';
	import PageHeader from '#lib/ui/PageHeader.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Skeleton from '#lib/ui/Skeleton.svelte';

	let list = $state.raw<InferenceList | null>(null);
	let error = $state<string | null>(null);
	let loading = false;
	let again = false;

	async function load() {
		if (loading) {
			again = true;
			return;
		}
		loading = true;
		try {
			list = await request<InferenceList>('GET', 'inference');
			error = null;
		} catch (err) {
			error = err instanceof Error ? err.message : String(err);
		} finally {
			loading = false;
			if (again) {
				again = false;
				void load();
			}
		}
	}

	// Each snapshot from the stream is when to read the runners again, as on
	// the Threads page.
	$effect(() => {
		if (live.receivedAt > 0) {
			untrack(() => void load());
		}
	});

	const now = $derived(live.snapshot ? Date.parse(live.snapshot.generatedAt) : Date.now());

	// The search and filters are in the URL, and the search box keeps its own
	// copy while someone types in it, as on the Threads page.
	const filter = $derived(parseFilter(page.url.searchParams));
	let query = $state(untrack(() => page.url.searchParams.get('q') ?? ''));
	let typing = false;
	afterNavigate(({ type }) => {
		if (type === 'goto' && typing) {
			return;
		}
		const q = page.url.searchParams.get('q') ?? '';
		if (query.trim() !== q) {
			query = q;
		}
	});

	function setParam(key: string, value: string) {
		const url = new URL(page.url.href);
		if (value) {
			url.searchParams.set(key, value);
		} else {
			url.searchParams.delete(key);
		}
		goto(url, { replace: true, reset: false });
	}

	function clear() {
		query = '';
		goto(resolve('/inference'), { replace: true, reset: false });
	}

	const groups = $derived(list ? machineGroups(list, { ...filter, q: query }) : []);
	const total = $derived(list ? counts(list) : { runners: 0, models: 0, loaded: 0 });
	const name = $derived(list ? clientNames(list) : (_: InferenceRunner, m: InferenceModel) => m.id);
	const picks = $derived(list ? choices(list) : { machines: [], kinds: [] });
	const hub = $derived(live.snapshot?.devices.find((d) => d.measuredBy === 'hub'));
	let installing = $state(false);

	const tones: Record<string, Tone> = {
		up: 'green',
		loaded: 'green',
		available: 'blue',
		'needs-key': 'amber',
		'not-served': 'amber',
		error: 'red'
	};
	const stateLabel = (s: string) => states[s as keyof typeof states] ?? (s === 'up' ? 'Up' : s);
	const servedLabels: Record<string, string> = {
		ssh: 'served over SSH',
		tailnet: 'served on the tailnet',
		local: 'served here'
	};
</script>

<PageHeader
	title="Inference"
	description="The local model runners on your machines, such as Ollama, LM Studio and vLLM, and the models they serve."
/>

{#if error && !list}
	<Card>
		<ErrorState title="Couldn't load the runners" message={error} icon={Cpu} onretry={load} />
	</Card>
{:else if !list}
	<div class="space-y-6">
		<Skeleton class="h-14 w-full max-w-xl" />
		<Skeleton class="h-40 rounded-lg" />
	</div>
{:else if !list.find}
	<Card>
		<EmptyState title="Bield isn't looking for model runners" icon={Cpu}>
			Turn on <span class="text-fg">Find local model runners</span> in Settings, and agents 1.7.0 or
			newer look for the runners on their machines.
			{#if isAdmin(page.data.me)}
				<div class="mt-3">
					<a href={`${resolve('/settings')}?tab=inference`} class={buttonClass('primary', 'xs')}>
						Open Settings
					</a>
				</div>
			{/if}
		</EmptyState>
	</Card>
{:else}
	{#if hub && (!hub.agent || installing)}
		<div class="mb-4 flex flex-wrap items-center gap-x-3 gap-y-1">
			<p class="text-[12px] leading-5 text-fg-faint">
				Bield runs on {hub.name} and measures it itself, but needs an agent there to find its runners.
			</p>
			{#if isAdmin(page.data.me)}
				<AddAgent device={hub} label="Install the agent" size="xs" bind:open={installing} />
			{/if}
		</div>
	{/if}
	{#if list.runners.length === 0}
		<Card>
			<EmptyState title="No runners found" icon={Cpu}>
				Bield looks for {runnerNames.join(', ')} and other OpenAI-compatible servers on the machines with
				agent 1.7.0 or newer.
			</EmptyState>
		</Card>
	{:else}
		<dl class="mb-6 grid grid-cols-3 gap-x-6 gap-y-4 sm:max-w-md">
			{#each [['Runners', total.runners], ['Models', total.models], ['Loaded', total.loaded]] as [label, value] (label)}
				<div>
					<dt class="text-[12px] leading-4 text-fg-subtle">{label}</dt>
					<dd class="mt-1 font-mono text-[22px] leading-7 text-fg">{value}</dd>
				</div>
			{/each}
		</dl>

		<div class="mb-6 max-w-xl">
			<p class="text-[12px] leading-4 text-fg-subtle">OpenAI-compatible address</p>
			<div
				class="mt-1 flex items-center gap-2 rounded-lg border border-line bg-canvas py-1.5 pr-1.5 pl-3"
			>
				<code
					class="min-w-0 flex-1 overflow-x-auto font-mono text-[12.5px] whitespace-nowrap text-fg"
				>
					{list.baseUrl}
				</code>
				<CopyButton value={list.baseUrl} label="Copy address" />
			</div>
			<p class="mt-1.5 text-[12px] leading-5 text-fg-faint">
				Clients use one of Bield's API tokens as their API key.
				{#if isAdmin(page.data.me)}
					<a
						href={`${resolve('/settings')}?tab=tokens`}
						class="text-fg-muted underline decoration-line-heavy underline-offset-4 hover:text-fg"
					>
						Make one in Settings
					</a>.
				{:else}
					Ask an admin for one.
				{/if}
			</p>
		</div>

		<div class="mb-4 flex flex-wrap items-center gap-2">
			<Input
				bind:value={query}
				oninput={(e) => setParam('q', e.currentTarget.value.trim())}
				onfocus={() => (typing = true)}
				onblur={() => (typing = false)}
				type="search"
				placeholder="Search models"
				aria-label="Search models"
				class="h-7.5! w-full text-[13px]! sm:w-64"
			/>
			<Select
				size="sm"
				value={filter.device}
				onchange={(e) => setParam('device', e.currentTarget.value)}
				aria-label="Machine"
			>
				<option value="">Any machine</option>
				{#each picks.machines as [id, label] (id)}
					<option value={id}>{label}</option>
				{/each}
			</Select>
			<Select
				size="sm"
				value={filter.kind}
				onchange={(e) => setParam('kind', e.currentTarget.value)}
				aria-label="Runner"
			>
				<option value="">Any runner</option>
				{#each picks.kinds as [kind, label] (kind)}
					<option value={kind}>{label}</option>
				{/each}
			</Select>
			<Select
				size="sm"
				value={filter.state}
				onchange={(e) => setParam('state', e.currentTarget.value)}
				aria-label="State"
			>
				<option value="">Any state</option>
				{#each Object.entries(states) as [s, label] (s)}
					<option value={s}>{label}</option>
				{/each}
			</Select>
		</div>

		{#if groups.length === 0}
			<Card>
				<EmptyState title="No models match" icon={Cpu}>
					<Button size="xs" onclick={clear}>Show every runner</Button>
				</EmptyState>
			</Card>
		{:else}
			<div class="space-y-4">
				{#each groups as g (g.device)}
					<Card
						title={g.name}
						description={g.stale
							? `Stopped reporting, last seen ${ago(g.lastSeenAt, now)}`
							: undefined}
						class={g.stale ? 'opacity-55' : undefined}
					>
						<ul class="divide-y divide-line" data-machine={g.name}>
							{#each g.runners as { runner: r, models } (`${r.kind}:${r.name}`)}
								<li
									class={['px-4 py-2.5', r.status === 'gone' && 'opacity-55']}
									data-status={r.status}
								>
									<div class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[13px]">
										<span class="text-fg">{r.name}</span>
										{#if r.version}
											<span class="text-fg-faint">{r.version}</span>
										{/if}
										{#if r.port}
											<span class="font-mono text-[12px] text-fg-muted">:{r.port}</span>
										{/if}
										{#if r.unit || r.container || r.process}
											<span class="font-mono text-[12px] text-fg-muted">
												{r.unit ?? r.container ?? r.process}
											</span>
										{/if}
										{#if r.status !== 'up' && r.status !== 'gone'}
											<Badge tone={tones[r.status] ?? 'gray'}>{stateLabel(r.status)}</Badge>
										{/if}
										<span class="ml-auto text-[12px] text-fg-faint">
											{#if r.status === 'gone'}
												went away {timeOfDay(r.lastEvent.at)}
											{:else}
												{r.served === 'no'
													? `not served: ${r.servedReason}`
													: servedLabels[r.served]}
												· {r.lastEvent.text}
												{timeOfDay(r.lastEvent.at)}
											{/if}
										</span>
									</div>
									{#if r.status === 'needs-key'}
										<p class="mt-1 text-[12px] text-fg-subtle">
											Needs its own API key; Bield can't use it yet.
										</p>
									{:else if r.status === 'error' && r.error}
										<p class="mt-1 font-mono text-[12px] text-red-fg">{r.error}</p>
									{:else if r.status === 'up' && r.models.length === 0}
										<p class="mt-1 text-[12px] text-fg-subtle">No models.</p>
									{/if}
									{#if models.length}
										<ul class="mt-1.5 space-y-1">
											{#each models as m (m.id)}
												{@const s = modelState(r, m)}
												<li class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[12px]">
													<span class="font-mono text-[13px] text-fg">{m.id}</span>
													<CopyButton value={name(r, m)} label="Copy model name" />
													<Badge tone={tones[s] ?? 'gray'}>{stateLabel(s)}</Badge>
													<span class="text-fg-faint">
														{[
															m.type !== 'unknown' && m.type,
															m.ctx && `${m.ctx.toLocaleString('en')} context`,
															m.size && bytes(m.size),
															m.quant
														]
															.filter(Boolean)
															.join(' · ')}
													</span>
													{#if requestsText(m)}
														<span class="text-fg-subtle">{requestsText(m)}</span>
													{/if}
												</li>
											{/each}
										</ul>
									{/if}
								</li>
							{/each}
						</ul>
						{#if g.leftOut}
							<p class="border-t border-line px-4 py-2 text-[12px] text-fg-faint">
								Bield listed the first 20 runners (or 200 models a runner); {g.leftOut} more left out.
							</p>
						{/if}
					</Card>
				{/each}
			</div>
		{/if}
	{/if}
{/if}
