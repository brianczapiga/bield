<!--
	Whether the agents look for the model runners on their machines, for the
	Inference page.
-->
<script lang="ts">
	import { changeSettings } from '#lib/api/client.js';
	import type { SettingsView } from '#lib/api/types.js';
	import { Draft } from '#lib/settings/draft.svelte.js';
	import FormCard from '#lib/settings/FormCard.svelte';
	import Switch from '#lib/ui/Switch.svelte';

	interface Props {
		view: SettingsView;
		onsaved: (view: SettingsView) => void;
	}

	let { view, onsaved }: Props = $props();

	const id = $props.id();

	const draft = new Draft(() => view.settings.inference);
	let saving = $state(false);

	async function save() {
		saving = true;
		try {
			const saved = await changeSettings({ inference: { find: draft.value.find } });
			draft.adopt(saved.settings.inference);
			onsaved(saved);
		} catch {
			// changeSettings showed the error.
		} finally {
			saving = false;
		}
	}
</script>

<FormCard
	title="Inference"
	description="The model runners on your machines, such as Ollama and vLLM, on the Inference page."
	dirty={draft.dirty}
	{saving}
	onsave={save}
	onreset={() => draft.reset()}
>
	<div class="flex max-w-xl items-center justify-between gap-4">
		<label for="{id}-find">
			<span class="block text-[13px] font-medium text-fg">Find local model runners</span>
			<span class="block text-[12px] text-fg-subtle">
				Agents 1.7.0 or newer on Linux and macOS look at their machine's listening ports and ask
				each runner on 127.0.0.1 for its models. They send the runner, its port, process name,
				service or container and model names, never process arguments, environment or files. Turning
				it off drops what they sent. The machine Bield runs on needs an agent for this too, though
				Bield measures it itself.
			</span>
		</label>
		<Switch id="{id}-find" bind:checked={draft.value.find} />
	</div>
</FormCard>
