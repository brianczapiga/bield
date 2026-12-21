<!--
	What someone sees instead of the app when they can't view Bield, or when
	the hub didn't say who they are.
-->
<script lang="ts">
	import { auth, signIn } from '#lib/auth.svelte.js';
	import { changeSession } from '#lib/api/client.js';

	import { page } from '$app/state';
	import { addViewerCommand, lookupFailed, whyCantView } from '#lib/access.js';
	import Button from '#lib/ui/Button.svelte';
	import CodeLine from '#lib/ui/CodeLine.svelte';
	import StatusDot from '#lib/ui/StatusDot.svelte';
	import Logo from './Logo.svelte';

	let failure = $state('');
	async function tailscale() {
		try {
			await changeSession('tailscale/login');
		} catch {
			failure = 'Couldn’t sign in with Tailscale. Check your connection and try again.';
		}
	}
	const me = $derived(page.data.me);
	const command = $derived(me ? addViewerCommand(me) : undefined);
	/**
	 * Whether asking again could help: the hub didn't answer, Bield couldn't
	 * tell who they are or what their role is, or an admin can still add them.
	 */
	const canRetry = $derived(!me || me.signedIn || lookupFailed(me));
</script>

<svelte:head>
	<title>Bield</title>
</svelte:head>

<main class="grid min-h-dvh place-items-center p-6">
	<section class="w-full max-w-md card p-6">
		<div class="flex items-center gap-2.5">
			<span
				class="flex size-7 items-center justify-center rounded-md border border-line-strong bg-raised text-fg"
			>
				<Logo class="size-4" />
			</span>
			<h1 class="text-[16px] font-semibold tracking-[-0.01em]">Bield</h1>
		</div>
		{#if signIn.prompt}
			<p class="mt-4 text-sm text-fg-muted">{signIn.prompt.message}</p>
			<div class="mt-4 flex flex-wrap gap-2">
				<Button variant="primary" onclick={auth.manual}>Sign in with OIDC</Button>
				{#if signIn.prompt.both}
					<Button onclick={tailscale}>Sign in with Tailscale</Button>
				{/if}
			</div>
			{#if failure}<p class="mt-4 text-sm text-red-fg">{failure}</p>{/if}
		{:else if me}
			<p class="mt-4 text-[14px] text-fg-muted">{whyCantView(me)}</p>
			{#if me.auth_mode === 'both'}
				<Button class="mt-4" onclick={auth.manual}>Sign in with OIDC</Button>
			{/if}
			{#if command}
				<p class="mt-4 mb-2 text-[13px] text-fg-subtle">
					They can run this on the machine Bield runs on:
				</p>
				<CodeLine {command} />
			{/if}
		{:else}
			<p class="mt-4 flex items-center gap-2 text-[14px] text-red-fg">
				<StatusDot status="offline" />
				Can't reach the hub: {page.data.hubError}
			</p>
		{/if}
		{#if !signIn.prompt && canRetry}
			<Button class="mt-4" onclick={() => location.reload()}>Try again</Button>
		{/if}
	</section>
</main>
