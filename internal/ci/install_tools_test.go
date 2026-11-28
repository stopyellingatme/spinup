package ci_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/stopyellingatme/spinup/internal/stackversions"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

// installToolsBunAssets are the names of the release zips that install-tools.sh can ask for.
var installToolsBunAssets = []string{"darwin-x64", "darwin-aarch64", "linux-x64", "linux-aarch64"}

// installToolsBunZip returns a zip that holds bun-<platform>/bun, a shell script that prints version.
func installToolsBunZip(t *testing.T, platform, version string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	header := &zip.FileHeader{Name: "bun-" + platform + "/bun", Method: zip.Deflate}
	header.SetMode(0o755)
	file, err := writer.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(file, "#!/bin/sh\necho %s\n", version); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// installToolsServer serves a fake bun release. With good set to false, SHASUMS256.txt
// lists wrong checksums. The server records each path that it serves.
func installToolsServer(t *testing.T, version string, good bool) (*httptest.Server, func() []string) {
	t.Helper()
	files := map[string][]byte{}
	var sums strings.Builder
	for _, platform := range installToolsBunAssets {
		name := "bun-" + platform + ".zip"
		data := installToolsBunZip(t, platform, version)
		files[name] = data
		sum := sha256.Sum256(data)
		if !good {
			sum = sha256.Sum256(append(data, 'x'))
		}
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(sum[:]), name)
	}
	files["SHASUMS256.txt"] = []byte(sums.String())
	var (
		mu     sync.Mutex
		served []string
	)
	prefix := "/bun-v" + version + "/"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		served = append(served, r.URL.Path)
		mu.Unlock()
		data, ok := files[strings.TrimPrefix(r.URL.Path, prefix)]
		if !ok || !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	return server, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), served...)
	}
}

// installToolsRun runs install-tools.sh bun with a clean environment. PATH holds a spy
// directory with npm and node that log each call and fail, then the system directories.
func installToolsRun(t *testing.T, base string) (prefix, spyLog string, output []byte, err error) {
	t.Helper()
	work := t.TempDir()
	prefix = filepath.Join(work, "prefix")
	spy := filepath.Join(work, "spy")
	spyLog = filepath.Join(work, "spy.log")
	if err := os.MkdirAll(spy, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"npm", "node", "npx", "corepack"} {
		script := fmt.Sprintf("#!/bin/sh\necho %s \"$@\" >>%q\nexit 1\n", name, spyLog)
		if err := os.WriteFile(filepath.Join(spy, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(testutil.RepoRoot(t), "scripts", "ci", "install-tools.sh")
	cmd := exec.CommandContext(t.Context(), "bash", script, "bun")
	cmd.Env = []string{
		"PATH=" + spy + ":/usr/bin:/bin:/usr/sbin:/sbin",
		"HOME=" + work,
		"SPINUP_CI_PREFIX=" + prefix,
		"SPINUP_BUN_RELEASE_BASE=" + base,
	}
	output, err = cmd.CombinedOutput()
	return prefix, spyLog, output, err
}

func installToolsNeeds(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skipf("install-tools.sh supports Linux and macOS, not %s", runtime.GOOS)
	}
	for _, tool := range []string{"bash", "sh", "unzip", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not on PATH", tool)
		}
	}
	// The script PATH holds only the system directories, so the tools must be there.
	for _, tool := range []string{"unzip", "curl"} {
		if !installToolsInSystemPath(tool) {
			t.Skipf("%s is not in /usr/bin or /bin", tool)
		}
	}
}

func installToolsInSystemPath(tool string) bool {
	for _, dir := range []string{"/usr/bin", "/bin"} {
		if _, err := os.Stat(filepath.Join(dir, tool)); err == nil {
			return true
		}
	}
	return false
}

func installToolsBunPin(t *testing.T) string {
	t.Helper()
	stack, err := stackversions.Load()
	if err != nil {
		t.Fatal(err)
	}
	version := stack.NPM["bun"]
	if version == "" {
		t.Fatal("stackversions.yaml has no npm.bun pin")
	}
	return version
}

func installToolsSpyCalls(t *testing.T, spyLog string) string {
	t.Helper()
	data, err := os.ReadFile(spyLog)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestInstallToolsBunGoodChecksum(t *testing.T) {
	t.Parallel()
	installToolsNeeds(t)
	version := installToolsBunPin(t)
	server, servedPaths := installToolsServer(t, version, true)

	prefix, spyLog, output, err := installToolsRun(t, server.URL)
	if err != nil {
		t.Fatalf("install-tools.sh bun failed: %v\n%s", err, output)
	}
	if calls := installToolsSpyCalls(t, spyLog); calls != "" {
		t.Errorf("install-tools.sh ran a Node tool:\n%s", calls)
	}
	bun := filepath.Join(prefix, "bin", "bun")
	got, err := exec.CommandContext(t.Context(), bun, "--version").Output()
	if err != nil {
		t.Fatalf("run the installed bun: %v", err)
	}
	if strings.TrimSpace(string(got)) != version {
		t.Errorf("installed bun prints %q, want %q", got, version)
	}
	target, err := os.Readlink(filepath.Join(prefix, "bin", "bunx"))
	if err != nil || target != "bun" {
		t.Errorf("bunx link = %q, %v; want a link to bun", target, err)
	}
	served := servedPaths()
	if len(served) != 2 || !strings.HasSuffix(served[1], "/SHASUMS256.txt") {
		t.Errorf("served paths = %v, want one zip and SHASUMS256.txt", served)
	}
	for _, path := range served {
		if !strings.HasPrefix(path, "/bun-v"+version+"/") {
			t.Errorf("served path %s is outside the release bun-v%s", path, version)
		}
	}
	if !strings.Contains(string(output), "bun: "+bun) {
		t.Errorf("output does not name the installed bun:\n%s", output)
	}
}

func TestInstallToolsBunBadChecksum(t *testing.T) {
	t.Parallel()
	installToolsNeeds(t)
	version := installToolsBunPin(t)
	server, _ := installToolsServer(t, version, false)

	prefix, spyLog, output, err := installToolsRun(t, server.URL)
	if err == nil {
		t.Fatalf("install-tools.sh bun passed with a bad checksum:\n%s", output)
	}
	text := string(output)
	if !strings.Contains(text, "checksum mismatch") || !strings.Contains(text, "\nTry: ") {
		t.Errorf("output does not report the mismatch with a Try line:\n%s", text)
	}
	if calls := installToolsSpyCalls(t, spyLog); calls != "" {
		t.Errorf("install-tools.sh ran a Node tool:\n%s", calls)
	}
	if _, err := os.Stat(filepath.Join(prefix, "bin", "bun")); !os.IsNotExist(err) {
		t.Errorf("bun was installed after a bad checksum (stat error %v)", err)
	}
}
