<script lang="ts">
	import './layout.css';
	import { signIn } from '#lib/auth.svelte.js';

	import { Tooltip } from 'bits-ui';
	import favicon from '#lib/assets/favicon.svg';
	import { page } from '$app/state';
	import { canView } from '#lib/access.js';
	import EmbedFrame from '#lib/embed/EmbedFrame.svelte';
	import NoAccess from '#lib/shell/NoAccess.svelte';
	import Shell from '#lib/shell/Shell.svelte';
	import type { LayoutProps } from './$types';

	let { data, children }: LayoutProps = $props();
</script>

<svelte:head>
	<link rel="icon" href={favicon} />
</svelte:head>

<Tooltip.Provider delayDuration={300}>
	{#if !signIn.prompt && page.route.id === '/embed/map'}
		<EmbedFrame>{@render children()}</EmbedFrame>
	{:else if !signIn.prompt && canView(data.me)}
		<Shell>{@render children()}</Shell>
	{:else}
		<NoAccess />
	{/if}
</Tooltip.Provider>
