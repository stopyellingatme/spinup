package mailer

import (
	"bytes"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/gen/registry"
	"github.com/stopyellingatme/spinup/internal/manifest"
)

func TestTenantQueuePlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		packs []string
		queue bool
	}{
		{"mail", []string{"mail"}, false},
		{"auth", []string{"mail", "auth"}, false},
		{"jobs", []string{"mail", "jobs"}, false},
		{"tenant", []string{"mail", "auth", "jobs"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := gen.Input{Root: t.TempDir(), Lock: &manifest.Lock{Packs: tc.packs}, Args: []string{"weekly_report", "title:string", "sent_at:time", "ref:uuid?"}}
			out, err := plan(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			again, err := plan(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(out, again) {
				t.Fatal("plans differ for the same input")
			}
			entries, err := os.ReadDir(in.Root)
			if err != nil || len(entries) != 0 {
				t.Fatalf("generator changed the root: %v, %v", entries, err)
			}
			want := map[string]string{
				dir + "/weekly_report_gen.go":                 "managed",
				dir + "/templates/weekly_report.subject.tmpl": "seed",
				dir + "/templates/weekly_report.txt.tmpl":     "seed",
				dir + "/templates/weekly_report.html.tmpl":    "seed",
			}
			if len(out.Plan.Files) != len(want) {
				t.Fatalf("files = %d", len(out.Plan.Files))
			}
			for _, f := range out.Plan.Files {
				if class, ok := want[f.Path]; !ok || f.Class != class || f.Mode != 0o644 {
					t.Fatalf("unexpected file: %s, %s, %o", f.Path, f.Class, f.Mode)
				}
				delete(want, f.Path)
				if !strings.HasSuffix(f.Path, ".go") {
					continue
				}
				if _, err := parser.ParseFile(token.NewFileSet(), f.Path, f.Data, parser.AllErrors); err != nil {
					t.Fatal(err)
				}
				source := string(f.Data)
				if !strings.Contains(source, "func (m *Mailers) SendWeeklyReport(ctx context.Context, to string, data WeeklyReportData) error {\n\treturn m.SendTemplate(ctx, to, \"weekly_report\", data)\n}") {
					t.Fatal("SendWeeklyReport changed")
				}
				if !tc.queue {
					if strings.Contains(source, "QueueWeeklyReport") || strings.Contains(source, "/kit/mail") {
						t.Fatal("tenant queue generated without auth and jobs")
					}
					continue
				}
				for _, fragment := range []string{
					`kitmail "github.com/stopyellingatme/spinup/kit/mail"`,
					`"github.com/stopyellingatme/spinup/kit/mail/queue"`,
					"func (m *Mailers) QueueWeeklyReport(ctx context.Context, q *queue.Queue, tenantID int64, key string, to string, data WeeklyReportData) error {\n\tmsg, err := kitmail.Render(Templates, \"weekly_report\", m.From, to, data)\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn q.Enqueue(ctx, tenantID, key, msg)\n}",
				} {
					if !strings.Contains(source, fragment) {
						t.Errorf("generated source lacks %q", fragment)
					}
				}
			}
		})
	}
}

func TestDeclarationCollisions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, file, declaration string
		packs                   []string
		collision               bool
	}{
		{"send", "custom.go", "func (*Mailers) SendWeeklyReport() {}", []string{"mail"}, true},
		{"data type", "custom.go", "type WeeklyReportData struct{}", []string{"mail"}, true},
		{"data value", "custom.go", "var WeeklyReportData int", []string{"mail"}, true},
		{"queue method", "custom.go", "func (*Mailers) QueueWeeklyReport() {}", []string{"mail", "auth", "jobs"}, true},
		{"queue function", "custom.go", "func QueueWeeklyReport() {}", []string{"mail", "auth", "jobs"}, true},
		{"no auth", "custom.go", "func (*Mailers) QueueWeeklyReport() {}", []string{"mail", "jobs"}, false},
		{"no jobs", "custom.go", "func (*Mailers) QueueWeeklyReport() {}", []string{"mail", "auth"}, false},
		{"regenerate", "weekly_report_gen.go", "type WeeklyReportData struct{}; func (*Mailers) SendWeeklyReport() {}; func (*Mailers) QueueWeeklyReport() {}", []string{"mail", "auth", "jobs"}, false},
		{"test file", "custom_test.go", "func QueueWeeklyReport() {}", []string{"mail", "auth", "jobs"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			path := filepath.Join(root, filepath.FromSlash(dir), tc.file)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			original := []byte("package mail\n" + tc.declaration + "\n")
			if err := os.WriteFile(path, original, 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := plan(t.Context(), gen.Input{Root: root, Lock: &manifest.Lock{Packs: tc.packs}, Args: []string{"weekly_report"}})
			if tc.collision {
				if err == nil || !strings.Contains(err.Error(), "Go name is already declared\nTry: use a different mailer name") {
					t.Fatalf("collision error = %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(data, original) {
				t.Fatalf("generator changed the existing file: %v", err)
			}
		})
	}
}

func TestPlan(t *testing.T) {
	t.Parallel()
	g, ok := registry.Lookup("mailer")
	if !ok {
		t.Fatal("mailer is not registered")
	}
	for _, tc := range []struct {
		name        string
		packs, args []string
		want        string
	}{
		{"welcome", []string{"api", "mail"}, []string{"welcome", "name:string"}, ""},
		{"typed", []string{"api", "mail"}, []string{"receipt", "sent_at:time", "due:date?", "key:uuid", "price:decimal", "count:int", "payload:json"}, ""},
		{"no mail", []string{"api"}, []string{"welcome"}, "Try: spinup module add mail"},
		{"no name", []string{"mail"}, nil, "expected a mailer name"},
		{"path", []string{"mail"}, []string{"../escape"}, "invalid mailer name"},
		{"reserved", []string{"mail"}, []string{"mailers"}, "reserved"},
		{"Go field collision", []string{"mail"}, []string{"welcome", "send_2fa:string", "send2fa:int"}, "Go field Send2fa is duplicated"},
		{"duplicate", []string{"mail"}, []string{"welcome", "name:string", "name:int"}, "duplicated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := gen.Input{Root: t.TempDir(), Lock: &manifest.Lock{Packs: tc.packs}, Args: tc.args}
			out, err := g.Run(t.Context(), in)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(out.Plan.Files) != 4 {
				t.Fatalf("files = %d", len(out.Plan.Files))
			}
			again, err := g.Run(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			for i, f := range out.Plan.Files {
				if !bytes.Equal(f.Data, again.Plan.Files[i].Data) {
					t.Fatal("non-deterministic output")
				}
				if _, err := os.Stat(filepath.Join(in.Root, f.Path)); !os.IsNotExist(err) {
					t.Fatalf("generator wrote %s", f.Path)
				}
				if strings.HasSuffix(f.Path, ".go") {
					if f.Class != "managed" {
						t.Fatalf("Go class: %s", f.Class)
					}
					if _, err := parser.ParseFile(token.NewFileSet(), f.Path, f.Data, parser.AllErrors); err != nil {
						t.Fatal(err)
					}
				} else if f.Class != "seed" {
					t.Fatalf("template class: %s", f.Class)
				}
			}
		})
	}
}
