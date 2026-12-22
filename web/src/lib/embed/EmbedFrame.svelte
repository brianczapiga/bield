<!--
	What's around a page that another site shows in a frame: no sidebar, header
	or shortcuts, only the live stream and the theme. The hub lets only this
	page be framed, and the browser checks that only when it loads, so links in
	it have to open a new tab rather than another page of the app.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import { page } from '$app/state';
	import { canView } from '#lib/access.js';
	import { connect, live } from '#lib/live.svelte.js';
	import NoAccess from '#lib/shell/NoAccess.svelte';
	import Unreachable from '#lib/shell/Unreachable.svelte';
	import { checkRole } from '#lib/shell/session.js';
	import { embedTheme } from './theme.js';

	interface Props {
		children: Snippet;
	}

	let { children }: Props = $props();

	const light = new MediaQuery('prefers-color-scheme: light');
	const theme = $derived(embedTheme(page.url.searchParams.get('theme'), light.current));
	$effect.pre(() => {
		const root = document.documentElement;
		root.dataset.theme = theme;
		return () => delete root.dataset.theme;
	});

	const allowed = $derived(canView(page.data.me));
	$effect(() => (allowed ? connect({ onDrop: checkRole }) : undefined));
</script>

{#if allowed}
	<main class="min-h-dvh bg-surface p-3">
		<Unreachable class="mb-3 rounded-lg border" />
		{@render children()}
	</main>
{:else}
	<NoAccess />
{/if}

<svelte:head>
	<title>{live.name}</title>
</svelte:head>
