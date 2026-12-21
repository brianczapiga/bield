<script lang="ts">
	import { checkSession } from '#lib/api/client.js';
	import ClipboardPaste from '@lucide/svelte/icons/clipboard-paste';
	import Keyboard from '@lucide/svelte/icons/keyboard';
	import Maximize from '@lucide/svelte/icons/maximize';
	import Minimize from '@lucide/svelte/icons/minimize';
	import Monitor from '@lucide/svelte/icons/monitor';
	import RefreshCw from '@lucide/svelte/icons/refresh-cw';
	import Unplug from '@lucide/svelte/icons/unplug';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import AdminOnly from '#lib/AdminOnly.svelte';
	import { getDesktop } from '#lib/api/client.js';
	import type { DesktopProtocol } from '#lib/api/types.js';
	import { extraKeys, type DesktopQuality, type DesktopStatus } from '#lib/desktop.js';
	import DesktopView from '#lib/desktop/DesktopView.svelte';
	import GuacView from '#lib/desktop/GuacView.svelte';
	import RdpView from '#lib/desktop/RdpView.svelte';
	import { Persisted } from '#lib/files/persisted.svelte.js';
	import { live } from '#lib/live.svelte.js';
	import Button from '#lib/ui/Button.svelte';
	import Card from '#lib/ui/Card.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import EmptyState from '#lib/ui/EmptyState.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import PageHeader from '#lib/ui/PageHeader.svelte';
	import Segmented from '#lib/ui/Segmented.svelte';
	import Skeleton from '#lib/ui/Skeleton.svelte';
	import StatusDot from '#lib/ui/StatusDot.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';

	const deviceId = $derived(page.url.searchParams.get('device'));
	const device = $derived(live.snapshot?.devices.find((d) => d.id === deviceId));
	const devicePage = $derived(
		deviceId ? `${resolve('/devices/[id]', { id: deviceId })}#desktop` : resolve('/devices')
	);

	let view = $state<DesktopView | RdpView | GuacView>();
	let status = $state<DesktopStatus>({ state: 'connecting' });
	$effect(() => {
		if (status.state === 'failed' || status.state === 'closed') checkSession();
	});
	/** A Mac signs in to Screen Sharing with one of its accounts. */
	const mac = $derived(device?.os === 'macOS');
	let fit = $state<'fit' | 'actual'>('fit');
	const quality = new Persisted<DesktopQuality>('bield.desktop.quality', 'fast');
	/** How fast updates come in, in bytes a second, once the view knows. */
	let rate = $state<number>();

	function setQuality(q: DesktopQuality) {
		if (q !== quality.value) {
			quality.value = q;
			rate = undefined;
			view?.reconnect();
		}
	}

	let username = $state('');
	let password = $state('');

	/** A virtual desktop takes the size of the view, and keeps it as the view changes. */
	let virtual = $state(false);
	/** How the browser speaks to the desktop, which the view waits for. */
	let protocol = $state<DesktopProtocol>();
	/** What serves the desktop on the device, such as wayvnc. */
	let server = $state('');
	/** A Windows machine signs in to Remote Desktop with one of its accounts, through guacd. */
	const windows = $derived(protocol === 'guacamole');
	/** Both ask for the name and password each time. */
	const signsIn = $derived(mac || windows);

	// The device says how its desktop speaks, and what serves it. The Mac
	// says who is logged in at its screen, the account to sign in as most of
	// the time, unless the admin typed another already. If Bield can't tell,
	// the VNC view says why it can't open.
	$effect(() => {
		const id = deviceId;
		virtual = false;
		protocol = undefined;
		server = '';
		if (!id) {
			return;
		}
		let stale = false;
		getDesktop(id)
			.then((d) => {
				if (stale) {
					return;
				}
				virtual = d.session === 'virtual';
				server = d.server ?? '';
				protocol = d.protocol;
				if (mac && !username && d.owner) {
					username = d.owner;
				}
			})
			.catch(() => {
				if (!stale) {
					protocol = 'vnc';
				}
			});
		return () => {
			stale = true;
		};
	});

	/** Signs in to the Mac or Windows. Bield keeps neither the name nor the password, so reconnecting asks again. */
	function signIn(e: SubmitEvent) {
		e.preventDefault();
		if (!username || !password) {
			return;
		}
		(view as DesktopView | GuacView | undefined)?.reconnect({ username, password });
		password = '';
	}

	let pasteOpen = $state(false);
	let pasteText = $state('');

	/** The part of the page that goes full screen: the toolbar and the screen. */
	let frame = $state<HTMLElement>();
	let full = $state(false);
	let height = $state(520);

	$effect(() => {
		const el = frame;
		if (!el) {
			return;
		}
		const measure = () => {
			height = Math.max(
				320,
				window.innerHeight - el.getBoundingClientRect().top - window.scrollY - 24
			);
		};
		const onfull = () => {
			full = document.fullscreenElement === el;
			measure();
		};
		measure();
		window.addEventListener('resize', measure);
		document.addEventListener('fullscreenchange', onfull);
		return () => {
			window.removeEventListener('resize', measure);
			document.removeEventListener('fullscreenchange', onfull);
		};
	});

	async function toggleFull() {
		if (document.fullscreenElement) {
			await document.exitFullscreen();
		} else {
			await frame?.requestFullscreen().catch(() => {});
		}
	}

	function sendPaste(how: 'clipboard' | 'type') {
		if (how === 'clipboard') {
			view?.paste(pasteText);
		} else {
			view?.type(pasteText);
		}
		pasteOpen = false;
		pasteText = '';
		// Closing the dialog gives the keyboard back to the Paste button, so
		// the desktop takes it back after that, for Ctrl+V.
		setTimeout(() => view?.focus());
	}

	const dot = $derived(
		status.state === 'open' ? 'online' : status.state === 'connecting' ? 'unknown' : 'offline'
	);
	const open = $derived(status.state === 'open');
	const rdp = $derived(protocol === 'rdp');
	/** Only VNC has a quality to choose and a rate to show. */
	const vnc = $derived(protocol === 'vnc');

	function sendKey(k: { keysym: number; scancode: number }) {
		view?.key(rdp ? k.scancode : k.keysym);
	}
</script>

{#snippet refreshIcon()}<RefreshCw class="size-3.5" />{/snippet}

<AdminOnly>
	<PageHeader
		title={device ? `Desktop of ${device.name}` : 'Desktop'}
		description={mac
			? "The Mac's screen, through Screen Sharing over SSH."
			: windows
				? 'The Windows desktop, through Remote Desktop and guacd over the tailnet.'
				: virtual
					? 'A virtual desktop on the device, through Xvnc over SSH. It keeps running when you close this page.'
					: `The screen of the desktop someone is logged in to, through ${server || 'x11vnc'}${rdp ? ' (RDP)' : ''} over SSH.`}
	>
		{#snippet actions()}
			<a href={devicePage} class="text-[13px] text-fg-muted underline-offset-4 hover:underline">
				{device ? `Back to ${device.name}` : 'Devices'}
			</a>
		{/snippet}
	</PageHeader>

	{#if !live.snapshot}
		<Skeleton class="h-96 rounded-xl" />
	{:else if !deviceId || !device}
		<Card>
			<EmptyState title="No such device" icon={Monitor}>
				Open a desktop from its device's page.
			</EmptyState>
		</Card>
	{:else}
		<section
			bind:this={frame}
			class="flex flex-col overflow-hidden card bg-surface"
			style:height={full ? '100%' : `${height}px`}
		>
			<div class="flex flex-wrap items-center gap-2 border-b border-line bg-canvas/40 px-2 py-1.5">
				<span class="mr-auto flex min-w-0 items-center gap-2 px-1 text-[13px] text-fg-muted">
					<StatusDot status={dot} />
					<span class="truncate">{device.name}</span>
					{#if open && vnc && rate !== undefined}
						<span class="shrink-0 font-mono text-[12px] text-fg-subtle tabular-nums">
							{rate >= 1_000_000
								? `${(rate / 1_000_000).toFixed(1)} MB/s`
								: `${Math.round(rate / 1000)} KB/s`}
						</span>
					{/if}
				</span>
				{#if vnc}
					<Segmented
						label="Quality"
						bind:value={() => quality.value, setQuality}
						options={[
							{ value: 'fast', label: 'Fast' },
							{ value: 'sharp', label: 'Sharp' }
						]}
					/>
				{/if}
				{#if !virtual}
					<Segmented
						label="Size"
						bind:value={fit}
						options={[
							{ value: 'fit', label: 'Fit' },
							{ value: 'actual', label: '1:1' }
						]}
					/>
				{/if}
				<Button size="sm" variant="ghost" disabled={!open} onclick={() => (pasteOpen = true)}>
					<ClipboardPaste class="size-3.5" />
					<span class="max-sm:sr-only">Paste</span>
				</Button>
				{#if !mac}
					<Button size="sm" variant="ghost" disabled={!open} onclick={() => view?.ctrlAltDel()}>
						Ctrl+Alt+Del
					</Button>
				{/if}
				<Button size="sm" variant="ghost" disabled={!open} onclick={() => view?.showKeyboard()}>
					<Keyboard class="size-3.5" />
					<span class="max-sm:sr-only">Keyboard</span>
				</Button>
				<Button size="sm" variant="ghost" onclick={toggleFull}>
					{#if full}<Minimize class="size-3.5" />{:else}<Maximize class="size-3.5" />{/if}
					<span class="max-sm:sr-only">{full ? 'Exit full screen' : 'Full screen'}</span>
				</Button>
				<Button size="sm" variant="ghost" disabled={!open} onclick={() => view?.disconnect()}>
					<Unplug class="size-3.5" />
					<span class="max-sm:sr-only">Disconnect</span>
				</Button>
			</div>

			<div class="relative min-h-0 flex-1 bg-canvas">
				{#if protocol === 'guacamole'}
					<GuacView
						bind:this={view}
						deviceId={device.id}
						scale={fit === 'fit'}
						onstatus={(s) => (status = s)}
					/>
				{:else if protocol === 'rdp'}
					<RdpView
						bind:this={view}
						deviceId={device.id}
						scale={fit === 'fit'}
						onstatus={(s) => (status = s)}
					/>
				{:else if protocol}
					<DesktopView
						bind:this={view}
						deviceId={device.id}
						scale={virtual || fit === 'fit'}
						resize={virtual}
						quality={quality.value}
						signIn={mac}
						onstatus={(s) => (status = s)}
						onrate={(r) => (rate = r)}
					/>
				{/if}
				{#if status.state !== 'open'}
					<div
						class="absolute inset-0 z-10 flex items-center justify-center bg-canvas/85 p-6"
						role="status"
					>
						<div class="max-w-md space-y-3 text-center">
							{#if status.state === 'connecting'}
								<p class="flex items-center justify-center gap-2 text-[13px] text-fg-muted">
									<span
										class="size-3.5 animate-spin rounded-full border-2 border-current border-t-transparent"
										aria-hidden="true"
									></span>
									{mac
										? `Connecting to Screen Sharing on ${device.name}…`
										: windows
											? `Signing in to ${device.name} through Remote Desktop…`
											: virtual
												? `Opening the virtual desktop on ${device.name}…`
												: rdp && server
													? `Opening the desktop of ${device.name} through ${server}…`
													: `Opening the desktop of ${device.name}…`}
								</p>
							{:else if signsIn}
								<form class="mx-auto w-full max-w-xs space-y-3 text-left" onsubmit={signIn}>
									{#if status.message}
										<p
											class={[
												'text-[13px]',
												status.state === 'failed' ? 'text-red-fg' : 'text-fg-muted'
											]}
										>
											{status.message}
										</p>
									{/if}
									<p class="text-[13px] text-fg-muted">
										{#if windows}
											Sign in with an account on {device.name}: its name, such as alice,
											DOMAIN\alice or a Microsoft account's email, and its password, not a PIN.
											Windows checks it, and Bield doesn't keep it.
										{:else}
											Sign in with an account on {device.name}. The Mac checks the password, and
											Bield doesn't keep it.
										{/if}
									</p>
									<Field label="Name">
										<Input
											bind:value={username}
											autocomplete="off"
											autocapitalize="off"
											spellcheck="false"
											required
										/>
									</Field>
									<Field label="Password">
										<Input type="password" bind:value={password} autocomplete="off" required />
									</Field>
									<div class="flex items-center gap-2">
										<Button
											type="submit"
											size="sm"
											variant="primary"
											disabled={!username || !password}
										>
											Sign in
										</Button>
										<a
											href={devicePage}
											class="inline-flex items-center px-2 text-[13px] text-fg-muted hover:text-fg"
										>
											Device page
										</a>
									</div>
								</form>
							{:else}
								<p
									class={[
										'text-[13px]',
										status.state === 'failed' ? 'text-red-fg' : 'text-fg-muted'
									]}
								>
									{status.message}
								</p>
								<div class="flex justify-center gap-2">
									<Button size="sm" icon={refreshIcon} onclick={() => view?.reconnect()}>
										Reconnect
									</Button>
									<a
										href={devicePage}
										class="inline-flex items-center px-2 text-[13px] text-fg-muted hover:text-fg"
									>
										Device page
									</a>
								</div>
							{/if}
						</div>
					</div>
				{/if}
			</div>

			<div class="flex gap-1 overflow-x-auto border-t border-line bg-canvas/40 p-1.5 md:hidden">
				{#each extraKeys as k (k.label)}
					<button
						type="button"
						class="h-8 min-w-10 shrink-0 rounded-md border border-line-strong bg-surface px-2 font-mono text-[12px] text-fg-muted active:bg-hover disabled:opacity-50"
						disabled={!open}
						onpointerdown={(e) => e.preventDefault()}
						onclick={() => sendKey(k)}
					>
						{k.label}
					</button>
				{/each}
			</div>
		</section>
	{/if}

	{#snippet fallback()}
		<PageHeader title="Desktop" />
		<Card>
			<EmptyState title="Only admins can open desktops" icon={Monitor} />
		</Card>
	{/snippet}
</AdminOnly>

<Dialog
	bind:open={pasteOpen}
	title="Paste on {device?.name ?? 'the desktop'}"
	description="Put text on the desktop's clipboard, then paste it there with Ctrl+V. Or type it, for apps that don't read the clipboard."
>
	<Textarea bind:value={pasteText} rows={5} aria-label="Text to paste" />
	{#snippet footer()}
		<Button variant="ghost" disabled={!pasteText} onclick={() => sendPaste('type')}>Type it</Button>
		<Button variant="primary" disabled={!pasteText} onclick={() => sendPaste('clipboard')}>
			Send to clipboard
		</Button>
	{/snippet}
</Dialog>
