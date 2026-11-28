package service

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"text/template"

	"github.com/spf13/pflag"

	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/gen/registry"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/services"
	"github.com/stopyellingatme/spinup/internal/stackversions"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

//go:embed all:templates
var templates embed.FS

func init() {
	registry.Register(gen.Generator{
		Name: "service", Short: "Add a sidecar service",
		Example: `  # Add a Rust sidecar service
  spinup g service thumbs --lang rust

  # Add a Python PDF report service
  spinup g service reports --lang python --kind pdf

  # Add a Bun service with a public route behind sign-in
  spinup g service hooks --lang bun --public /svc/hooks --auth session`,
		Usage: "<name> --lang rust|python|bun|<plugin>/<template> [--kind service|pdf] [--port 8080] [--dev-port N] [--public /svc/<name>] [--auth none|session] [--no-openapi]",
		Flags: flags, Run: plan,
	})
}

func flags(fs *pflag.FlagSet) {
	fs.String("lang", "", "service language or plugin template (required)")
	fs.String("kind", kindService, "template variant: service, or pdf with --lang python")
	fs.Int("port", 8080, "container port")
	fs.Int("dev-port", 0, "host port (default: first unused port from 8101)")
	fs.String("public", "", "public URL prefix")
	fs.String("auth", "none", "public route authentication: none or session")
	fs.Bool("no-openapi", false, "omit the OpenAPI file and Go client")
}

func plan(ctx context.Context, in gen.Input) (*gen.Output, error) {
	if len(in.Args) != 1 {
		return nil, fmt.Errorf("cannot generate service: expected one name\nTry: spinup g service ocr --lang rust")
	}
	name := in.Args[0]
	if err := services.ValidName(name); err != nil {
		return nil, err
	}
	if in.Flags == nil {
		return nil, fmt.Errorf("cannot generate service: --lang is required\nTry: spinup g service %s --lang rust", name)
	}
	lang, _ := in.Flags.GetString("lang")
	pluginName, templateName, pluginTemplate := strings.Cut(lang, "/")
	if lang == "node" {
		// The bun template replaced the Node template (ADR 0039 section 12.10.2, ADR 0041 section 4).
		return nil, fmt.Errorf("cannot generate service: --lang node is no longer supported\nTry: spinup g service %s --lang bun, and read docs/upgrade/remove-node.md", name)
	}
	if lang != "rust" && lang != "python" && lang != "bun" && (!pluginTemplate || pluginName == "" || templateName == "" || strings.Contains(templateName, "/")) {
		return nil, fmt.Errorf("cannot generate service: --lang is required and must be rust, python, or bun, got %q\nTry: spinup g service %s --lang rust", lang, name)
	}
	kind, _ := in.Flags.GetString("kind")
	switch {
	case kind != kindService && kind != kindPDF:
		return nil, fmt.Errorf("cannot generate service: --kind must be service or pdf, got %q\nTry: spinup g service %s --lang python --kind pdf", kind, name)
	case kind == kindPDF && lang != "python":
		return nil, fmt.Errorf("cannot generate service: --kind pdf needs --lang python, got %q\nTry: spinup g service %s --lang python --kind pdf", lang, name)
	}
	dir := services.ContextDir(name)
	if _, err := os.Lstat(filepath.Join(in.Root, filepath.FromSlash(dir))); err == nil {
		return nil, fmt.Errorf("cannot generate service %q: %s already exists\nTry: choose another service name", name, dir)
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("inspect %s: %w\nTry: check the directory permissions", dir, err)
	}
	src, err := os.ReadFile(filepath.Join(in.Root, project.ConfigFile))
	if err != nil {
		return nil, fmt.Errorf("read spinup.toml: %w\nTry: check the file and its permissions", err)
	}
	config, err := project.Parse(src)
	if err != nil {
		return nil, fmt.Errorf("read service declarations: %w\nTry: correct spinup.toml", err)
	}
	for _, existing := range config.Services {
		if existing.Name == name {
			return nil, fmt.Errorf("cannot generate service %q: spinup.toml already declares the name\nTry: choose another service name", name)
		}
	}
	svc, noOpenAPI, err := serviceConfig(in, config, name)
	if err != nil {
		return nil, err
	}
	if pluginTemplate {
		out, err := planPlugin(ctx, in, src, config, name, pluginName, templateName)
		if err != nil {
			return nil, err
		}
		if err := addPluginRouteConfig(out, src, svc); err != nil {
			return nil, err
		}
		return out, nil
	}
	switch lang {
	case "python":
		svc.Healthcheck = []string{"/app/.venv/bin/python", "-m", "service.healthcheck"}
	case "bun":
		svc.Healthcheck = []string{"/usr/local/bin/bun", "/app/src/healthcheck.ts"}
	default:
		svc.Healthcheck = []string{"/service", "healthcheck"}
	}
	stack, err := stackversions.Load()
	if err != nil {
		return nil, fmt.Errorf("load service versions: %w\nTry: report this as a spinup bug", err)
	}
	data := templateData{Name: name, App: config.App.Name, Port: svc.Port}
	for _, image := range []struct {
		name string
		ref  *string
	}{
		{"rust", &data.RustImage}, {"distroless-static-debian13", &data.DistrolessImage},
		{"python", &data.PythonImage}, {"uv", &data.UVImage},
		{"oven-bun-slim", &data.BunImage},
	} {
		pin, err := stack.Image(image.name)
		if err != nil {
			return nil, fmt.Errorf("load service image: %w\nTry: report this as a spinup bug", err)
		}
		*image.ref = pin.Ref()
	}
	trees := []string{lang}
	if kind == kindPDF {
		trees = append(trees, "python-pdf")
		svc.Memory, svc.TmpSize = pdfMemory, pdfTmpSize
	}
	p, err := renderTemplates(trees, svc, data)
	if err != nil {
		return nil, err
	}
	if err := p.Add(vfs.File{Path: project.ConfigFile, Data: appendTable(src, svc), Mode: 0o644, Class: string(manifest.Scaffold)}); err != nil {
		return nil, fmt.Errorf("plan spinup.toml: %w\nTry: report this as a spinup bug", err)
	}
	next := []string{"spinup dev"}
	if !noOpenAPI {
		next = append([]string{"spinup g client"}, next...)
	}
	return &gen.Output{Plan: p, Edits: []string{project.ConfigFile}, Next: next}, nil
}

func addPluginRouteConfig(out *gen.Output, src []byte, route services.Service) error {
	if !route.IsPublic() && route.Auth == "" {
		return nil
	}
	for i := range out.Plan.Files {
		file := &out.Plan.Files[i]
		if file.Path != project.ConfigFile {
			continue
		}
		config, err := project.Parse(file.Data)
		if err != nil || len(config.Services) == 0 {
			return fmt.Errorf("plan plugin service route: cannot read generated spinup.toml\nTry: report this as a spinup bug")
		}
		svc := config.Services[len(config.Services)-1]
		svc.Public = route.Public
		svc.Auth = route.Auth
		file.Data = appendTable(src, svc)
		return nil
	}
	return fmt.Errorf("plan plugin service route: generated spinup.toml is missing\nTry: report this as a spinup bug")
}

func serviceConfig(in gen.Input, config *project.Config, name string) (services.Service, bool, error) {
	port, _ := in.Flags.GetInt("port")
	devPort, _ := in.Flags.GetInt("dev-port")
	if !in.Flags.Changed("dev-port") {
		devPort = nextDevPort(config.Services)
	}
	noOpenAPI, _ := in.Flags.GetBool("no-openapi")
	svc := services.Service{Name: name, Port: port, DevPort: devPort, Health: "/healthz"}
	if in.Flags.Changed("public") {
		svc.Public, _ = in.Flags.GetString("public")
		if svc.Public == "" {
			return services.Service{}, false, fmt.Errorf("cannot generate service: --public requires a URL prefix\nTry: pass --public /svc/%s", name)
		}
	}
	if in.Flags.Changed("auth") {
		svc.Auth, _ = in.Flags.GetString("auth")
	}
	if !noOpenAPI {
		svc.OpenAPI = "openapi.yaml"
	}
	if err := services.Validate(append(config.Services, svc), nil); err != nil {
		return services.Service{}, false, err
	}
	if svc.AuthMode() == services.AuthSession && !slices.Contains(config.Modules, "auth") {
		return services.Service{}, false, fmt.Errorf("cannot generate service: --auth session needs the auth module\nTry: add the auth module, or pass --auth none")
	}
	return svc, noOpenAPI, nil
}

func nextDevPort(list []services.Service) int {
	used := make(map[int]bool, len(list))
	for _, svc := range list {
		used[svc.DevPort] = true
	}
	for port := 8101; port <= 65535; port++ {
		if !used[port] && !slices.Contains(services.DefaultDevPorts, port) {
			return port
		}
	}
	return 0 // Validate reports that no valid port remains.
}

const (
	kindService = "service"
	kindPDF     = "pdf"
	// pdfMemory and pdfTmpSize are the deploy limits of a PDF service (ADR 0026 decision 4.10).
	pdfMemory  = "3g"
	pdfTmpSize = "256m"
)

// placeholders names files that keep a directory in the template trees. The
// generator never renders them.
var placeholders = map[string]bool{".gitkeep": true, ".keep": true}

type templateData struct {
	Name, App                                                  string
	Port                                                       int
	RustImage, DistrolessImage, PythonImage, UVImage, BunImage string
}

// renderTemplates renders the template trees in order. A file of a later tree
// replaces the file with the same output path of an earlier tree. The plan
// lists the files in the order of a walk of one tree, so a single tree gives
// the same plan as a plain walk.
func renderTemplates(trees []string, svc services.Service, data templateData) (vfs.Plan, error) {
	lang := strings.Join(trees, "+")
	files := map[string][]byte{}
	for _, tree := range trees {
		base := "templates/" + tree
		err := fs.WalkDir(templates, base, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || placeholders[entry.Name()] {
				return nil
			}
			rel := strings.TrimPrefix(name, base+"/")
			if svc.OpenAPI == "" && rel == "openapi.yaml" {
				return nil
			}
			content, err := templates.ReadFile(name)
			if err != nil {
				return err
			}
			if strings.HasSuffix(rel, ".tmpl") {
				tmpl, err := template.New(name).Option("missingkey=error").Parse(string(content))
				if err != nil {
					return err
				}
				var buf bytes.Buffer
				if err := tmpl.Execute(&buf, data); err != nil {
					return err
				}
				content = buf.Bytes()
				rel = strings.TrimSuffix(rel, ".tmpl")
			}
			files[rel] = content
			return nil
		})
		if err != nil {
			return vfs.Plan{}, fmt.Errorf("render %s service: %w\nTry: report this as a spinup bug", lang, err)
		}
	}
	paths := slices.SortedFunc(maps.Keys(files), walkOrder)
	var p vfs.Plan
	for _, rel := range paths {
		if err := p.Add(vfs.File{Path: path.Join(services.ContextDir(svc.Name), rel), Data: files[rel], Mode: 0o644, Class: string(manifest.Scaffold)}); err != nil {
			return vfs.Plan{}, fmt.Errorf("render %s service: %w\nTry: report this as a spinup bug", lang, err)
		}
	}
	return p, nil
}

// walkOrder compares slash-separated paths element by element, which is the
// order of fs.WalkDir.
func walkOrder(a, b string) int {
	return slices.Compare(strings.Split(a, "/"), strings.Split(b, "/"))
}

func appendTable(src []byte, svc services.Service) []byte {
	var buf bytes.Buffer
	buf.Write(src)
	if len(src) > 0 && src[len(src)-1] != '\n' {
		buf.WriteByte('\n')
	}
	if !bytes.HasSuffix(buf.Bytes(), []byte("\n\n")) {
		buf.WriteByte('\n')
	}
	fmt.Fprintf(&buf, "[[services]]\nname = %q\nport = %d\ndev_port = %d\nhealth = %q\n", svc.Name, svc.Port, svc.DevPort, svc.Health)
	if svc.Public != "" {
		fmt.Fprintf(&buf, "public = %q\n", svc.Public)
	}
	if svc.Auth != "" {
		fmt.Fprintf(&buf, "auth = %q\n", svc.Auth)
	}
	if svc.OpenAPI != "" {
		fmt.Fprintf(&buf, "openapi = %q\n", svc.OpenAPI)
	}
	if svc.Memory != "" {
		fmt.Fprintf(&buf, "memory = %q\n", svc.Memory)
	}
	if svc.TmpSize != "" {
		fmt.Fprintf(&buf, "tmp_size = %q\n", svc.TmpSize)
	}
	if len(svc.Healthcheck) > 0 {
		buf.WriteString("healthcheck = [")
		for i, arg := range svc.Healthcheck {
			if i > 0 {
				buf.WriteString(", ")
			}
			fmt.Fprintf(&buf, "%q", arg)
		}
		buf.WriteString("]\n")
	}
	return buf.Bytes()
}
