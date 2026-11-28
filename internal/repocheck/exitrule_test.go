package repocheck

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
)

// hitPattern is the search of the exit rule (ADR 0041 section 1.3).
var hitPattern = regexp.MustCompile(`(?i)node|pnpm|corepack|npm|npx`)

// removedWebTerms are the terms of the second guard (ADR 0041 section 1.4).
var removedWebTerms = regexp.MustCompile(`frontend_mode|package_manager|Dockerfile\.web|hooks\.server|\+page\.server|\+layout\.server|instrumentation\.server|lib/server|PageServerLoad|WEB_IMAGE|WEB_REPLICAS|WEB_CPUS|WEB_MEMORY`)

// hitWords and webWords are literal prefilters of hitPattern and removedWebTerms. A regexp
// runs only on a line that holds one of the words, so the scan stays fast under -race.
var (
	hitWords = []string{"node", "npm", "npx", "corepack"} // "pnpm" holds "npm"
	webWords = []string{"frontend_mode", "package_manager", "Dockerfile.web", "hooks.server", "+page.server", "+layout.server", "instrumentation.server", "lib/server", "PageServerLoad", "WEB_IMAGE", "WEB_REPLICAS", "WEB_CPUS", "WEB_MEMORY"}
)

// mayHit reports whether the lower-case text holds a word of hitWords.
func mayHit(lower string) bool {
	for _, w := range hitWords {
		if strings.Contains(lower, w) {
			return true
		}
	}
	return false
}

// mayWeb reports whether the text holds a word of webWords.
func mayWeb(text string) bool {
	for _, w := range webWords {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}

// maxReport is the number of failing hits that a test prints.
const maxReport = 50

// row is one entry of the allow table. A hit is one match of hitPattern in a line. A row
// covers a hit when the path matches the glob, the line regexp has a match that contains the
// hit, and the line does not match the not regexp.
type row struct {
	cat  string // the category of ADR 0041 section 1.3 (A to K)
	path string // a glob with ** for any number of directories; "" matches every path
	line string // a regexp; a match of it must contain the hit
	not  string // a regexp; a line that matches it is not covered by this row
	// optional marks a row that is a pattern for future files. The test of dead rows skips it.
	optional bool
}

// compiledRow is a row with its regexps compiled.
type compiledRow struct {
	row
	index int
	path  *regexp.Regexp
	line  *regexp.Regexp
	not   *regexp.Regexp
}

// hit is one line of a tracked file with at least one match of hitPattern.
type hit struct {
	path string
	num  int
	text string
}

func (h hit) String() string {
	return fmt.Sprintf("%s:%d: %s", h.path, h.num, strings.TrimSpace(h.text))
}

// globRegexp turns a glob into an anchored regexp. "**/" matches zero or more directories,
// "**" matches any text, "*" matches inside one path element, and "?" matches one character.
func globRegexp(glob string) *regexp.Regexp {
	if glob == "" {
		return regexp.MustCompile(`.*`)
	}
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch {
		case strings.HasPrefix(glob[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(glob[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

func compileRows(t testing.TB, rows []row) []compiledRow {
	t.Helper()
	out := make([]compiledRow, 0, len(rows))
	for i, r := range rows {
		c := compiledRow{row: r, index: i, path: globRegexp(r.path)}
		var err error
		if c.line, err = regexp.Compile(r.line); err != nil {
			t.Fatalf("row %d (%s %q): the line regexp does not compile: %v", i, r.cat, r.path, err)
		}
		if r.not != "" {
			if c.not, err = regexp.Compile(r.not); err != nil {
				t.Fatalf("row %d (%s %q): the not regexp does not compile: %v", i, r.cat, r.path, err)
			}
		}
		out = append(out, c)
	}
	return out
}

// covers reports whether the row allows the hit at [start, end) of the line in the file path.
func (c compiledRow) covers(path, line string, start, end int) bool {
	if !c.path.MatchString(path) {
		return false
	}
	if c.not != nil && c.not.MatchString(line) {
		return false
	}
	for _, m := range c.line.FindAllStringIndex(line, -1) {
		if m[0] <= start && end <= m[1] {
			return true
		}
	}
	return false
}

// uncovered returns the matches of pattern in the line that no row covers. It counts each row
// that covers a match in used (when used is not nil). A row covers only when keep(row) is true.
func uncovered(rows []compiledRow, pattern *regexp.Regexp, path, line string, used []int, keep func(compiledRow) bool) [][2]int {
	var out [][2]int
	for _, m := range pattern.FindAllStringIndex(line, -1) {
		ok := false
		for _, r := range rows {
			if (keep == nil || keep(r)) && r.covers(path, line, m[0], m[1]) {
				if used != nil {
					used[r.index]++
				}
				ok = true
				break
			}
		}
		if !ok {
			out = append(out, [2]int{m[0], m[1]})
		}
	}
	return out
}

// trackedFile is one file of `git ls-files` that is not binary, outside kit/.
type trackedFile struct {
	path  string // slash-separated, relative to the repository root
	lines []string
}

var (
	scanOnce  sync.Once
	scanFiles []trackedFile
	scanSkip  string
	scanErr   error
)

// repoFiles reads every tracked text file outside kit/ once for the whole package.
func repoFiles(t testing.TB) []trackedFile {
	t.Helper()
	scanOnce.Do(func() { scanFiles, scanSkip, scanErr = readRepo() })
	if scanSkip != "" {
		t.Skip(scanSkip)
	}
	if scanErr != nil {
		t.Fatal(scanErr)
	}
	return scanFiles
}

// gitRoot returns the root of the repository, or a reason to skip when git is absent or the
// source tree is not a repository (an archive build).
func gitRoot() (root, skip string) {
	if _, err := exec.LookPath("git"); err != nil {
		return "", "skip: git is not on PATH, so the exit rule cannot list the tracked files"
	}
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		return "", "skip: runtime.Caller cannot find the test file, so the exit rule cannot find the repository"
	}
	dir := filepath.Join(filepath.Dir(self), "..", "..")
	top, err := exec.CommandContext(context.Background(), "git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", "skip: the source tree is not a git repository (an archive build), so the exit rule cannot list the tracked files"
	}
	return strings.TrimSpace(string(top)), ""
}

func readRepo() ([]trackedFile, string, error) {
	root, skip := gitRoot()
	if skip != "" {
		return nil, skip, nil
	}
	out, err := exec.CommandContext(context.Background(), "git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		return nil, "", fmt.Errorf("list the tracked files: git ls-files failed: %w\nTry: run git ls-files in %s", err, root)
	}
	var files []trackedFile
	for _, name := range strings.Split(string(out), "\x00") {
		name = filepath.ToSlash(name)
		if name == "" || strings.HasPrefix(name, "kit/") { // category K: the search skips the kit
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			if os.IsNotExist(err) { // deleted in the work tree, not yet committed
				continue
			}
			return nil, "", fmt.Errorf("read %s: %w\nTry: check the file permissions", name, err)
		}
		head := data
		if len(head) > 8000 {
			head = head[:8000]
		}
		if bytes.IndexByte(head, 0) >= 0 { // a binary file
			continue
		}
		text := strings.ReplaceAll(string(data), "\r\n", "\n")
		if !mayHit(strings.ToLower(text)) && !mayWeb(text) { // no hit: the scan can skip the file
			continue
		}
		files = append(files, trackedFile{path: name, lines: strings.Split(text, "\n")})
	}
	return files, "", nil
}

// webTermRow reports whether a row may allow a removed web term: the rows D, E, and F.
func webTermRow(r compiledRow) bool {
	return r.cat == "D" || r.cat == "E" || r.cat == "F"
}

// scanResult holds the failures of both guards and the number of hits of each row.
type scanResult struct {
	nodeFailures []hit
	webFailures  []hit
	used         []int
	total        int
}

var (
	resultOnce sync.Once
	result     scanResult
)

// scan runs both guards once for the whole package.
func scan(t testing.TB) scanResult {
	t.Helper()
	files := repoFiles(t)
	resultOnce.Do(func() {
		rows := compileRows(t, allowRows)
		result.used = make([]int, len(rows))
		for _, f := range files {
			var fileRows []compiledRow // the rows whose glob matches the path
			for _, r := range rows {
				if r.path.MatchString(f.path) {
					fileRows = append(fileRows, r)
				}
			}
			for i, line := range f.lines {
				if mayHit(strings.ToLower(line)) && hitPattern.MatchString(line) {
					result.total++
					if len(uncovered(fileRows, hitPattern, f.path, line, result.used, nil)) > 0 {
						result.nodeFailures = append(result.nodeFailures, hit{path: f.path, num: i + 1, text: line})
					}
				}
				if mayWeb(line) && removedWebTerms.MatchString(line) {
					if len(uncovered(fileRows, removedWebTerms, f.path, line, result.used, webTermRow)) > 0 {
						result.webFailures = append(result.webFailures, hit{path: f.path, num: i + 1, text: line})
					}
				}
			}
		}
	})
	return result
}

func report(t *testing.T, what string, failures []hit) {
	t.Helper()
	if out := os.Getenv("REPOCHECK_OUT"); out != "" {
		var b strings.Builder
		for _, h := range failures {
			b.WriteString(h.String() + "\n")
		}
		if err := os.WriteFile(out, []byte(b.String()), 0o644); err != nil {
			t.Logf("write REPOCHECK_OUT: %v", err)
		}
	}
	var b strings.Builder
	for i, h := range failures {
		if i == maxReport {
			fmt.Fprintf(&b, "... and %d more\n", len(failures)-maxReport)
			break
		}
		b.WriteString(h.String() + "\n")
	}
	t.Errorf("%d lines %s:\n%s", len(failures), what, b.String())
}

// TestNoNodeWords is the exit rule of ADR 0041 section 1.3. Every hit of
// (?i)node|pnpm|corepack|npm|npx in a tracked file outside kit/ must match a row of allowRows.
func TestNoNodeWords(t *testing.T) {
	res := scan(t)
	failures := res.nodeFailures
	t.Logf("%d lines with a hit", res.total)
	if len(failures) > 0 {
		report(t, "name Node, npm, npx, corepack, or pnpm with no row in allowRows (ADR 0041 section 1.3).\n"+
			"Try: remove the word. If the line names a thing that cannot go, add an exact row to internal/repocheck/rows_test.go", failures)
	}
}

// TestAllowRowsAreLive fails for a row that covers no hit, so dead rows go away.
func TestAllowRowsAreLive(t *testing.T) {
	used := scan(t).used
	var dead []string
	for i, r := range allowRows {
		if testing.Verbose() {
			t.Logf("row %3d %-4s hits %5d  %s  %s", i, r.cat, used[i], r.path, r.line)
		}
		if used[i] == 0 && !r.optional {
			dead = append(dead, fmt.Sprintf("row %d (%s): path %q line %q", i, r.cat, r.path, r.line))
		}
	}
	if len(dead) > 0 {
		t.Errorf("%d rows of allowRows cover no hit:\n%s\nTry: delete each dead row, or mark a row for future files optional", len(dead), strings.Join(dead, "\n"))
	}
}

// TestNoRemovedWebTerms is the second guard of ADR 0041 section 1.4. A removed web term may
// appear only where a row of the categories D, E, or F covers it.
func TestNoRemovedWebTerms(t *testing.T) {
	if failures := scan(t).webFailures; len(failures) > 0 {
		report(t, "name a removed web term with no row of the categories D, E, or F (ADR 0041 section 1.4).\n"+
			"Try: remove the term. The node arm and its files are gone", failures)
	}
}

// TestRowsStayNarrow proves that a new use of the old stack still fails. Each sample is a line
// that a future change could add. No row may cover it.
func TestRowsStayNarrow(t *testing.T) {
	rows := compileRows(t, allowRows)
	samples := []struct{ path, line string }{
		{"internal/build/web.go", `cmd := exec.Command("node", "build/index.js")`},
		{"internal/webtool/run.go", `return spexec.Run(ctx, "pnpm", "install", "--frozen-lockfile")`},
		{"internal/doctor/quick/tools.go", `if _, err := exec.LookPath("node"); err != nil {`},
		{"internal/build/image.go", `// Build the web image with node 24.`},
		{"internal/gen/page/gen.go", `args := []string{"npx", "playwright", "test"}`},
		{"internal/ci/setup.go", `run("corepack", "enable")`},
		{"internal/devloop/web.go", `const nodeServer = "build/index.js"`},
		{".github/workflows/ci.yml", `      - uses: actions/setup-node@v5`},
		{".github/workflows/ci.yml", `        run: corepack enable`},
		{".github/workflows/ci.yml", `      - run: pnpm install --frozen-lockfile`},
		{".github/workflows/e2e.yml", `      - run: npx playwright install chromium`},
		{"internal/templates/packs/web/files/web/Dockerfile.tmpl", `FROM node:24-alpine AS build`},
		{"internal/templates/packs/web/files/web/Dockerfile.tmpl", `RUN corepack enable && pnpm install`},
		{"internal/templates/packs/ci/files/.github/workflows/ci.yml.tmpl", `      - uses: pnpm/action-setup@v4`},
		{"internal/templates/packs/web/files/web/package.json.tmpl", `    "start": "node build/index.js",`},
		{"internal/templates/packs/web/files/web/svelte.config.js", `import adapter from '@sveltejs/adapter-node';`},
		{"internal/gen/service/templates/bun/Dockerfile", `CMD ["node", "server.js"]`},
		{"internal/build/image.go", `const webBase = "FROM node:24-alpine AS build\n"`},
		{"internal/build/image.go", `cmd.Env = append(cmd.Env, "NODE_OPTIONS=--max-semi-space-size=16")`},
		{"internal/build/web.go", `bin := "/usr/local/bin/node"`},
		{"internal/build/image.go", `const start = "CMD [\"node\", \"build/index.js\"]"`},
		{"internal/templates/packs/deploy/files/deploy/compose.yml.tmpl", `    image: "node:lts"`},
		{".github/workflows/ci.yml", `    container: 'node:current'`},
		{".github/workflows/release.yml", `      - run: npm version --no-git-tag-version "$TAG"`},
		{"docs/commands/dev.md", "Run `pnpm dev` in the web directory."},
		{"docs/commands/test.md", "Run `npx playwright test`."},
		{"docs/get-started/install.md", "Install Node.js 24 first."},
		{"docs/guides/deploy.md", "The web container runs node."},
		{"README.md", "You need Node and pnpm."},
		{"testdata/script/new_app.txtar", "exec pnpm install --offline"},
		{"testdata/e2e/web/run.sh", `node ./node_modules/.bin/playwright test`},
		{"scripts/perf/web.sh", `npm ci`},
		{"Makefile", `	cd web && pnpm build`},
		{"perf/baseline/web.json", `  "runtime": "node",`},
	}
	for _, s := range samples {
		if !mayHit(strings.ToLower(s.line)) {
			t.Errorf("the prefilter hitWords misses the sample %q.\nTry: add the word to hitWords", s.line)
		}
		if len(uncovered(rows, hitPattern, s.path, s.line, nil, nil)) == 0 {
			t.Errorf("a row covers the sample %s: %q. The rows are too wide.\nTry: narrow the row so that a new use of the old stack fails", s.path, s.line)
		}
	}
	webSamples := []struct{ path, line string }{
		{"internal/build/image.go", `dockerfile := "deploy/Dockerfile.web"`},
		{"internal/gen/page/gen.go", `files = append(files, "web/src/routes/+page.server.ts")`},
		{"internal/templates/packs/web/files/web/src/hooks.server.ts", `export const handle = sequence(auth);`},
		{"internal/templates/packs/deploy/files/deploy/compose.yml.tmpl", `    image: ${WEB_IMAGE}`},
		{"testdata/script/new_web.txtar", `exists web/src/hooks.server.ts`},
		{"docs/web.md", "Put the load in `+page.server.ts`."},
		{"internal/project/answers.go", `answers["frontend_mode"] = "embed"`},
	}
	for _, s := range webSamples {
		line := s.line
		if !removedWebTerms.MatchString(line) {
			line = s.path + " " + line // the path names the term
		}
		if !mayWeb(line) {
			t.Errorf("the prefilter webWords misses the sample %q.\nTry: add the term to webWords", line)
		}
		if len(uncovered(rows, removedWebTerms, s.path, line, nil, webTermRow)) == 0 {
			t.Errorf("a row allows the removed web term in the sample %s: %q. The rows are too wide.\nTry: narrow the row", s.path, s.line)
		}
	}
}

// TestGlobRegexp checks the glob syntax of the rows.
func TestGlobRegexp(t *testing.T) {
	cases := []struct {
		glob, path string
		want       bool
	}{
		{"docs/adr/*.md", "docs/adr/0041-remove-node.md", true},
		{"docs/adr/*.md", "docs/adr/sub/x.md", false},
		{"testdata/corpus/**", "testdata/corpus/a/b/c.txt", true},
		{"**/bun.lock", "bun.lock", true},
		{"**/bun.lock", "a/b/bun.lock", true},
		{"internal/**/*_test.go", "internal/x_test.go", true},
		{"internal/**/*_test.go", "internal/a/b/x_test.go", true},
		{"", "anything/at/all", true},
	}
	for _, c := range cases {
		if got := globRegexp(c.glob).MatchString(c.path); got != c.want {
			t.Errorf("glob %q path %q: got %v, want %v", c.glob, c.path, got, c.want)
		}
	}
	keys := make([]string, 0)
	for _, r := range allowRows {
		keys = append(keys, r.cat)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !regexp.MustCompile(`^[A-K]$`).MatchString(k) {
			t.Errorf("a row has the category %q. Use A to K.\nTry: fix the category of the row", k)
		}
	}
}
