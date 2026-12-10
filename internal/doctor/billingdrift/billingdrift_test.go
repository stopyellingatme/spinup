package billingdrift

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/doctor"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
)

func TestDrift(t *testing.T) {
	root := t.TempDir()
	c := &doctor.Context{Root: root}
	lock := manifest.New()
	if err := lock.Save(filepath.Join(root, project.LockFile)); err != nil {
		t.Fatal(err)
	}
	if got := runCheck(context.Background(), c); got.Status != doctor.Skip {
		t.Fatal(got)
	}
	lock.Packs = []string{"billing"}
	if err := lock.Save(filepath.Join(root, project.LockFile)); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(root, project.ConfigFile)
	if err := os.WriteFile(config, nil, 0600); err != nil {
		t.Fatal(err)
	}
	got := runCheck(context.Background(), c)
	if got.Status != doctor.Warn || got.Try != "run spinup g billing" || !strings.Contains(got.Message, project.BillingFilePath) || !strings.Contains(got.Message, project.BillingTSFilePath) {
		t.Fatal(got)
	}
	d := (&project.Config{}).BillingConfig()
	for _, f := range []struct {
		path string
		data []byte
	}{{project.BillingFilePath, project.RenderBillingFile(d)}, {project.BillingTSFilePath, project.RenderBillingTSFile(d)}} {
		p := filepath.Join(root, f.path)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f.data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if got := runCheck(context.Background(), c); got.Status != doctor.OK {
		t.Fatal(got)
	}
	if err := os.WriteFile(config, []byte("[billing]\ntrial_days=731\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := runCheck(context.Background(), c); got.Status != doctor.Warn || !strings.Contains(got.Message, "invalid billing") {
		t.Fatal(got)
	}
}

// TestRoleHasNoEffect checks the warning for a plan role (ADR 0043 section 12.5).
func TestRoleHasNoEffect(t *testing.T) {
	root := t.TempDir()
	c := &doctor.Context{Root: root}
	lock := manifest.New()
	lock.Packs = []string{"billing"}
	if err := lock.Save(filepath.Join(root, project.LockFile)); err != nil {
		t.Fatal(err)
	}
	toml := `[auth]
roles = ["manager", "staff", "pro", "team"]
[billing]
default_plan = "free"
[[billing.plans]]
name = "free"
[[billing.plans]]
name = "pro"
prices = ["pro_monthly"]
role = "pro"
[[billing.plans]]
name = "team"
prices = ["team_monthly"]
role = "team"
`
	if err := os.WriteFile(filepath.Join(root, project.ConfigFile), []byte(toml), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := project.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	d := config.BillingConfig()
	for _, f := range []struct {
		path string
		data []byte
	}{{project.BillingFilePath, project.RenderBillingFile(d)}, {project.BillingTSFilePath, project.RenderBillingTSFile(d)}} {
		p := filepath.Join(root, f.path)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f.data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	got := runCheck(context.Background(), c)
	want := "plan pro sets role, which has no effect since ADR 0043. plan team sets role, which has no effect since ADR 0043."
	if got.Status != doctor.Warn || got.Message != want || got.Try != "remove the key and guard the route with billing.Require" {
		t.Fatalf("result = %+v", got)
	}
}

// TestDriftSetupPriceAndMeters checks that a changed setup_price or meters list
// with no new render fails the check (ADR 0052 section 7.3).
func TestDriftSetupPriceAndMeters(t *testing.T) {
	root := t.TempDir()
	c := &doctor.Context{Root: root}
	lock := manifest.New()
	lock.Packs = []string{"billing"}
	if err := lock.Save(filepath.Join(root, project.LockFile)); err != nil {
		t.Fatal(err)
	}
	const base = "[billing]\nmeters = [\"report_pages\"]\n[[billing.plans]]\nname = \"free\"\n[[billing.plans]]\nname = \"pro\"\nprices = [\"pro_monthly\"]\nsetup_price = \"pro_setup\"\n"
	write := func(doc string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, project.ConfigFile), []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
	}
	render := func() {
		t.Helper()
		config, err := project.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		d := config.BillingConfig()
		for _, f := range []struct {
			path string
			data []byte
		}{{project.BillingFilePath, project.RenderBillingFile(d)}, {project.BillingTSFilePath, project.RenderBillingTSFile(d)}} {
			p := filepath.Join(root, f.path)
			if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, f.data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, changed := range map[string]string{
		"setup_price": strings.Replace(base, `setup_price = "pro_setup"`, `setup_price = "pro_onboarding"`, 1),
		"meters":      strings.Replace(base, `meters = ["report_pages"]`, `meters = ["report_pages", "exports"]`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			write(base)
			render()
			if got := runCheck(context.Background(), c); got.Status != doctor.OK {
				t.Fatalf("after the render: %+v", got)
			}
			write(changed)
			got := runCheck(context.Background(), c)
			if got.Status != doctor.Warn || got.Try != "run spinup g billing" || !strings.Contains(got.Message, project.BillingFilePath) {
				t.Fatalf("a changed %s with no new render: %+v", name, got)
			}
			render()
			if got := runCheck(context.Background(), c); got.Status != doctor.OK {
				t.Fatalf("after a new render: %+v", got)
			}
		})
	}
}
