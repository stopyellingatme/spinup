package resource

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	runexec "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/gen/fields"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/testutil"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

// webApp writes a new app with the web pack, and a lock that lists its packs.
func webApp(t *testing.T) string {
	t.Helper()
	return renderApp(t, []string{"base", "api", "web"}, nil)
}

// authApp writes a new app with the web pack and the auth module.
func authApp(t *testing.T) string {
	t.Helper()
	return renderApp(t, []string{"base", "api", "web", "auth"}, []string{"auth"})
}

func renderApp(t *testing.T, packs, modules []string) string {
	t.Helper()
	dir := t.TempDir()
	answers := map[string]any{"app_name": "todo", "module": "example.com/todo"}
	if modules != nil {
		answers["modules"] = modules
	}
	if err := os.CopyFS(dir, testutil.RenderPack(t, packs, answers)); err != nil {
		t.Fatalf("write app: %v", err)
	}
	writeLock(t, dir, packs)
	return dir
}

func writeLock(t *testing.T, root string, packs []string) {
	t.Helper()
	lock := manifest.New()
	lock.Packs = packs
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
}

// planTodo plans the pages of a todo with args as its fields.
func planTodo(t *testing.T, root string, args ...string) vfs.Plan {
	t.Helper()
	spec, err := ParseSpec(root, append([]string{"todo"}, args...), "resource")
	if err != nil {
		t.Fatal(err)
	}
	plan, _, err := planPages(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

// file returns the text of a planned page file of the todos.
func file(t *testing.T, plan vfs.Plan, name string) string {
	t.Helper()
	f, ok := plan.Get("web/src/routes/todos/" + name)
	if !ok {
		t.Fatalf("plan has no %s: %v", name, plan.Paths())
	}
	return string(f.Data)
}

func TestPagesNeedTheWebPack(t *testing.T) {
	t.Parallel()
	noLock := freshApp(t)
	apiOnly := freshApp(t)
	writeLock(t, apiOnly, []string{"base", "api"})
	badLock := freshApp(t)
	if err := os.WriteFile(filepath.Join(badLock, "spinup.lock"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, root := range map[string]string{"no lock": noLock, "api only": apiOnly, "bad lock": badLock} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spec, err := ParseSpec(root, []string{"todo", "title:string"}, "resource")
			if err != nil {
				t.Fatal(err)
			}
			plan, steps, err := planPages(context.Background(), spec)
			if name == "bad lock" {
				if err == nil {
					t.Fatal("a broken lock gave no error")
				}
				return
			}
			if err != nil || len(plan.Files) != 0 || len(steps) != 0 {
				t.Fatalf("plan %v, steps %v, err %v", plan.Paths(), steps, err)
			}
		})
	}
}

// TestPagesOldApp checks that an app without the M12 web pack files gets an
// error that names each missing file and package.
func TestPagesOldApp(t *testing.T) {
	t.Parallel()
	const try = "\nTry: spinup upgrade (it adds the new web pack files), then run the generator again"
	tests := []struct {
		name   string
		change func(t *testing.T, root string)
		want   []string
	}{
		{"component", func(t *testing.T, root string) {
			if err := os.RemoveAll(filepath.Join(root, "web/src/lib/components/ui/table")); err != nil {
				t.Fatal(err)
			}
		}, []string{"web/src/lib/components/ui/table/"}},
		{"field", func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, "web/src/lib/components/app/field.svelte")); err != nil {
				t.Fatal(err)
			}
		}, []string{"web/src/lib/components/app/field.svelte"}},
		{"packages", func(t *testing.T, root string) {
			path := filepath.Join(root, "web/package.json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var pkg map[string]any
			if err := json.Unmarshal(data, &pkg); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"dependencies", "devDependencies"} {
				deps, _ := pkg[key].(map[string]any)
				delete(deps, "zod")
				delete(deps, "svelte-sonner")
			}
			data, err = json.Marshal(pkg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0o644); err != nil {
				t.Fatal(err)
			}
		}, []string{"the package zod", "the package svelte-sonner"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := webApp(t)
			tc.change(t, root)
			out, err := run(t.Context(), gen.Input{Root: root, Args: goldenArgs, Flags: flagSet(t)})
			if err == nil {
				t.Fatalf("planned pages for an old app: %v", out.Plan.Paths())
			}
			if !strings.HasSuffix(err.Error(), try) {
				t.Errorf("error %q does not end with %q", err, try)
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not name %q", err, w)
				}
			}
			// --api-only needs none of these files.
			if _, err := run(t.Context(), gen.Input{Root: root, Args: goldenArgs, Flags: flagSet(t, "--api-only")}); err != nil {
				t.Fatalf("--api-only: %v", err)
			}
		})
	}
}

// TestPageInputs checks the input, the schema, the conversions, and the list
// cell of every field type.
func TestPageInputs(t *testing.T) {
	t.Parallel()
	root := webApp(t)
	// The reference needs a parent table.
	write(t, root, map[string]string{"api/db/migrations/00002_create_people.sql": "-- +goose Up\nCREATE TABLE people (id bigint);\n"})
	tests := []struct {
		arg    string
		fields []string // in fields.svelte
		schema []string // in schema.ts
		list   string   // in +page.svelte, or empty when the list does not show the field
	}{
		{"name:string", []string{`<Field label="Name" name="name" errors={$errors.name}>`, `<Input {...props} bind:value={$values.name} required />`}, []string{"name: z.string().trim().min(1, 'Name is required.')", "name: item.name", "name: values.name"}, "{itemTitle(item)}"},
		{"body:text?", []string{`<textarea {...props} rows="4" bind:value={$values.body} class={[control, 'min-h-24']}></textarea>`}, []string{"body: z.string().trim()", "body: item.body ?? ''", "body: values.body === '' ? null : values.body"}, ""},
		{"done:bool", []string{`<Checkbox {...props} bind:checked={$values.done} />`}, []string{"done: z.boolean()", "done: item.done", "done: values.done"}, `role="checkbox"`},
		{"flag:bool?", []string{`<select {...props} bind:value={$values.flag} class={[control, 'h-8']}>`, `<option value="">Not set</option>`, `<option value="true">Yes</option>`, `<option value="false">No</option>`}, []string{"flag: z.enum(['', 'true', 'false']", "flag: item.flag === null ? '' : item.flag ? 'true' : 'false'", "flag: values.flag === '' ? null : values.flag === 'true'"}, "{#if item.flag === null}—{:else if item.flag}<svg"},
		{"rank:int", []string{`<Input {...props} type="number" step="1" bind:value={$values.rank} required />`}, []string{"rank: z.number({ error: 'Enter a whole number.' }).int('Enter a whole number.')", "rank: item.rank", "rank: values.rank"}, "{item.rank}"},
		{"size:bigint?", []string{`<Input {...props} type="number" step="1" bind:value={$values.size} />`}, []string{".int('Enter a whole number.').nullable()", "size: item.size"}, "{item.size ?? '—'}"},
		{"ratio:float", []string{`type="number" step="any" bind:value={$values.ratio} required`}, []string{"ratio: z.number({ error: 'Enter a number.' })"}, "{item.ratio}"},
		{"price:decimal", []string{`<Input {...props} inputmode="decimal" bind:value={$values.price} required />`}, []string{`price: z.string().trim().regex(/^-?\d+(\.\d+)?$/`, "price: values.price"}, "{item.price}"},
		{"at:time", []string{`<Field label="At" name="at" errors={$errors.at} description="In UTC.">`, `type="datetime-local" step="1" bind:value={$values.at} required`}, []string{"at: localTime(item.at)", "at: time(values.at, original?.at)", "function localTime(", "export function toBody(values: Values, original?: Item): Input"}, "{formatTime(item.at)}"},
		{"due:date?", []string{`<Input {...props} type="date" bind:value={$values.due} />`}, []string{`due: z.string().trim().regex(/^(\d{4}-\d{2}-\d{2})?$/, 'Enter a date.')`, "due: item.due ?? ''", "due: values.due === '' ? null : values.due", "timeZone: 'UTC'"}, "{item.due ? formatDate(item.due) : '—'}"},
		{"key:uuid", []string{`<Input {...props} autocomplete="off" spellcheck="false" bind:value={$values.key} required />`}, []string{"key: values.key", "/i, 'Enter a UUID"}, "{item.key}"},
		{"data:json", []string{`<textarea {...props} rows="6" spellcheck="false" bind:value={$values.data} class={[control, 'min-h-24 font-mono']} required></textarea>`}, []string{"data: z.string().refine(isObject,", ".default('{}')", "data: JSON.stringify(item.data, null, 2)", "data: JSON.parse(values.data) as Record<string, unknown>", "function isObject("}, ""},
		{"owner:ref:person", []string{`<Field label="Owner ID" name="owner_id" errors={$errors.owner_id}>`, `<Input {...props} type="number" step="1" bind:value={$values.owner_id} required />`}, []string{"owner_id: z.number("}, "{item.owner_id}"},
		{"state:enum:draft|in_review", []string{`<select {...props} bind:value={$values.state} class={[control, 'h-8']} required>`, "{#each Object.entries(stateLabels) as [value, label] (value)}"}, []string{"state: z.enum(['draft', 'in_review'], { error: 'Choose the state.' })", "export const stateLabels: Record<NonNullable<Item['state']>, string> = {\n\tdraft: 'Draft',\n\tin_review: 'In review'\n};"}, `<Badge variant="secondary">{stateLabels[item.state]}</Badge>`},
		{"kind:enum:a|b?", []string{`<option value="">None</option>`}, []string{"kind: z.enum(['', 'a', 'b']", "kind: item.kind ?? ''", "kind: values.kind === '' ? null : values.kind"}, "{#if item.kind}<Badge"},
		{"tier:enum:1st|2nd", nil, []string{"\t'1st': '1st',\n\t'2nd': '2nd'\n"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.arg, func(t *testing.T) {
			t.Parallel()
			plan := planTodo(t, root, tc.arg)
			check := func(name string, want ...string) {
				data := file(t, plan, name)
				for _, w := range want {
					if !strings.Contains(data, w) {
						t.Errorf("%s does not contain %q:\n%s", name, w, data)
					}
				}
			}
			check("fields.svelte", tc.fields...)
			check("schema.ts", tc.schema...)
			if tc.list != "" {
				check("+page.svelte", tc.list)
			}
		})
	}
}

func TestPagesHelpersOnlyWhenUsed(t *testing.T) {
	t.Parallel()
	root := webApp(t)
	plan := planTodo(t, root, "title:string", "done:bool")
	schema := file(t, plan, "schema.ts")
	for _, helper := range []string{"function localTime(", "function time(", "function isObject(", "function formatDate(", "Labels"} {
		if strings.Contains(schema, helper) {
			t.Errorf("schema.ts has the unused %s", helper)
		}
	}
	if fields := file(t, plan, "fields.svelte"); strings.Contains(fields, "const control") {
		t.Error("fields.svelte has the unused control class")
	}
	list := file(t, plan, "+page.svelte")
	for _, unused := range []string{"CheckIcon", "Badge", "formatDate"} {
		if strings.Contains(list, unused) {
			t.Errorf("the list has the unused %s", unused)
		}
	}
}

func TestPagePaths(t *testing.T) {
	t.Parallel()
	name, err := fields.ParseName("line_item")
	if err != nil {
		t.Fatal(err)
	}
	got := pagePaths(name)
	if len(got) != len(embedPageFiles) || got[0] != "web/src/routes/line-items/+page.svelte" {
		t.Fatalf("pagePaths = %v", got)
	}
	all := Paths(name)
	for _, p := range got {
		if !slices.Contains(all, p) {
			t.Errorf("Paths() has no %s", p)
		}
	}
	// Destroy includes the form helper.
	if !slices.Contains(all, "web/src/routes/line-items/form.ts") {
		t.Errorf("Paths() has no form.ts: %v", all)
	}
	todo, _ := fields.ParseName("todo")
	if !reflect.DeepEqual(pagePaths(todo), embedTodoPages) {
		t.Fatalf("pagePaths(todo) = %v", pagePaths(todo))
	}
}

// TestPageSchemaRoundTrip runs schema.ts in bun with the zod version of the web
// pack: the form values of an item pass the schema and convert back to the
// same API body, and invalid values get their messages. It uses the isolated bun environment
// (ADR 0039 section 12.9).
func TestPageSchemaRoundTrip(t *testing.T) {
	t.Parallel()
	bun := testutil.RequireBun(t)
	root := webApp(t)
	plan := planTodo(t, root, "title:string", "done:bool", "count:int", "size:bigint?", "ratio:float", "price:decimal?",
		"at:time", "maybe:time?", "day:date", "due:date?", "key:uuid?", "data:json", "meta:json?", "flag:bool?",
		"state:enum:draft|in_review", "kind:enum:a|b?", "body:text?")

	data, err := os.ReadFile(filepath.Join(root, "web", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil || pkg.Dependencies["zod"] == "" {
		t.Fatalf("web/package.json has no zod: %v", err)
	}
	zod := pkg.Dependencies["zod"]
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"package.json": `{"name":"schema-test","private":true,"type":"module","dependencies":{"zod":"` + zod + `"}}`,
		"bun.lock":     bunWebCheckSchemaLock(t, zod),
		"schema.ts":    file(t, plan, "schema.ts"),
		"test.ts":      schemaRoundTrip,
	})
	cache := testutil.WarmCache(t, filepath.Join(dir, "bun.lock"), filepath.Join(t.TempDir(), "bun-cache"))
	noNode := testutil.NoNodeEnv(t, bun, append(os.Environ(), "BUN_INSTALL_CACHE_DIR="+cache))
	runner := runexec.OSRunner{}
	for _, args := range [][]string{{"install", "--frozen-lockfile", "--offline"}, {"--no-install", "test.ts"}} {
		result, err := runner.Run(t.Context(), runexec.Cmd{Name: bun, Args: args, Dir: dir, Env: noNode.Env, ReplaceEnv: true, Timeout: 5 * time.Minute})
		if err != nil {
			t.Fatalf("bun %s: %v\n%s%s", strings.Join(args, " "), err, result.Stdout, result.Stderr)
		}
	}
	noNode.AssertNoNodeCalls(t)
}

// bunWebCheckSchemaLock returns a bun.lock that holds only zod. The package entry is the
// zod line of the web pack bun.lock, so the test installs the zod version of the pack.
func bunWebCheckSchemaLock(t *testing.T, zod string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(testutil.RepoRoot(t), "internal", "templates", "packs", "web", "files", "web", "bun.lock"))
	if err != nil {
		t.Fatal(err)
	}
	entry := regexp.MustCompile(`(?m)^    "zod": \["zod@` + regexp.QuoteMeta(zod) + `".*\],$`).Find(data)
	if entry == nil {
		t.Fatalf("the web pack bun.lock has no entry for zod@%s\nTry: refresh internal/templates/packs/web/files/web/bun.lock", zod)
	}
	return `{
  "lockfileVersion": 1,
  "configVersion": 1,
  "workspaces": {
    "": {
      "name": "schema-test",
      "dependencies": {
        "zod": "` + zod + `",
      },
    },
  },
  "packages": {
` + string(entry) + `
  }
}
`
}

const schemaRoundTrip = `import assert from 'node:assert/strict';
import { fromItem, itemTitle, problemMessage, schema, toBody } from './schema.ts';

const base = {
	id: 7, title: 'old', done: true, count: 3, size: null, ratio: 1.5, price: null,
	at: '2026-01-02T03:04:56.789123Z', maybe: null, day: '2026-10-16', due: null, key: null,
	data: { a: 1 }, meta: null, flag: null, state: 'in_review', kind: null, body: null,
	created_at: '2026-01-02T03:04:56Z', updated_at: '2026-01-02T03:04:56Z'
};
const items = [
	base,
	{
		...base, size: 9, price: '12.50', maybe: '2026-01-02T04:04:56.789+01:00', due: '2026-12-31',
		key: '123e4567-e89b-12d3-a456-426614174000', meta: { b: [1] }, flag: false, kind: 'b', body: 'text'
	},
	{ ...base, done: false, at: '2026-01-02T03:04:00.789123Z', flag: true }
];
for (const item of items) {
	const values = fromItem(item);
	// Browsers omit zero seconds from datetime-local values.
	values.at = values.at.replace(/:00$/, '');
	const parsed = schema.safeParse(values);
	assert.ok(parsed.success, JSON.stringify(parsed.error?.issues));
	const { id, created_at, updated_at, ...input } = item;
	assert.deepEqual(toBody(parsed.data, item), input);
}

// A changed time is a new UTC instant. Empty optional inputs send null.
const changed = schema.parse({ ...fromItem(base), at: '2026-01-02T03:04:57', maybe: '', price: ' ', key: '', meta: ' ', kind: '' });
const body = toBody(changed, base);
assert.equal(body.at, '2026-01-02T03:04:57.000Z');
for (const name of ['maybe', 'price', 'key', 'meta', 'kind']) assert.equal(body[name], null, name);

// Invalid values get the messages of the schema.
const bad = schema.safeParse({
	...fromItem(base), title: '  ', count: 1.5, price: 'abc', at: 'x', day: '', key: 'nope', data: '[1]', state: 'other'
});
assert.ok(!bad.success);
assert.deepEqual(Object.fromEntries(bad.error.issues.map((i) => [i.path[0], i.message])), {
	title: 'Title is required.',
	count: 'Enter a whole number.',
	price: 'Enter a decimal number, for example 12.50.',
	at: 'Enter a date and time.',
	day: 'Enter a date.',
	key: 'Enter a UUID, for example 123e4567-e89b-12d3-a456-426614174000.',
	data: 'Enter a JSON object, for example {"key": "value"}.',
	state: 'Choose the state.'
});

assert.equal(itemTitle({ ...base, title: '' }), 'Todo 7');
assert.equal(problemMessage(undefined, 502), 'The API returned status 502.');
assert.equal(problemMessage({ type: 'about:blank', title: 'Conflict', status: 409, detail: 'Taken.' }, 409), 'Taken.');
`

// TestResourcePages checks the page family of an embed app (ADR 0039
// §10.5): the eleven browser scaffolds and no server file, the plain API-only
// plan, and the guards of the role and ownership variants.
func TestResourcePages(t *testing.T) {
	t.Parallel()
	root := authApp(t)
	lock, err := manifest.Load(filepath.Join(root, "spinup.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {"--shared"}, {"--api-only"}} {
		out, err := run(t.Context(), gen.Input{Root: root, Args: goldenArgs, Flags: flagSet(t, args...)})
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		apiOnly := slices.Contains(args, "--api-only")
		var pages []string
		for _, path := range out.Plan.Paths() {
			if strings.HasPrefix(path, "web/src/routes/") {
				pages = append(pages, path)
			}
			if strings.HasSuffix(path, ".server.ts") {
				t.Errorf("%v: plan has the server file %s", args, path)
			}
		}
		if apiOnly {
			if len(pages) != 0 || slices.Contains(out.PostSteps, gen.PostClient) {
				t.Errorf("--api-only planned pages: %v %v", pages, out.PostSteps)
			}
			continue
		}
		if !slices.Equal(pages, embedTodoPages) {
			t.Errorf("%v: pages = %v\nwant %v", args, pages, embedTodoPages)
		}
		for _, name := range embedLoads {
			f, _ := out.Plan.Get("web/src/routes/todos/" + name)
			if !strings.Contains(string(f.Data), "import { requireUser } from '#lib/auth.js';") || !strings.Contains(string(f.Data), "requireUser(user, url);") {
				t.Errorf("%v: %s has no user guard:\n%s", args, name, f.Data)
			}
		}
	}
	spec, err := ParseSpec(root, goldenArgs, "resource")
	if err != nil {
		t.Fatal(err)
	}
	spec.Roles = []string{"manager", "staff"}
	plan, _, err := planPages(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	guards := 0
	for _, name := range embedLoads {
		f, _ := plan.Get("web/src/routes/todos/" + name)
		data := string(f.Data)
		if !strings.Contains(data, "import { requireRole } from '#lib/auth.js';") || strings.Contains(data, "requireUser(") {
			t.Errorf("%s has no role guard:\n%s", name, data)
		}
		guards += strings.Count(data, "requireRole(user, url, 'manager', 'staff');")
	}
	if guards != len(embedLoads) {
		t.Errorf("found %d role guards, want %d", guards, len(embedLoads))
	}
}
