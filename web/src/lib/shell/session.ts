// Keeps what the app knows about the caller up to date.

import { invalidate } from '$app/navigation';
import { page } from '$app/state';
import { lookupFailed } from '#lib/access.js';
import { getMe } from '#lib/api/client.js';

/**
 * Asks the hub again who the caller is, and reloads `me` if their role
 * changed, so the sidebar and pages follow. The hub ends the stream when
 * a role changes. An answer that Bield couldn't find out their role isn't
 * a change: the next drop asks again.
 */
export async function checkRole() {
	try {
		const me = await getMe();
		if (me.role !== page.data.me?.role && !lookupFailed(me)) {
			await invalidate('bield:me');
		}
	} catch {
		// The hub is down or restarting. The stream keeps trying.
	}
}
