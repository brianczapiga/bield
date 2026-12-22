<!-- Says that the stream has been down for a while, and how old the data is. -->
<script lang="ts">
	import type { ClassValue } from 'svelte/elements';
	import { clock } from '#lib/format.js';
	import { live } from '#lib/live.svelte.js';

	interface Props {
		class?: ClassValue;
	}

	let { class: className }: Props = $props();

	/**
	 * Whether the stream has been down long enough to say so. A restart of the
	 * hub drops it for a moment, and that isn't worth a notice.
	 */
	let unreachable = $state(false);
	$effect(() => {
		if (live.connection !== 'reconnecting') {
			unreachable = false;
			return;
		}
		const timer = setTimeout(() => (unreachable = true), 4000);
		return () => clearTimeout(timer);
	});
</script>

{#if unreachable}
	<p
		role="status"
		class={['border-amber/25 bg-amber/5 px-4 py-2 text-[13px] text-amber-fg', className]}
	>
		Can't reach Bield{live.receivedAt > 0
			? `, so this is what it sent at ${clock(live.receivedAt)}`
			: ''}. Trying again.
	</p>
{/if}
