<!--
	The name Bield goes by, the address people and agents reach it at, the
	sites that can show its map, and whether it looks for new releases.
-->
<script lang="ts">
	import { resolve } from '$app/paths';
	import { changeSettings, checkForUpdates } from '#lib/api/client.js';
	import type { SettingsView, UpdateCheck } from '#lib/api/types.js';
	import { ago } from '#lib/format.js';
	import { live } from '#lib/live.svelte.js';
	import { Draft } from '#lib/settings/draft.svelte.js';
	import FormCard from '#lib/settings/FormCard.svelte';
	import { changedFields, frameOriginsProblem, publicUrlProblem } from '#lib/settings.js';
	import Button from '#lib/ui/Button.svelte';
	import CopyButton from '#lib/ui/CopyButton.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';

	interface Props {
		view: SettingsView;
		onsaved: (view: SettingsView) => void;
	}

	let { view, onsaved }: Props = $props();

	const id = $props.id();

	const draft = new Draft(() => view.settings.general);
	let saving = $state(false);

	const problem = $derived(
		draft.value.name.trim() === ''
			? 'Give Bield a name.'
			: publicUrlProblem(draft.value.publicUrl) || frameOriginsProblem(draft.value.frameOrigins)
	);

	const mapUrl = $derived((draft.base.publicUrl || location.origin) + resolve('/embed/map'));

	let checking = $state(false);
	// The button follows the saved switch, so it waits until that's saved.
	const unsaved = $derived(draft.value.checkForUpdates !== draft.base.checkForUpdates);
	let check = $state.raw<UpdateCheck | null>(null);

	async function checkNow() {
		checking = true;
		try {
			check = await checkForUpdates();
		} catch {
			// checkForUpdates showed the error.
		} finally {
			checking = false;
		}
	}

	async function save() {
		saving = true;
		try {
			const saved = await changeSettings({
				general: changedFields($state.snapshot(draft.value), draft.base)
			});
			draft.adopt(saved.settings.general);
			onsaved(saved);
		} catch {
			// changeSettings showed the error.
		} finally {
			saving = false;
		}
	}
</script>

<FormCard
	title="General"
	description="How Bield presents itself, and whether it looks for new releases."
	dirty={draft.dirty}
	{saving}
	{problem}
	onsave={save}
	onreset={() => draft.reset()}
>
	<div class="max-w-xl space-y-4">
		<Field label="Name" hint="Shown in the sidebar and in the title of every page.">
			<Input bind:value={draft.value.name} maxlength={40} autocomplete="off" />
		</Field>
		<Field
			label="Public URL"
			hint="Where people and agents reach Bield, if that isn't the address you opened it at. Bield writes it into the agent install command and, later, into notification links. Leave it empty to use the address of each request."
		>
			<Input
				bind:value={draft.value.publicUrl}
				placeholder="https://bield.example.ts.net"
				inputmode="url"
				autocomplete="off"
				autocapitalize="off"
				spellcheck={false}
			/>
		</Field>
		<Field
			label="Sites that can show the map"
			hint="Lets a dashboard such as Home Assistant show the network map in a frame, and no other page of Bield. One address per line, with its port. People still need to be on your tailnet and have access to Bield to see it."
		>
			<Textarea
				bind:value={
					() => draft.value.frameOrigins.join('\n'),
					(v) => (draft.value.frameOrigins = v ? String(v).split('\n') : [])
				}
				placeholder="http://homeassistant.local:8123"
				inputmode="url"
				autocomplete="off"
				autocapitalize="off"
				spellcheck={false}
			/>
		</Field>
		{#if draft.base.frameOrigins.length > 0}
			<div class="flex items-center gap-2 text-[12px] text-fg-muted">
				<span class="shrink-0">The map is at</span>
				<code class="min-w-0 truncate font-mono text-fg">{mapUrl}</code>
				<CopyButton value={mapUrl} label="Copy the map's address" />
			</div>
		{/if}
		<div class="flex items-center justify-between gap-4 border-t border-line pt-4">
			<label for="{id}-updates">
				<span class="block text-[13px] font-medium text-fg">Check for new releases</span>
				<span class="block text-[12px] text-fg-subtle">
					Bield asks GitHub every 6 hours which release is the latest, and tells admins when there's
					a newer one. Nothing about your tailnet is sent.
				</span>
			</label>
			<Switch id="{id}-updates" bind:checked={draft.value.checkForUpdates} />
		</div>
		<div class="flex flex-wrap items-center gap-x-3 gap-y-1.5 text-[12px] text-fg-muted">
			<span>You're on Bield {check?.current ?? live.snapshot?.hub.version}.</span>
			<Button size="xs" loading={checking} disabled={unsaved} onclick={checkNow}>
				Check for updates
			</Button>
			<span role="status">
				{#if unsaved}
					Save first.
				{:else if check?.off}
					Checking for new releases is off, so Bield didn't look.
				{:else if check?.notRelease}
					This build isn't a release, so Bield doesn't check for updates.
				{:else if check}
					{#if check.error}
						Couldn't find out: {check.error}.
					{:else if check.update}
						Bield {check.update.version} is out.
						<a
							href={check.update.url}
							class="text-fg underline hover:text-fg-muted"
							target="_blank"
							rel="noreferrer"
						>
							What's new
						</a>
					{:else}
						That's the latest release.
					{/if}
					Checked {ago(check.checkedAt)}.
				{/if}
			</span>
		</div>
	</div>
</FormCard>
