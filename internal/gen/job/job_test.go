package job_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	exec "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/gen/job"
	"github.com/stopyellingatme/spinup/internal/gen/registry"
	genrun "github.com/stopyellingatme/spinup/internal/gen/run"
	"github.com/stopyellingatme/spinup/internal/manifest"
)

func TestParseName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in, snake, pascal, err string
	}{
		{in: "send_digest", snake: "send_digest", pascal: "SendDigest"},
		{in: "send-digest", snake: "send_digest", pascal: "SendDigest"},
		{in: "SendDigest", snake: "send_digest", pascal: "SendDigest"},
		{in: "sendDigest", snake: "send_digest", pascal: "SendDigest"},
		{in: "process_payments", snake: "process_payments", pascal: "ProcessPayments"},
		{in: "sync2", snake: "sync2", pascal: "Sync2"},
		{in: "", err: "use letters"},
		{in: "2fast", err: "starts with a digit"},
		{in: "send digest", err: "use letters"},
		{in: "register", err: "reserved"},
		{in: "Deps", err: "reserved"},
		{in: "load_test", err: "_test"},
		{in: "routes_gen", err: "_gen"},
		{in: "sync_linux", err: "GOOS or GOARCH"},
		{in: "sync_arm64", err: "GOOS or GOARCH"},
		{in: "sync_linux_arm64", err: "GOOS or GOARCH"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got, err := job.ParseName(tt.in)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) || !strings.Contains(err.Error(), "\nTry: ") {
					t.Fatalf("ParseName(%q) err = %v, want %q and a Try line", tt.in, err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Snake != tt.snake || got.Pascal != tt.pascal {
				t.Fatalf("ParseName(%q) = %+v", tt.in, got)
			}
		})
	}
}

func TestPlanRefusesExistingPascalName(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "api", "internal", "jobs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "send_2fa.go"), []byte(`package jobs

type Send2faArgs struct{}

func (Send2faArgs) Kind() string { return "send_2fa" }

func Send2fa(d Deps) any { return nil }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := generator(t).Run(context.Background(), gen.Input{
		Root: root,
		Lock: lock("base", "api", "jobs"),
		Args: []string{"send2fa"},
	})
	if err == nil || !strings.Contains(err.Error(), "Send2fa") || !strings.Contains(err.Error(), "Try: use a different job name") {
		t.Fatalf("err = %v", err)
	}
}

func lock(packs ...string) *manifest.Lock {
	return &manifest.Lock{Packs: packs, Answers: map[string]any{"module": "example.com/todo"}}
}

func generator(t *testing.T) gen.Generator {
	t.Helper()
	g, ok := registry.Lookup("job")
	if !ok {
		t.Fatal("the job generator is not registered")
	}
	return g
}

func TestRefusesWithoutJobsPack(t *testing.T) {
	t.Parallel()
	_, err := generator(t).Run(context.Background(), gen.Input{Root: t.TempDir(), Lock: lock("base", "api", "ci"), Args: []string{"send_digest"}})
	if err == nil || !strings.Contains(err.Error(), "Try: spinup module add jobs") {
		t.Fatalf("err = %v", err)
	}
}

func TestArguments(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"a", "b"}} {
		_, err := generator(t).Run(context.Background(), gen.Input{Root: t.TempDir(), Lock: lock("jobs"), Args: args})
		if err == nil || !strings.Contains(err.Error(), "Try: spinup g job send_digest") {
			t.Errorf("args %q: err = %v", args, err)
		}
	}
}

func TestPlan(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "api", "internal", "jobs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// An existing job, a type with Kind but no worker function, and a test file.
	files := map[string]string{
		"archive.go":      "package jobs\n\ntype ArchiveArgs struct{}\n\nfunc (ArchiveArgs) Kind() string { return \"archive\" }\n\nfunc Archive(d Deps) any { return nil }\n",
		"helper.go":       "package jobs\n\ntype LonelyArgs struct{}\n\nfunc (*LonelyArgs) Kind() string { return \"lonely\" }\n",
		"archive_test.go": "package jobs\n\ntype FakeArgs struct{}\n\nfunc (FakeArgs) Kind() string { return \"fake\" }\n\nfunc Fake() {}\n",
		"register.go":     "package jobs\n",
		"register_gen.go": "package jobs\n\nthis is not Go\n",
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := generator(t).Run(context.Background(), gen.Input{Root: root, Lock: lock("base", "api", "jobs"), Args: []string{"SendDigest"}})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range out.Plan.Files {
		got[f.Path+" "+f.Class] = string(f.Data)
	}
	jobFile, ok := got["api/internal/jobs/send_digest.go scaffold"]
	if !ok {
		t.Fatalf("plan = %v", keys(got))
	}
	for _, want := range []string{
		"type SendDigestArgs struct{}",
		`func (SendDigestArgs) Kind() string { return "send_digest" }`,
		"func SendDigest(d Deps) func(ctx context.Context, job jobs.Job[SendDigestArgs]) error {",
	} {
		if !strings.Contains(jobFile, want) {
			t.Errorf("send_digest.go does not contain %q:\n%s", want, jobFile)
		}
	}
	testFile := got["api/internal/jobs/send_digest_test.go scaffold"]
	if !strings.Contains(testFile, `"example.com/todo/api/db/migrations"`) || !strings.Contains(testFile, "func TestSendDigest(t *testing.T)") {
		t.Errorf("send_digest_test.go:\n%s", testFile)
	}
	register := got["api/internal/jobs/register_gen.go managed"]
	want := "\tjobs.Register(w, Archive(d))\n\tjobs.Register(w, SendDigest(d))\n}\n"
	if !strings.HasSuffix(register, want) || strings.Contains(register, "Lonely") || strings.Contains(register, "Fake") {
		t.Errorf("register_gen.go:\n%s", register)
	}
	if len(out.PostSteps) != 1 || out.PostSteps[0] != gen.PostGofmt {
		t.Errorf("post-steps = %v", out.PostSteps)
	}
	if len(out.Next) == 0 || len(out.Next) > 2 {
		t.Errorf("next = %v", out.Next)
	}

	// The same input gives the same plan.
	again, err := generator(t).Run(context.Background(), gen.Input{Root: root, Lock: lock("base", "api", "jobs"), Args: []string{"send_digest"}})
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range again.Plan.Files {
		if string(f.Data) != string(out.Plan.Files[i].Data) || f.Path != out.Plan.Files[i].Path {
			t.Fatalf("plan differs for %s", f.Path)
		}
	}
}

func TestScanSyntaxError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "broken.go"), []byte("package jobs\nfunc {"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := job.Scan(dir, nil)
	if err == nil || !strings.Contains(err.Error(), "broken.go") || !strings.Contains(err.Error(), "Try:") {
		t.Fatalf("err = %v", err)
	}
}

func TestScanMissingDir(t *testing.T) {
	t.Parallel()
	found, err := job.Scan(filepath.Join(t.TempDir(), "absent"), map[string][]byte{
		"ping.go": []byte("package jobs\ntype PingArgs struct{}\nfunc (PingArgs) Kind() string { return \"ping\" }\nfunc Ping(d Deps) any { return nil }\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0] != "Ping" {
		t.Fatalf("found = %v", found)
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestGeneratedJobKitMigrations(t *testing.T) {
	t.Parallel()
	for _, authenticated := range []bool{false, true} {
		t.Run(map[bool]string{false: "without auth", true: "with auth"}[authenticated], func(t *testing.T) {
			t.Parallel()
			packs := []string{"base", "api", "jobs"}
			if authenticated {
				packs = append(packs, "auth")
			}
			out, err := generator(t).Run(t.Context(), gen.Input{Root: t.TempDir(), Lock: lock(packs...), Args: []string{"send_digest"}})
			if err != nil {
				t.Fatal(err)
			}
			var source string
			for _, file := range out.Plan.Files {
				if file.Path == "api/internal/jobs/send_digest_test.go" {
					source = string(file.Data)
				}
			}
			if source == "" {
				t.Fatal("test file missing")
			}
			if strings.Contains(source, "testkit.WithKitMigrations(kitmigrations.FS)") != authenticated {
				t.Fatal(source)
			}
			if strings.Contains(source, `kitmigrations "example.com/todo/api/db/kit"`) != authenticated {
				t.Fatal(source)
			}
		})
	}
}

func TestLazyTemplatesRender(t *testing.T) {
	out, err := generator(t).Run(context.Background(), gen.Input{Root: t.TempDir(), Lock: lock("base", "api", "jobs"), Args: []string{"send_digest"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Plan.Files) != 3 {
		t.Fatalf("got %d generated files, want 3", len(out.Plan.Files))
	}
}

func TestPlanRegistersHandlerKinds(t *testing.T) {
	t.Parallel()
	const plain = `type AlphaArgs struct{}
func (AlphaArgs) Kind() string { return "alpha" }
func Alpha(d Deps) func(context.Context, jobs.Job[AlphaArgs]) error { return nil }
`
	const tenant = `type ZetaArgs struct{}
func (ZetaArgs) Kind() string { return "zeta" }
func Zeta(d Deps) func(context.Context, int64, jobs.Job[ZetaArgs]) error { return nil }
`
	const self = `type sweepArgs struct{}
func (sweepArgs) Kind() string { return "sweep" }
func sweep(d Deps) func(context.Context, int64, jobs.Job[sweepArgs]) error { return nil }
`
	for _, tc := range []struct{ name, source, schedule, want string }{
		{"tenant", tenant, "", "\tjobs.RegisterTenant(w, Zeta(d))\n"},
		{"mixed", tenant + plain, "", "\tjobs.Register(w, Alpha(d))\n\tjobs.Register(w, NewJob(d))\n\tjobs.RegisterTenant(w, Zeta(d))\n"},
		{"self plain", plain + self, "jobs.Register(w, sweep(d))", "\tjobs.Register(w, Alpha(d))\n\tjobs.Register(w, NewJob(d))\n"},
		{"self tenant", plain + self, "jobs.RegisterTenant(w, sweep(d))", "\tjobs.Register(w, Alpha(d))\n\tjobs.Register(w, NewJob(d))\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "api", "internal", "jobs")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "handlers.go"), []byte("package jobs\n"+tc.source), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.schedule != "" {
				if err := os.WriteFile(filepath.Join(dir, "schedule.go"), []byte("package jobs\nfunc schedule(w *jobs.Worker, d Deps) { "+tc.schedule+" }\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			out, err := generator(t).Run(t.Context(), gen.Input{Root: root, Lock: lock("jobs"), Args: []string{"new_job"}})
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range out.Plan.Files {
				if f.Path != job.RegisterFile {
					continue
				}
				got := string(f.Data)
				if !strings.Contains(got, tc.want) || strings.Contains(got, "sweep(d)") {
					t.Fatalf("register source:\n%s\nwant lines:\n%s", got, tc.want)
				}
				return
			}
			t.Fatal("register source missing")
		})
	}
}

func TestForceRegistersAppliedJob(t *testing.T) {
	t.Parallel()
	const tenant = `package jobs

type PingArgs struct { TenantID int64 }
func (PingArgs) Kind() string { return "ping" }
func (a PingArgs) Tenant() int64 { return a.TenantID }
func Ping(d Deps) func(context.Context, int64, jobs.Job[PingArgs]) error { return nil }
`
	const global = `package jobs

type PingArgs struct { Value string }
func (PingArgs) Kind() string { return "ping" }
func Ping(d Deps) func(context.Context, jobs.Job[PingArgs]) error { return nil }
`
	for _, tc := range []struct {
		name, source string
		tenant       bool
	}{
		{"new", "", false},
		{"new_tenant", "", true},
		{"tenant", tenant, true},
		{"global", global, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			registration := "jobs.Register(w, Ping(d))"
			signature := "func Ping(d Deps) func(ctx context.Context, job jobs.Job[PingArgs]) error"
			if tc.tenant {
				registration = "jobs.RegisterTenant(w, Ping(d))"
				signature = "func Ping(d Deps) func(ctx context.Context, tenantID int64, job jobs.Job[PingArgs]) error"
			}
			root := t.TempDir()
			dir := filepath.Join(root, filepath.FromSlash(job.Dir))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			jobPath := filepath.Join(dir, "ping.go")
			if tc.source != "" {
				if err := os.WriteFile(jobPath, []byte(tc.source), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			appLock := manifest.New()
			appLock.Packs = []string{"base", "api", "jobs"}
			appLock.Answers["module"] = "example.com/app"
			if err := appLock.Save(filepath.Join(root, "spinup.lock")); err != nil {
				t.Fatal(err)
			}
			g := generator(t)
			original := g.Run
			var plannedJob string
			g.Run = func(ctx context.Context, in gen.Input) (*gen.Output, error) {
				out, err := original(ctx, in)
				if err != nil {
					return nil, err
				}
				var register string
				for _, file := range out.Plan.Files {
					if file.Path == job.RegisterFile {
						register = string(file.Data)
					}
					if file.Path == job.Dir+"/ping_test.go" && tc.tenant {
						for _, want := range []string{"TenantID: 1", "work(context.Background(), job.Args.TenantID, job)"} {
							if !strings.Contains(string(file.Data), want) {
								t.Errorf("test scaffold misses %q:\n%s", want, file.Data)
							}
						}
					}
					if file.Path == job.Dir+"/ping.go" {
						if tc.tenant && (!strings.Contains(string(file.Data), "Tenant() int64") || !strings.Contains(string(file.Data), "`json:\"tenant_id\"`")) {
							t.Errorf("tenant scaffold misses tenant arguments:\n%s", file.Data)
						}
						plannedJob = string(file.Data)
					}
				}
				if strings.Count(register, registration) != 1 {
					t.Errorf("planned registration =\n%s\nwant %s", register, registration)
				}
				return out, nil
			}
			flags := pflag.NewFlagSet("job", pflag.ContinueOnError)
			flags.Bool("force", false, "overwrite files with different content")
			g.Flags(flags)
			args := []string{"--force"}
			if tc.tenant {
				args = append(args, "--tenant")
			}
			if err := flags.Parse(args); err != nil {
				t.Fatal(err)
			}
			fake := &exec.Fake{}
			fake.Expect("gofmt", "-w", filepath.Join("internal", "jobs", "ping.go"), filepath.Join("internal", "jobs", "ping_test.go"), filepath.Join("internal", "jobs", "register_gen.go")).Return("", "", 0)
			_, err := genrun.Run(t.Context(), g, []string{"ping"}, flags, genrun.Options{Root: root, Force: true, Runner: fake})
			if err != nil {
				t.Fatal(err)
			}
			applied, err := os.ReadFile(jobPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(applied) != plannedJob || !strings.Contains(string(applied), signature) {
				t.Errorf("applied job differs from the requested scaffold:\n%s", applied)
			}
			register, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(job.RegisterFile)))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(register), registration) != 1 {
				t.Errorf("applied registration =\n%s\nwant %s", register, registration)
			}
		})
	}
}

func TestTenantFlag(t *testing.T) {
	g := generator(t)
	if g.Flags == nil {
		t.Fatal("job generator has no --tenant flag")
	}
	flags := pflag.NewFlagSet("job", pflag.ContinueOnError)
	g.Flags(flags)
	if tenant, err := flags.GetBool("tenant"); err != nil || tenant {
		t.Fatalf("tenant default = %v, %v, want false", tenant, err)
	}
	if err := flags.Parse([]string{"--tenant"}); err != nil {
		t.Fatal(err)
	}
}

func TestForceRefusesJobKindChange(t *testing.T) {
	t.Parallel()
	for _, existingTenant := range []bool{false, true} {
		t.Run(map[bool]string{false: "global_to_tenant", true: "tenant_to_global"}[existingTenant], func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dir := filepath.Join(root, filepath.FromSlash(job.Dir))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			parameter := ""
			hint := "Try: spinup g job ping --force"
			if existingTenant {
				parameter = "int64, "
				hint = "Try: spinup g job ping --tenant --force"
			}
			source := "package jobs\ntype PingArgs struct{}\nfunc (PingArgs) Kind() string { return \"ping\" }\nfunc Ping(d Deps) func(context.Context, " + parameter + "jobs.Job[PingArgs]) error { return nil }\n"
			before := map[string]string{"ping.go": source, "ping_test.go": "package jobs\n// Keep this test.\n", "register_gen.go": "package jobs\n// Keep this registration.\n"}
			for name, data := range before {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			appLock := manifest.New()
			appLock.Packs = []string{"base", "api", "jobs"}
			appLock.Answers["module"] = "example.com/app"
			lockPath := filepath.Join(root, "spinup.lock")
			if err := appLock.Save(lockPath); err != nil {
				t.Fatal(err)
			}
			lockBefore, err := os.ReadFile(lockPath)
			if err != nil {
				t.Fatal(err)
			}
			flags := pflag.NewFlagSet("job", pflag.ContinueOnError)
			flags.Bool("force", true, "overwrite files with different content")
			g := generator(t)
			g.Flags(flags)
			if !existingTenant {
				if err := flags.Parse([]string{"--tenant"}); err != nil {
					t.Fatal(err)
				}
			}
			_, err = genrun.Run(t.Context(), generator(t), []string{"ping"}, flags, genrun.Options{Root: root, Force: true, Runner: &exec.Fake{}})
			if err == nil || !strings.Contains(err.Error(), "cannot generate job") || !strings.Contains(err.Error(), "handler") || !strings.HasSuffix(err.Error(), hint) {
				t.Errorf("kind change error = %v, want refusal with %q", err, hint)
			}
			for name, want := range before {
				got, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil || string(got) != want {
					t.Errorf("%s changed before refusal: %s, %v", name, got, err)
				}
			}
			if got, err := os.ReadFile(lockPath); err != nil || string(got) != string(lockBefore) {
				t.Errorf("spinup.lock changed before refusal: %v", err)
			}
		})
	}
}
