export type Prompt = { message: string; both: boolean };
const key = 'bield.login.starts';

export function loginURL({ pathname, search, hash }: Location) {
	const route = /^\/(?![\\/])/.test(pathname) ? pathname + search + hash : '/';
	return '/auth/oidc/login?return_to=' + encodeURIComponent(route);
}

// Keep one recovery in flight even if several API calls and streams fail together.
export function recovery(browser: () => Window, show: (prompt: Prompt) => void, clock = Date.now) {
	let active = false;
	let timer: number | undefined;

	function manual() {
		const tab = browser();
		tab.clearTimeout(timer);
		active = true;
		tab.location.assign(loginURL(tab.location));
	}

	function handle(status: number, body: unknown) {
		if (active || status !== 401 || !body || typeof body !== 'object') return;
		const { code, auth_mode } = body as { code?: string; auth_mode?: string };
		const both = auth_mode === 'both';
		if (code === 'choose_login' || code === 'signed_out') {
			active = true;
			show({
				both,
				message: code === 'signed_out' ? 'You’re signed out.' : 'Choose how to sign in.'
			});
			return;
		}
		if (code !== 'login_required') return;
		active = true;
		const tab = browser();
		try {
			const now = clock();
			const saved: number[] = JSON.parse(tab.sessionStorage.getItem(key) ?? '[]');
			const recent = saved.filter((t) => Number.isFinite(t) && now - t < 300_000);
			if (recent.length < 3) {
				const delay = recent.length * 2000;
				tab.sessionStorage.setItem(key, JSON.stringify([...recent, now]));
				show({ both: false, message: 'Redirecting to sign in…' });
				timer = tab.setTimeout(manual, delay);
				return;
			}
		} catch {
			// Without tab storage a redirect loop couldn't be bounded.
		}
		show({ both, message: 'Automatic sign-in paused. Sign in to continue.' });
	}

	return { handle, manual };
}
