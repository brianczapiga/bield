import { expect, test } from 'bun:test';
import { quickPlaces } from './places.js';

const listed = (os: string, home: string | null) =>
	quickPlaces(os, home).map((p) => [p.label, p.path]);

test('quickPlaces starts with home and the root', () => {
	expect(listed('linux', '/home/me').slice(0, 2)).toEqual([
		['Home', '/home/me'],
		['Root', '/']
	]);
	expect(listed('linux', null)[0]).toEqual(['Home', '~']);
});

test.each([
	['linux', '/'],
	['linux', '/srv'],
	['macOS', '/'],
	['macOS', '/tmp']
])('quickPlaces on %s lists a home folder of %s once', (os, home) => {
	const places = listed(os, home);
	const paths = places.map(([, path]) => path);
	expect(paths).toEqual([...new Set(paths)]);
	expect(places[0]).toEqual(['Home', home]);
});
