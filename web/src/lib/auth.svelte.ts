import { recovery, type Prompt } from './auth.js';

export const signIn = $state<{ prompt: Prompt | null }>({ prompt: null });
export const auth = recovery(
	() => window,
	(prompt) => {
		signIn.prompt = prompt;
	}
);
