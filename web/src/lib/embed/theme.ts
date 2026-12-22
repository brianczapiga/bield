/** The colors a page in another site's frame is shown in. */
export type Theme = 'light' | 'dark';

/**
 * The theme of an embedded page: what `?theme=` in its address asks for, or
 * else what the browser prefers.
 */
export function embedTheme(param: string | null, prefersLight: boolean): Theme {
	if (param === 'light' || param === 'dark') {
		return param;
	}
	return prefersLight ? 'light' : 'dark';
}
