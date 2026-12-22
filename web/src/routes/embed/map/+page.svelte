<!-- The network map on its own, for a frame on another site, such as a Home Assistant dashboard. -->
<script lang="ts">
	import { live } from '#lib/live.svelte.js';
	import NetworkMap from '#lib/map/NetworkMap.svelte';
	import Skeleton from '#lib/ui/Skeleton.svelte';
</script>

{#if live.snapshot}
	<NetworkMap snapshot={live.snapshot} embedded />
{:else}
	<Skeleton class="h-80 rounded-lg" />
{/if}
