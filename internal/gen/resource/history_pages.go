package resource

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

// planHistoryPages plans the History page of a resource. Its load imports
// RESOURCE_DEP and unreachable from the form.ts of the resource pages, so
// form.ts must exist. formPlanned tells that the caller plans form.ts with the
// pages. Otherwise form.ts must be on disk (spinup g audit on a resource made
// with --api-only, or on pages that a former Node app ported by hand).
func planHistoryPages(spec Spec, formPlanned bool) (vfs.Plan, error) {
	web, err := hasWeb(spec.Root)
	if err != nil || !web {
		return vfs.Plan{}, err
	}
	if !formPlanned {
		form := pagesDir(spec.Name) + "/form.ts"
		if _, err := os.Stat(filepath.Join(spec.Root, filepath.FromSlash(form))); errors.Is(err, os.ErrNotExist) {
			return vfs.Plan{}, fmt.Errorf("cannot add the history page because %s is missing, and the page imports it\nTry: run spinup g resource %s <field:type>... --pages-only first, or pass --api-only", form, spec.Name.Snake())
		} else if err != nil {
			return vfs.Plan{}, fmt.Errorf("check %s: %w\nTry: check the file permissions", form, err)
		}
	}
	if err := checkPageInputs(spec.Root, true); err != nil {
		return vfs.Plan{}, err
	}
	data := newPageData(spec)
	data.Roles = spec.Audit.HistoryRoles
	data.RoleLiterals = roleLiterals(data.Roles)
	files := []pageFile{{"+page.ts", historyEmbedTS}, {"+page.svelte", historySvelte}}
	var plan vfs.Plan
	for _, file := range files {
		path := pagesDir(spec.Name) + "/[id]/history/" + file.path
		if _, err := os.Stat(filepath.Join(spec.Root, path)); err == nil && !spec.pagesOnly {
			return vfs.Plan{}, fmt.Errorf("cannot add history because %s already exists\nTry: review the existing history page", path)
		} else if err != nil && !os.IsNotExist(err) {
			return vfs.Plan{}, fmt.Errorf("check %s: %w\nTry: check the file permissions", path, err)
		}
		out, err := renderPage(path, file.source, data)
		if err != nil {
			return vfs.Plan{}, err
		}
		if err := plan.Add(vfs.File{Path: path, Data: out, Class: string(manifest.Scaffold)}); err != nil {
			return vfs.Plan{}, err
		}
	}
	return plan, nil
}

const historyEmbedTS = `import { error } from '@sveltejs/kit';
import { api } from '#lib/api/client.js';
[[ if .Roles -]]
import { requireRole } from '#lib/auth.js';
[[ else -]]
import { requireUser } from '#lib/auth.js';
[[ end -]]
import { observedFetch } from '#lib/session-watch.js';
import { RESOURCE_DEP, unreachable } from '../../form';
import type { PageLoad } from './$types';

export const load: PageLoad = async ({ fetch, parent, url, params, depends }) => {
	depends(RESOURCE_DEP);
	const { user } = await parent();
[[- if .Roles ]]
	requireRole(user, url, [[ .RoleLiterals ]]);
[[- else ]]
	requireUser(user, url);
[[- end ]]
	const id = Number(params.id);
	if (!Number.isSafeInteger(id) || id < 1) error(400, 'Invalid record ID. Try: use a positive whole number.');
	const cursor = url.searchParams.get('before_id');
	const before = cursor === null ? undefined : Number(cursor);
	if (before !== undefined && (!Number.isSafeInteger(before) || before < 1)) {
		error(422, 'Invalid history cursor. Try: open the newest events.');
	}
	const { data, response } = await api
		.GET('[[ .APIPath ]]/{id}/history', {
			fetch: observedFetch(fetch),
			params: { path: { id }, query: { limit: 50, before_id: before } }
		})
		.catch((err: unknown): never => {
			console.error('[[ .Feed ]]: the history read failed:', err);
			error(503, unreachable);
		});
	if (!data) error(response.status, 'Cannot read history. Try: retry the request.');
	const events = data.items;
	return { id, events, nextBeforeID: events.length === 50 ? events[events.length - 1].id : null };
};
`

const historySvelte = `<script lang="ts">
	import HistoryList from '#lib/components/app/history-list.svelte';
	import PageHeader from '#lib/components/app/page-header.svelte';
	import type { PageData } from './$types';

	let { data }: { data: PageData } = $props();
</script>

<svelte:head>
	<title>History of [[ .Words ]] #{data.id}</title>
</svelte:head>

<div class="space-y-6">
	<PageHeader title="History of [[ .Words ]] #{data.id}" />
	<HistoryList events={data.events} />
	<nav aria-label="History pages" class="flex gap-4">
		<a href="[[ .Route ]]/{data.id}/history">Newest events</a>
		{#if data.nextBeforeID !== null}
			<a href="[[ .Route ]]/{data.id}/history?before_id={data.nextBeforeID}">Older events</a>
		{/if}
	</nav>
</div>
`
