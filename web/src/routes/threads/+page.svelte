<script lang="ts">
	import MessagesSquare from '@lucide/svelte/icons/messages-square';
	import { untrack } from 'svelte';
	import { afterNavigate, goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import type { ThreadList } from '#lib/api/types.js';
	import { toolName } from '#lib/coding/coding.js';
	import { ago, plural } from '#lib/format.js';
	import { live } from '#lib/live.svelte.js';
	import { getThreads } from '#lib/threads/api.js';
	import ThreadRow from '#lib/threads/ThreadRow.svelte';
	import {
		machineCards,
		parseThreadFilter,
		reports,
		stateLabels,
		threadMachines,
		threadStates,
		threadTools,
		filtering
	} from '#lib/threads/threads.js';
	import Button from '#lib/ui/Button.svelte';
	import Card from '#lib/ui/Card.svelte';
	import EmptyState from '#lib/ui/EmptyState.svelte';
	import ErrorState from '#lib/ui/ErrorState.svelte';
	import Input from '#lib/ui/Input.svelte';
	import PageHeader from '#lib/ui/PageHeader.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Skeleton from '#lib/ui/Skeleton.svelte';

	let list = $state.raw<ThreadList | null>(null);
	let error = $state<string | null>(null);
	let loading = false;
	let again = false;

	async function load() {
		if (loading) {
			// One is on its way, and this asks for what it may have missed.
			again = true;
			return;
		}
		loading = true;
		try {
			list = await getThreads();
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

	// Each snapshot from the stream is when to read the threads again: the hub
	// sends one as soon as an agent's report changes them, and every few
	// seconds anyway, so the page needs no timer of its own.
	$effect(() => {
		if (live.receivedAt > 0) {
			untrack(() => void load());
		}
	});

	const now = $derived(live.snapshot ? Date.parse(live.snapshot.generatedAt) : Date.now());

	// The search and filters are in the URL, so a link can point at them. The
	// search box has its own copy, so typing isn't held up by each change of
	// the URL. The copy follows the URL after every navigation but the ones
	// typing in the box makes, where the URL catches up with the box rather
	// than the other way: a link to the page, or going back or forward, sets
	// the box even while it has the focus.
	const filter = $derived(parseThreadFilter(page.url.searchParams));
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
	const picked = $derived({ ...filter, q: query });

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
		goto(resolve('/threads'), { replace: true, reset: false });
	}

	const cards = $derived(list ? machineCards(list, picked) : []);
	const watched = $derived(list?.devices.some((d) => d.reason !== 'watch-off') ?? false);
	const unwatched = $derived(list?.devices.filter((d) => d.reason === 'watch-off').length ?? 0);
	const tools = $derived(list ? threadTools(list, filter.tool) : []);
	const machines = $derived(list ? threadMachines(list, filter.device) : []);

	const tiles = $derived([
		{ label: 'Waiting on you', value: list?.counts.waiting ?? 0, stand: true },
		{ label: 'Working', value: list?.counts.working ?? 0 },
		{ label: 'Idle', value: list?.counts.idle ?? 0 },
		{ label: 'Machines reporting', value: list?.counts.machines ?? 0 }
	]);
</script>

{#snippet aiUsage()}
	<a
		href={resolve('/devices/coding')}
		class="text-fg underline decoration-line-heavy underline-offset-4"
	>
		AI usage
	</a>
{/snippet}

<PageHeader
	title="Threads"
	description="The live sessions of Claude Code, Codex, OpenCode and Pi on your machines, and which of them wait on you."
/>

{#if error && !list}
	<Card>
		<ErrorState
			title="Couldn't load the threads"
			message={error}
			icon={MessagesSquare}
			onretry={load}
		/>
	</Card>
{:else if !list}
	<div class="space-y-6">
		<Skeleton class="h-14 w-full max-w-xl" />
		<Skeleton class="h-40 rounded-lg" />
	</div>
{:else if !watched}
	<Card>
		<EmptyState title="No machine is watched" icon={MessagesSquare}>
			Threads come from the agents of the machines whose AI tools Bield watches. Turn it on with
			<span class="text-fg">Watch all</span> on {@render aiUsage()}, or on a machine's page. It
			needs agent 1.6.0 or newer on Linux or macOS, or 1.7.0 or newer on Windows for Claude Code and
			Codex.
		</EmptyState>
	</Card>
{:else}
	<dl class="mb-6 grid grid-cols-2 gap-x-6 gap-y-4 sm:grid-cols-4">
		{#each tiles as t (t.label)}
			<div class="min-w-0">
				<dt class="text-[12px] leading-4 text-fg-subtle">{t.label}</dt>
				<dd
					class={[
						'mt-1 font-mono text-[22px] leading-7',
						t.stand && t.value > 0 ? 'text-amber-fg' : 'text-fg'
					]}
				>
					{t.value}
				</dd>
			</div>
		{/each}
	</dl>

	<div class="mb-4 flex flex-wrap items-center gap-2">
		<Input
			bind:value={query}
			oninput={(e) => setParam('q', e.currentTarget.value.trim())}
			onfocus={() => (typing = true)}
			onblur={() => (typing = false)}
			type="search"
			placeholder="Search threads"
			aria-label="Search threads"
			class="h-7.5! w-full text-[13px]! sm:w-64"
		/>
		<Select
			size="sm"
			value={filter.state}
			onchange={(e) => setParam('state', e.currentTarget.value)}
			aria-label="State"
		>
			<option value="">Any state</option>
			{#each threadStates as s (s)}
				<option value={s}>{stateLabels[s]}</option>
			{/each}
		</Select>
		<Select
			size="sm"
			value={filter.tool}
			onchange={(e) => setParam('tool', e.currentTarget.value)}
			aria-label="Tool"
		>
			<option value="">Any tool</option>
			{#each tools as tool (tool)}
				<option value={tool}>{toolName(tool)}</option>
			{/each}
		</Select>
		<Select
			size="sm"
			value={filter.device}
			onchange={(e) => setParam('device', e.currentTarget.value)}
			aria-label="Machine"
		>
			<option value="">Any machine</option>
			{#each machines as d (d.id)}
				<option value={d.id}>{d.name}</option>
			{/each}
		</Select>
	</div>

	{#if unwatched > 0}
		<p class="mb-4 text-[12px] leading-5 text-fg-faint">
			Bield isn't watching the AI tools on {plural(unwatched, 'more machine', 'more machines')} with an
			agent, so their threads don't show. Turn it on with Watch all on {@render aiUsage()}.
		</p>
	{/if}

	{#if cards.length === 0}
		<Card>
			<EmptyState title="No threads match" icon={MessagesSquare}>
				<Button size="xs" onclick={clear}>Show every thread</Button>
			</EmptyState>
		</Card>
	{:else}
		<div class="space-y-4">
			{#each cards as { device: d, threads } (d.id)}
				<Card
					title={d.name}
					description={d.stale
						? `Stopped reporting, last seen ${ago(d.lastReport, now)}`
						: d.reporting
							? `${plural(threads.length, 'thread')}${d.leftOut ? `, and ${d.leftOut} more it left out` : ''}`
							: undefined}
				>
					{#if threads.length}
						<ul class="divide-y divide-line">
							{#each threads as t (`${t.tool}:${t.id}`)}
								<ThreadRow thread={t} seenAt={d.lastReport} {now} machine={d} />
							{/each}
						</ul>
					{:else}
						<p class="px-4 py-3 text-[13px] text-fg-subtle">
							{#if d.reason === 'agent-too-old'}
								Update the agent to 1.6.0 to see its threads, on the <a
									href={resolve('/devices/agents')}
									class="text-fg underline decoration-line-heavy underline-offset-4"
								>
									Agents
								</a> page.
							{:else if d.reason === 'windows'}
								Update the Windows agent to 1.7.0 to see its threads.
							{:else if reports(d)}
								No live threads.
							{:else}
								No report yet. Its agent sends its threads with its next heartbeat.
							{/if}
						</p>
					{/if}
				</Card>
			{/each}
		</div>
	{/if}
{/if}
