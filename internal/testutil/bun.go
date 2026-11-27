package testutil

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math/bits"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	spexec "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/stackversions"
)

// The helpers in this file let a test run bun with no Node (ADR 0039 section 12.11.1).

// bunTry is the Try line of a missing bun.
const bunTry = "Try: run scripts/ci/install-tools.sh bun, or set SPINUP_BUN to a bun at or above the floor"

// blockedTools are the names that a no-node PATH must not resolve to a real tool.
var blockedTools = []string{"node", "nodejs", "npm", "npx", "corepack", "pnpm", "pnpx", "yarn", "yarnpkg"}

// NoNode is the environment of a run with bun and no Node.
type NoNode struct {
	// Env is the full environment list: the base list with PATH, the bun cache, and the
	// proxy variables replaced.
	Env []string
	// Log is the path of the spy log. Each call of the spy node appends one line.
	Log string
}

// BunFloor returns the lowest bun version that the tests accept: the npm.bun pin of the stack.
func BunFloor() (string, error) {
	stack, err := stackversions.Load()
	if err != nil {
		return "", fmt.Errorf("load the stack versions: %w\nTry: fix internal/stackversions/stackversions.yaml", err)
	}
	floor, err := stack.NPMVersion("bun")
	if err != nil {
		return "", fmt.Errorf("read the bun floor: %w\nTry: add npm.bun to internal/stackversions/stackversions.yaml", err)
	}
	return floor, nil
}

// FindBun finds a bun at or above the floor. The order is the env SPINUP_BUN (a file, or a
// directory that holds bun), then each bun on PATH, then $HOME/.spinup-ci/bin/bun. A bun below
// the floor is skipped.
func FindBun(t testing.TB) (path string, ok bool) {
	t.Helper()
	floor, err := BunFloor()
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range bunCandidates() {
		if version, err := bunVersion(candidate); err == nil && versionAtLeast(version, floor) {
			return candidate, true
		}
	}
	return "", false
}

// RequireBun returns the path of a bun at or above the floor. If no bun is found, it skips the
// test. When the env CI is set, it fails instead. On Windows it always skips.
func RequireBun(t testing.TB) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the bun tests do not run on Windows\nTry: run them on Linux or macOS")
	}
	path, ok := FindBun(t)
	if ok {
		return path
	}
	floor, err := BunFloor()
	if err != nil {
		t.Fatal(err)
	}
	message := fmt.Sprintf("no bun %s or later was found in SPINUP_BUN, PATH, or $HOME/.spinup-ci/bin\n%s", floor, bunTry)
	if os.Getenv("CI") != "" {
		t.Fatal(message)
	}
	t.Skip(message)
	return ""
}

// bunName is the file name of the bun binary on this platform.
func bunName() string {
	if runtime.GOOS == "windows" {
		return "bun.exe"
	}
	return "bun"
}

func bunCandidates() []string {
	var candidates []string
	if value := os.Getenv("SPINUP_BUN"); value != "" {
		if info, err := os.Stat(value); err == nil && info.IsDir() {
			value = filepath.Join(value, bunName())
		}
		candidates = append(candidates, value)
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		candidates = append(candidates, filepath.Join(dir, bunName()))
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".spinup-ci", "bin", bunName()))
	}
	return candidates
}

// bunVersion runs "<path> --version" and returns the printed version.
func bunVersion(path string) (string, error) {
	if !isExecutable(path) {
		return "", fmt.Errorf("%s is not an executable file", path)
	}
	result, err := spexec.OSRunner{}.Run(context.Background(), spexec.Cmd{
		Name:    path,
		Args:    []string{"--version"},
		Timeout: 30 * time.Second,
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(result.Stdout)), nil
}

// versionAtLeast compares the major, minor, and patch numbers. A text that is not a version is
// below every floor.
func versionAtLeast(version, floor string) bool {
	v, okV := versionParts(version)
	f, okF := versionParts(floor)
	return okV && okF && slices.Compare(v, f) >= 0
}

func versionParts(version string) ([]int, bool) {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if end := strings.IndexAny(version, "-+"); end >= 0 {
		version = version[:end]
	}
	fields := strings.Split(version, ".")
	if len(fields) != 3 {
		return nil, false
	}
	parts := make([]int, len(fields))
	for index, field := range fields {
		number, err := strconv.Atoi(field)
		if err != nil || number < 0 {
			return nil, false
		}
		parts[index] = number
	}
	return parts, true
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	return runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0
}

// bunSourceCache returns the shared bun cache of the test process (ADR 0039 section 12.4.1).
func bunSourceCache() (string, error) {
	if value := os.Getenv("BUN_INSTALL_CACHE_DIR"); value != "" {
		return filepath.Abs(value)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the bun cache: %w\nTry: set BUN_INSTALL_CACHE_DIR", err)
	}
	return filepath.Join(home, ".bun", "install", "cache"), nil
}

// WarmCache copies the packages that lockfile names from the shared bun cache to dst and returns
// dst. It never writes to the shared cache.
func WarmCache(t testing.TB, lockfile, dst string) string {
	t.Helper()
	if err := CopyBunCache(lockfile, dst); err != nil {
		t.Fatal(err)
	}
	return dst
}

// lockEntry matches one package line of bun.lock: `"key": ["name@version", ...],`. Group 1 is
// the spec, and group 2 is the array text without the trailing comma.
var lockEntry = regexp.MustCompile(`(?m)^\s+"[^"]+": (\["([^"]+)".*\]),?\s*$`)

// CopyBunCache is the form of WarmCache that returns an error. Scripts use it.
//
// Bun never caches three kinds of lock entries on a host, so CopyBunCache handles them:
//   - An entry with "os" or "cpu" values that exclude the host (also "cpu": "none") is skipped.
//   - An entry with "bundled": true is skipped. Its parent package holds the files.
//   - A prerelease version has the directory "<name>@<release>-<hash>@@@1". The hash is the
//     Wyhash11 of the prerelease tag in lowercase hex (see cacheDirPrefixes).
//
// Any other entry that the cache does not hold is an error with a Try line.
func CopyBunCache(lockfile, dst string) error {
	source, err := bunSourceCache()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(lockfile)
	if err != nil {
		return fmt.Errorf("read the bun lockfile: %w\nTry: pass the path of a bun.lock file", err)
	}
	packages := lockPackages(data)
	if len(packages) == 0 {
		return fmt.Errorf("read the bun lockfile %s: it names no registry package\nTry: pass the path of a bun.lock file", lockfile)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return fmt.Errorf("create the bun cache copy: %w\nTry: check the permissions of %s", err, dst)
	}
	coldTry := "Try: run bun install once with the network in a directory that holds this bun.lock, then repeat the test"
	for _, pkg := range packages {
		name, version := splitSpec(pkg)
		parent := filepath.Join(source, filepath.FromSlash(filepath.Dir(name)))
		entries, err := os.ReadDir(parent)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("read the bun cache %s: %w\nTry: check the permissions of the bun cache", parent, err)
		}
		prefixes := cacheDirPrefixes(filepath.Base(name), version)
		found := false
		for _, entry := range entries {
			if !entry.IsDir() || !slices.ContainsFunc(prefixes, func(prefix string) bool {
				return strings.HasPrefix(entry.Name(), prefix)
			}) {
				continue
			}
			found = true
			from := filepath.Join(parent, entry.Name())
			to := filepath.Join(dst, filepath.FromSlash(filepath.Dir(name)), entry.Name())
			if err := copyTree(from, to); err != nil {
				return fmt.Errorf("copy the bun cache entry %s: %w\nTry: check the free disk space and the permissions of %s", pkg, err, dst)
			}
		}
		if !found {
			return fmt.Errorf("the bun cache %s has no entry for %s (want the directory %s*)\n%s",
				source, pkg, filepath.Join(filepath.Dir(name), prefixes[0]), coldTry)
		}
	}
	return copyManifests(source, dst, packages)
}

// lockPackages returns the sorted, unique "name@version" specs of the registry packages of a
// bun.lock file that bun caches on this host. Workspace, git, and file entries have a ":" in the
// version and are skipped. So are the entries of kinds (a) and (b) of CopyBunCache.
func lockPackages(data []byte) []string {
	return lockPackagesFor(data, bunOS(runtime.GOOS), bunCPU(runtime.GOARCH))
}

// lockMeta holds the fields of the metadata object of a lock entry that decide if bun caches it.
type lockMeta struct {
	OS      json.RawMessage `json:"os"`
	CPU     json.RawMessage `json:"cpu"`
	Bundled bool            `json:"bundled"`
}

// lockPackagesFor is lockPackages for the host hostOS and hostCPU (in the names of npm).
func lockPackagesFor(data []byte, hostOS, hostCPU string) []string {
	var packages []string
	for _, match := range lockEntry.FindAllSubmatch(data, -1) {
		spec := string(match[2])
		name, version := splitSpec(spec)
		if name == "" || version == "" || strings.ContainsAny(version, ":/") {
			continue
		}
		if meta, ok := entryMeta(match[1]); ok {
			if meta.Bundled || !platformAllows(meta.OS, hostOS) || !platformAllows(meta.CPU, hostCPU) {
				continue
			}
		}
		packages = append(packages, spec)
	}
	slices.Sort(packages)
	return slices.Compact(packages)
}

// entryMeta reads the metadata object (the third item) of a lock entry array. An entry that does
// not parse, or that has no object, reports false: CopyBunCache then needs its cache entry.
func entryMeta(array []byte) (lockMeta, bool) {
	var items []json.RawMessage
	if err := json.Unmarshal(array, &items); err != nil || len(items) < 3 {
		return lockMeta{}, false
	}
	var meta lockMeta
	if err := json.Unmarshal(items[2], &meta); err != nil {
		return lockMeta{}, false
	}
	return meta, true
}

// platformAllows reports whether an "os" or "cpu" value (a string or a list) allows host. The
// rule is the rule of npm: a "!name" item excludes name, and a list with plain items must name
// the host. So "none" allows no host.
func platformAllows(value json.RawMessage, host string) bool {
	if len(value) == 0 || string(value) == "null" {
		return true
	}
	var items []string
	if err := json.Unmarshal(value, &items); err != nil {
		var one string
		if err := json.Unmarshal(value, &one); err != nil {
			return true
		}
		items = []string{one}
	}
	listed, allowed := false, false
	for _, item := range items {
		if excluded, negated := strings.CutPrefix(item, "!"); negated {
			if excluded == host {
				return false
			}
			continue
		}
		listed = true
		allowed = allowed || item == host
	}
	return !listed || allowed
}

// bunOS returns the npm name of a GOOS value.
func bunOS(goos string) string {
	if goos == "windows" {
		return "win32"
	}
	return goos
}

// bunCPU returns the npm name of a GOARCH value.
func bunCPU(goarch string) string {
	switch goarch {
	case "amd64":
		return "x64"
	case "386":
		return "ia32"
	}
	return goarch
}

// cacheDirPrefixes returns the name prefixes of the cache directory of base@version (base is the
// name without the scope). The first prefix is the canonical name.
//
// Bun names the directory "<base>@<version>@@@<cache version>" for a plain version. For a
// version with a prerelease tag or build metadata it writes the hash of the tag instead of the
// tag: "<base>@<major>.<minor>.<patch>-<lower hex of Wyhash11(pre)>+<UPPER hex of
// Wyhash11(build)>@@@1". The prerelease rule was checked on a real cache: @polka/url@1.0.0-next.29
// is url@1.0.0-1d148b7bc578d274@@@1. A hash with leading zeros is also tried without the zeros.
func cacheDirPrefixes(base, version string) []string {
	core, build, hasBuild := strings.Cut(version, "+")
	release, pre, hasPre := strings.Cut(core, "-")
	if !hasPre && !hasBuild {
		return []string{base + "@" + version + "@@"}
	}
	padded, short := base+"@"+release, base+"@"+release
	if hasPre {
		hash := wyhash11([]byte(pre))
		padded += fmt.Sprintf("-%016x", hash)
		short += fmt.Sprintf("-%x", hash)
	}
	if hasBuild {
		hash := wyhash11([]byte(build))
		padded += fmt.Sprintf("+%016X", hash)
		short += fmt.Sprintf("+%X", hash)
	}
	if padded == short {
		return []string{padded + "@@"}
	}
	return []string{padded + "@@", short + "@@"}
}

// wyhashPrimes are the constants of Wyhash11 (the Wyhash of Zig before 0.11, which bun keeps as
// bun.Wyhash11 for the hash of a semver tag).
var wyhashPrimes = [5]uint64{0xa0761d6478bd642f, 0xe7037ed1a0b428db, 0x8ebc6af09c88c6e3, 0x589965cc75374cc3, 0x1d8e4e27c47d124f}

// wyhash11 returns the Wyhash11 hash of input with the seed 0, the seed that bun uses.
func wyhash11(input []byte) uint64 {
	var seed uint64
	p := wyhashPrimes
	mum := func(a, b uint64) uint64 {
		hi, lo := bits.Mul64(a, b)
		return hi ^ lo
	}
	mix0 := func(a, b, s uint64) uint64 { return mum(a^s^p[0], b^s^p[1]) }
	mix1 := func(a, b, s uint64) uint64 { return mum(a^s^p[2], b^s^p[3]) }
	le := func(n int, b []byte) uint64 {
		var v uint64
		for i := n - 1; i >= 0; i-- {
			v = v<<8 | uint64(b[i])
		}
		return v
	}
	swapped := func(b []byte) uint64 { return le(4, b)<<32 | le(4, b[4:]) }
	tail := func(b []byte, n int) uint64 {
		switch n {
		case 1, 2, 4:
			return le(n, b)
		case 3:
			return le(2, b)<<8 | le(1, b[2:])
		case 5:
			return le(4, b)<<8 | le(1, b[4:])
		case 6:
			return le(4, b)<<16 | le(2, b[4:])
		case 7:
			return le(4, b)<<24 | le(2, b[4:])<<8 | le(1, b[6:])
		}
		return swapped(b)
	}
	aligned := len(input) - len(input)%32
	for i := 0; i < aligned; i += 32 {
		b := input[i:]
		seed = mix0(le(8, b), le(8, b[8:]), seed) ^ mix1(le(8, b[16:]), le(8, b[24:]), seed)
	}
	rest := input[aligned:]
	switch n := len(rest); {
	case n == 0:
	case n <= 8:
		seed = mix0(tail(rest, n), p[4], seed)
	case n <= 16:
		seed = mix0(swapped(rest), tail(rest[8:], n-8), seed)
	case n <= 24:
		seed = mix0(swapped(rest), swapped(rest[8:]), seed) ^ mix1(tail(rest[16:], n-16), p[4], seed)
	default:
		seed = mix0(swapped(rest), swapped(rest[8:]), seed) ^ mix1(swapped(rest[16:]), tail(rest[24:], n-24), seed)
	}
	return mum(seed^uint64(len(input)), p[4])
}

// splitSpec splits "name@version" (the name can start with "@scope/").
func splitSpec(spec string) (name, version string) {
	at := strings.LastIndex(spec, "@")
	if at <= 0 {
		return "", ""
	}
	return spec[:at], spec[at+1:]
}

// copyManifests copies the *.npm manifest files of the packages. Bun names a manifest by a hash
// of the package name, so this reads the name from the tarball URL in the file
// (".../<name>/-/<file>.tgz"). Bun needs the manifests for "bun install --lockfile-only --offline".
func copyManifests(source, dst string, packages []string) error {
	want := map[string]bool{}
	for _, pkg := range packages {
		name, _ := splitSpec(pkg)
		want[name] = true
	}
	files, err := filepath.Glob(filepath.Join(source, "*.npm"))
	if err != nil {
		return fmt.Errorf("list the bun manifests: %w\nTry: check the bun cache path", err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("read the bun manifest %s: %w\nTry: check the permissions of the bun cache", file, err)
		}
		if !want[manifestName(data)] {
			continue
		}
		if err := copyFile(file, filepath.Join(dst, filepath.Base(file)), 0o644); err != nil {
			return fmt.Errorf("copy the bun manifest %s: %w\nTry: check the free disk space and the permissions of %s", file, err, dst)
		}
	}
	return nil
}

// manifestName returns the package name of the first tarball URL in a bun manifest.
func manifestName(data []byte) string {
	marker := bytes.Index(data, []byte("/-/"))
	if marker < 0 {
		return ""
	}
	scheme := bytes.LastIndex(data[:marker], []byte("://"))
	if scheme < 0 {
		return ""
	}
	rest := data[scheme+3 : marker]
	slash := bytes.IndexByte(rest, '/')
	if slash < 0 {
		return ""
	}
	return string(rest[slash+1:])
}

// copyTree copies a directory with its files, modes, and symlinks.
func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case info.Mode().IsRegular():
			return copyFile(path, target, info.Mode().Perm())
		default:
			return nil
		}
	})
}

func copyFile(from, to string, perm fs.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm|0o200)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// NoNodeEnv builds the environment of a run with bun and no Node under a new temporary directory.
// bun is the absolute path of the bun to use. base is the environment to start from (for
// example os.Environ()). If base has no BUN_INSTALL_CACHE_DIR, the run gets a new empty cache.
func NoNodeEnv(t testing.TB, bun string, base []string) NoNode {
	t.Helper()
	n, err := BuildNoNode(t.TempDir(), bun, base)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// AssertNoNodeCalls fails the test with the log content when the spy node was called.
func (n NoNode) AssertNoNodeCalls(t testing.TB) {
	t.Helper()
	calls, err := n.Calls()
	if err != nil {
		t.Fatal(err)
	}
	if calls != "" {
		t.Fatalf("a no-node run called a blocked tool:\n%s\nTry: run each JavaScript tool as bun --bun or bunx --bun", calls)
	}
}

// Calls returns the content of the spy log.
func (n NoNode) Calls() (string, error) {
	data, err := os.ReadFile(n.Log)
	if err != nil {
		return "", fmt.Errorf("read the spy log: %w\nTry: build the environment with NoNodeEnv", err)
	}
	return string(data), nil
}

// BuildNoNode is the form of NoNodeEnv that returns an error. dir must be a new directory.
// Scripts use it.
func BuildNoNode(dir, bun string, base []string) (NoNode, error) {
	if !filepath.IsAbs(bun) {
		return NoNode{}, fmt.Errorf("build a no-node environment: the bun path %q is not absolute\nTry: pass the path that FindBun returns", bun)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return NoNode{}, fmt.Errorf("build a no-node environment: %w\nTry: check the permissions of %s", err, dir)
	}
	log := filepath.Join(dir, "spy.log")
	if err := os.WriteFile(log, nil, 0o644); err != nil {
		return NoNode{}, fmt.Errorf("create the spy log: %w\nTry: check the permissions of %s", err, dir)
	}
	spy := "#!/bin/sh\nprintf '%s\\n' \"$0 $*\" >> " + shellQuote(log) + "\nexit 127\n"
	for _, name := range blockedTools {
		if err := spexec.WriteExecutable(filepath.Join(bin, name), []byte(spy), 0o755); err != nil {
			return NoNode{}, fmt.Errorf("write the spy %s: %w\nTry: check the permissions of %s", name, err, bin)
		}
	}
	for _, name := range []string{"bun", "bunx"} {
		if err := os.Symlink(bun, filepath.Join(bin, name)); err != nil {
			return NoNode{}, fmt.Errorf("link %s: %w\nTry: check symlink support in %s", name, err, bin)
		}
	}

	path := lookupEnv(base, "PATH")
	parts := []string{bin}
	for index, entry := range filepath.SplitList(path) {
		shadow, err := shadowDir(entry, filepath.Join(dir, fmt.Sprintf("shadow-%d", index)))
		if err != nil {
			return NoNode{}, err
		}
		parts = append(parts, shadow)
	}

	cache := lookupEnv(base, "BUN_INSTALL_CACHE_DIR")
	if cache == "" {
		cache = filepath.Join(dir, "bun-cache")
		if err := os.MkdirAll(cache, 0o755); err != nil {
			return NoNode{}, fmt.Errorf("create the bun cache: %w\nTry: check the permissions of %s", err, dir)
		}
	}
	set := map[string]string{
		"PATH":                  strings.Join(parts, string(os.PathListSeparator)),
		"BUN_INSTALL_CACHE_DIR": cache,
	}
	for key, value := range ProxyBlock() {
		set[key] = value
	}
	env := make([]string, 0, len(base)+len(set))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if _, ok := set[key]; !ok {
			env = append(env, entry)
		}
	}
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		env = append(env, key+"="+set[key])
	}
	return NoNode{Env: env, Log: log}, nil
}

// ProxyBlock returns the variables that block the network of bun (ADR 0039 section 12.4.1).
func ProxyBlock() map[string]string {
	return map[string]string{
		"HTTPS_PROXY": "http://127.0.0.1:9",
		"HTTP_PROXY":  "http://127.0.0.1:9",
		"https_proxy": "http://127.0.0.1:9",
		"http_proxy":  "http://127.0.0.1:9",
		"NO_PROXY":    "",
		"no_proxy":    "",
	}
}

// shadowDir returns dir when it holds no blocked tool. Otherwise it fills shadow with a link to
// every other executable of dir and returns shadow.
func shadowDir(dir, shadow string) (string, error) {
	if dir == "" {
		return dir, nil
	}
	// A directory that does not exist or cannot be read holds no tool to block, so it stays.
	entries, _ := os.ReadDir(dir)
	blocked := false
	for _, entry := range entries {
		if isBlocked(entry.Name()) {
			blocked = true
			break
		}
	}
	if !blocked {
		return dir, nil
	}
	if err := os.MkdirAll(shadow, 0o755); err != nil {
		return "", fmt.Errorf("create the shadow of %s: %w\nTry: check the permissions of %s", dir, err, filepath.Dir(shadow))
	}
	for _, entry := range entries {
		name := entry.Name()
		source := filepath.Join(dir, name)
		if isBlocked(name) || !isExecutable(source) {
			continue
		}
		if err := os.Symlink(source, filepath.Join(shadow, name)); err != nil {
			return "", fmt.Errorf("link %s into the shadow: %w\nTry: check symlink support in %s", source, err, shadow)
		}
	}
	return shadow, nil
}

func isBlocked(name string) bool {
	if runtime.GOOS == "windows" {
		name = strings.ToLower(name)
		name = strings.TrimSuffix(name, filepath.Ext(name))
	}
	return slices.Contains(blockedTools, name)
}

func lookupEnv(env []string, key string) string {
	value := ""
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == key {
			value = v
		}
	}
	return value
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}
