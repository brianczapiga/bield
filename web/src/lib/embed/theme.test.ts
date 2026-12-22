import { expect, test } from 'bun:test';
import { embedTheme } from './theme.js';

test.each([
	[null, true, 'light'],
	[null, false, 'dark'],
	['light', false, 'light'],
	['dark', true, 'dark'],
	['auto', true, 'light'],
	['', false, 'dark']
] as const)('the theme for ?theme=%j, preferring light: %j', (param, prefersLight, want) => {
	expect(embedTheme(param, prefersLight)).toBe(want);
});
