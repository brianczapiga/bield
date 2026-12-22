<!--
	A machine on the network map in a small frame: MachineCard on two lines,
	so a dashboard's card has room for more of them.
-->
<script lang="ts">
	import { resolve } from '$app/paths';
	import type { Device, Thresholds } from '#lib/api/types.js';
	import { limitsOf } from '#lib/device.js';
	import { osLabel, percent, ratio, since } from '#lib/format.js';
	import { routeLabel } from '#lib/tailnet.js';
	import StatusDot from '#lib/ui/StatusDot.svelte';

	interface Props {
		device: Device;
		thresholds: Thresholds;
		/** It's off and nobody needs to know. */
		quiet: boolean;
		/** It has an alert nobody has acknowledged, so its lamp breathes. */
		breathe: boolean;
		/** When "offline for" is measured from, in Unix milliseconds. */
		now: number;
	}

	let { device: d, thresholds, quiet, breathe, now }: Props = $props();

	const m = $derived(d.online ? d.metrics : undefined);
	const limits = $derived(limitsOf(d, thresholds));
	const disk = $derived(ratio(m?.disk?.used, m?.disk?.total));
</script>

{#snippet number(label: string, value: number, warn: number, crit = Infinity)}
	<span>
		{label}
		<span
			class={[
				'font-mono',
				value >= crit ? 'text-red-fg' : value >= warn ? 'text-amber-fg' : 'text-fg-muted'
			]}
		>
			{percent(value)}
		</span>
	</span>
{/snippet}

<a
	href={resolve('/devices/[id]', { id: d.id })}
	target="_blank"
	rel="noopener"
	class={[
		'flex flex-col gap-0.5 rounded-lg border border-line px-3 py-2 transition-colors hover:border-track-dim hover:bg-hover focus-visible:rounded-lg',
		d.online ? 'bg-raised' : 'bg-surface'
	]}
>
	<span class="flex h-4.5 items-center gap-2">
		<StatusDot status={d.status} {quiet} {breathe} small />
		<span
			class={[
				'min-w-0 flex-1 truncate text-[13.5px] leading-4.5 font-medium',
				quiet ? 'text-fg-muted' : 'text-fg'
			]}
		>
			{d.name}
		</span>
		<span class="shrink-0 font-mono text-[11px] leading-4 text-fg-faint">{routeLabel(d)}</span>
	</span>
	<span class="flex h-4 items-center justify-between gap-3 pl-3.75 text-[12px] leading-4">
		{#if !d.online}
			<span class={['truncate', quiet ? 'text-fg-faint' : 'text-red-fg']}>
				Offline{d.lastSeen ? ` ${since(d.lastSeen, now)}` : ''}
			</span>
		{:else if d.status === 'attention'}
			<span class="truncate text-amber-fg" title={d.statusReason}>{d.statusReason}</span>
		{:else}
			<span class="truncate text-fg-faint">{osLabel(d.os)}</span>
		{/if}
		{#if m}
			<span class="flex shrink-0 gap-2.5 text-[11px] text-fg-faint">
				{#if m.cpu != null}
					{@render number('CPU', m.cpu, limits.cpu)}
				{/if}
				{#if disk !== null}
					{@render number('Disk', disk, limits.disk, limits.diskCritical)}
				{/if}
			</span>
		{/if}
	</span>
</a>
