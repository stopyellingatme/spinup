package resource

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/stopyellingatme/spinup/internal/gen"
	livegen "github.com/stopyellingatme/spinup/internal/gen/live"
	"github.com/stopyellingatme/spinup/internal/gen/registry"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

func init() {
	registry.Register(gen.Generator{Name: "live", Short: "Add a live feed to an existing resource", Usage: "<resource>", Example: "  # Add a live feed for notes\n  spinup g live note", Run: runLive})
}

// ExistingSpec reads the table and handler guard without requiring audit.
// Fields is empty. The resource must have a handler file.
func ExistingSpec(root, target string) (Spec, error) {
	name, def, found, err := existingTable(root, target)
	if err != nil {
		return Spec{}, err
	}
	missing := fmt.Errorf("cannot generate a live feed for %s because no resource handler exists\nTry: %s", target, "spinup g resource "+target+" <field:type>...")
	if !found {
		return Spec{}, missing
	}
	source, err := os.ReadFile(filepath.Join(root, handlersPath(name)))
	if errors.Is(err, os.ErrNotExist) {
		return Spec{}, missing
	}
	if err != nil {
		return Spec{}, fmt.Errorf("cannot read resource handler: %w\nTry: check the file permissions", err)
	}
	if _, valid := tableOwner(def); !valid {
		return Spec{}, fmt.Errorf("cannot generate a live feed for %s because user_id is not an integer owner column\nTry: use an integer owner column", target)
	}
	// A table with the column tenant_id has a feed for each tenant (ADR
	// 0043 sections 5.10 and 11.1).
	owned := def.hasColumn("tenant_id")
	spec := Spec{Root: root, Name: name, Owned: owned, Shared: !owned}
	cfg, err := loadResourceConfig(root)
	if err != nil {
		return Spec{}, err
	}
	spec.Roles, err = getHistoryRoles(source, spec, cfg)
	if err != nil {
		return Spec{}, err
	}
	return spec, nil
}

// PlanLiveDestroy adds a rebuilt feeds_gen.go to plan when plan deletes a live
// feed file, so the registrations no longer call the removed function.
// spinup destroy resource calls it after it plans the deletions. A plan with
// no feed deletion, or a project with no feeds_gen.go, comes back unchanged.
func PlanLiveDestroy(root string, plan vfs.Plan) (vfs.Plan, error) {
	removes := false
	for _, file := range plan.Files {
		if file.Delete && filepath.ToSlash(filepath.Dir(file.Path)) == livegen.Dir && file.Path != livegen.GeneratedPath {
			removes = true
		}
	}
	if !removes {
		return plan, nil
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(livegen.GeneratedPath))); errors.Is(err, os.ErrNotExist) {
		return plan, nil
	} else if err != nil {
		return vfs.Plan{}, fmt.Errorf("cannot inspect %s: %w\nTry: check the file permissions", livegen.GeneratedPath, err)
	}
	if _, ok := plan.Get(livegen.GeneratedPath); ok {
		return vfs.Plan{}, fmt.Errorf("rebuild live feeds: %s is already planned\nTry: report this generator bug", livegen.GeneratedPath)
	}
	generated, err := livegen.RenderGenerated(root, plan.Files)
	if err != nil {
		return vfs.Plan{}, err
	}
	if err := plan.Add(generated); err != nil {
		return vfs.Plan{}, err
	}
	return plan.Sorted(), nil
}

func addLive(spec Spec, in gen.Input, out *gen.Output) (*gen.Output, error) {
	if err := livegen.RequirePack(in.Lock); err != nil {
		return nil, err
	}
	path := livegen.FeedPath(spec.Name)
	if _, err := os.Stat(filepath.Join(spec.Root, path)); err == nil && !Bool(in.Flags, "force") {
		return nil, fmt.Errorf("cannot generate a live feed because %s already exists\nTry: pass --force to replace the file", path)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("cannot inspect %s: %w\nTry: check the file permissions", path, err)
	}
	module, err := apiModule(spec.Root)
	if err != nil {
		return nil, err
	}
	data, err := feedSource(module, spec)
	if err != nil {
		return nil, err
	}
	file := vfs.File{Path: path, Data: data, Class: string(manifest.Scaffold)}
	generated, err := livegen.RenderGenerated(spec.Root, []vfs.File{file})
	if err != nil {
		return nil, err
	}
	out.Plan, err = out.Plan.Merge(vfs.Plan{Files: []vfs.File{file, generated}})
	if err != nil {
		return nil, fmt.Errorf("cannot plan live feeds: %w\nTry: report this generator bug", err)
	}
	out.Edits = append(out.Edits, livegen.GeneratedPath)
	return out, nil
}

func runLive(_ context.Context, in gen.Input) (*gen.Output, error) {
	if len(in.Args) != 1 {
		return nil, fmt.Errorf("cannot generate a live feed because one resource name is required\nTry: spinup g live <resource>")
	}
	if err := livegen.RequirePack(in.Lock); err != nil {
		return nil, err
	}
	spec, err := ExistingSpec(in.Root, in.Args[0])
	if err != nil {
		return nil, err
	}
	// Inspect the existing handler to choose the transaction wrapper it uses.
	handler, err := os.ReadFile(filepath.Join(in.Root, handlersPath(spec.Name)))
	if err != nil {
		return nil, fmt.Errorf("cannot read resource handler: %w\nTry: check the file permissions", err)
	}
	spec.Audit.On = strings.Contains(string(handler), "audit.InTx(")
	next := []string{"if the live module is new: spinup db migrate up"}
	for _, op := range []string{"Create", "Update", "Delete"} {
		change := "live.Upsert(strconv.FormatInt(row.ID, 10), item)"
		if op == "Delete" {
			change = "live.Delete(strconv.FormatInt(req.Id, 10))"
		}
		publish := "return live.Publish(ctx, tx, " + liveKey(spec) + ", " + change + ")"
		if op == "Delete" {
			publish = "if deleted > 0 { " + publish + " }; return nil"
		}
		// The comments identify where the app's existing query and conversion belong.
		code := "// " + op + spec.Name.Pascal() + "\nerr = " + liveTx(spec) + "(ctx, s.DB, func(tx pgx.Tx) error {\n\t// Run the " + strings.ToLower(op) + " query with s.Queries.WithTx(tx). Return any query error.\n"
		if op != "Delete" {
			code += "\t// Convert row to item here. Return any conversion error.\n"
		}
		next = append(next, code+"\t"+publish+"\n})")
	}
	page := filepath.Join(spec.Root, pagesDir(spec.Name), "+page.svelte")
	if _, err := os.Stat(page); err == nil {
		next = append(next, liveRefreshAdvice(spec))
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("cannot inspect list page: %w\nTry: check the file permissions", err)
	}
	return addLive(spec, in, &gen.Output{Next: next, PostSteps: []gen.PostStep{gen.PostGofmt}})
}

// liveRefreshAdvice returns code that refreshes the resource loads after a patch.
func liveRefreshAdvice(spec Spec) string {
	return "import { liveRefresh } from '#lib/live.svelte.js';\nimport { RESOURCE_DEP } from './form';\nliveRefresh('" + spec.Name.PluralSnake() + "', { invalidate: RESOURCE_DEP });"
}

// feedSource renders the live feed file of spec. The feed of a tenant
// resource has one key for each tenant, and a request with no active tenant
// has no feed (ADR 0043 section 11.1). FeedSource of internal/gen/live
// writes the key of one user today, so the tenant form replaces it. Each
// replacement does nothing when FeedSource already writes the tenant form.
func feedSource(module string, spec Spec) ([]byte, error) {
	data, err := livegen.FeedSource(livegen.FeedSpec{Module: module, Name: spec.Name, Owned: spec.Owned, Shared: spec.Shared, Roles: spec.Roles})
	if err != nil || !spec.Owned {
		return data, err
	}
	source := strings.Replace(string(data), "if !ok {\n\t\t\treturn \"\", kitlive.ErrUnauthorized", "if !ok || user.TenantID == 0 {\n\t\t\treturn \"\", kitlive.ErrUnauthorized", 1)
	feed := spec.Name.PluralCamel() + "Feed"
	source = strings.Replace(source, "kitlive.OwnedKey("+feed+", user.ID)", "kitlive.TenantKey("+feed+", user.TenantID)", 1)
	return []byte(source), nil
}

func liveKey(spec Spec) string {
	if spec.Owned {
		return fmt.Sprintf("live.TenantKey(%q, user.TenantID)", spec.Name.PluralSnake())
	}
	return fmt.Sprintf("live.SharedKey(%q)", spec.Name.PluralSnake())
}

func liveTx(spec Spec) string {
	if spec.Audit.On {
		return "audit.InTx"
	}
	return "db.InTx"
}

// liveUpsert converts the row before commit and publishes the returned item.
func (rc resourceCode) liveUpsert(g *goFile, withErr bool) {
	g.p("if err != nil {return err}")
	if withErr {
		g.p("item, err = %sFromStore(row)", rc.conv)
		g.p("if err != nil {return err}")
	} else {
		g.p("item = %sFromStore(row)", rc.conv)
	}
	g.p("return live.Publish(ctx, tx, %s, live.Upsert(strconv.FormatInt(row.ID, 10), item))", liveKey(rc.spec))
}
