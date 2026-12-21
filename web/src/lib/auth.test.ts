import { expect, test } from 'bun:test';
import { recovery, type Prompt } from './auth.js';

function tab() {
	let saved: string | null = null;
	const delays: number[] = [];
	const urls: string[] = [];
	const prompts: Prompt[] = [];
	const browser = {
		location: {
			pathname: '/devices',
			search: '?a=b',
			hash: '#c',
			assign: (url: string) => urls.push(url)
		},
		sessionStorage: {
			getItem: () => saved,
			setItem: (_: string, value: string) => (saved = value)
		},
		setTimeout(run: () => void, delay: number) {
			delays.push(delay);
			run();
		},
		clearTimeout() {}
	};
	const page = (now = 0) =>
		recovery(
			() => browser as unknown as Window,
			(p) => prompts.push(p),
			() => now
		);
	return { page, delays, urls, prompts };
}

test('one recovery per navigation, with a rolling per-tab limit and manual retry', () => {
	const { page, delays, urls, prompts } = tab();
	const expired = { code: 'login_required', auth_mode: 'both' };
	for (const time of [0, 1000, 4000]) {
		const current = page(time);
		current.handle(401, expired);
		current.handle(401, expired);
	}
	const stopped = page(9000);
	stopped.handle(401, expired);
	expect(delays).toEqual([0, 2000, 4000]);
	expect(prompts.at(-1)?.both).toBe(true);
	expect(urls).toHaveLength(3);
	stopped.manual();
	expect(urls).toHaveLength(4);
	expect(urls[3]).toBe('/auth/oidc/login?return_to=%2Fdevices%3Fa%3Db%23c');
	page(300000).handle(401, expired);
	expect(delays).toEqual([0, 2000, 4000, 4000]);
});

test('only a login_required 401 starts sign-in', () => {
	const { page, prompts, urls } = tab();
	for (const status of [403, 503]) page().handle(status, { code: 'login_required' });
	for (const code of ['invalid_token', 'configuration', undefined]) page().handle(401, { code });
	expect(prompts).toEqual([]);
	for (const code of ['signed_out', 'choose_login']) {
		const current = page();
		current.handle(401, { code, auth_mode: 'both' });
		current.handle(401, { code: 'login_required' });
	}
	expect(prompts.map((p) => p.both)).toEqual([true, true]);
	expect(urls).toEqual([]);
});
