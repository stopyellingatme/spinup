package tenancy

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/gen/registry"
	"github.com/stopyellingatme/spinup/internal/manifest"
	resources "github.com/stopyellingatme/spinup/internal/tenancy"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

func init() {
	registry.Register(gen.Generator{Name: "tenancy", Short: "Propose the tenant scope of each app table", Example: `  # Complete the resource list from the app migrations
  spinup g tenancy`, Run: Plan})
}

// Plan returns the resource list without writing it. Existing entries keep their bytes.
func Plan(_ context.Context, in gen.Input) (*gen.Output, error) {
	if len(in.Args) != 0 {
		return nil, fmt.Errorf("cannot write the resource list: expected no positional arguments\nTry: spinup g tenancy")
	}
	if in.Lock == nil || !slices.Contains(in.Lock.Packs, "auth") {
		return nil, fmt.Errorf("cannot write the resource list: the app has no auth module\nTry: spinup module add auth")
	}
	list, found, err := resources.Read(in.Root)
	if err != nil {
		return nil, err
	}
	proposed, err := resources.Propose(in.Root, in.Lock)
	if err != nil {
		return nil, err
	}
	out := &gen.Output{}
	var data []byte
	added := false
	if !found {
		data = proposed.Marshal()
	} else {
		data, err = os.ReadFile(filepath.Join(in.Root, resources.ListPath))
		if err != nil {
			return nil, fmt.Errorf("cannot read %s: %w\nTry: check the file permissions", resources.ListPath, err)
		}
		additions := resources.List{Schema: 1}
		for _, table := range proposed.Tables {
			if _, exists := list.Find(table.Name); !exists {
				additions.Tables = append(additions.Tables, table)
			}
		}
		if len(additions.Tables) > 0 {
			added = true
			text := string(additions.Marshal())
			if len(data) > 0 && data[len(data)-1] != '\n' {
				data = append(data, '\n')
			}
			_, entries, _ := strings.Cut(text, "\n[[tables]]")
			data = append(data, "\n[[tables]]"+entries...)
		}
		out.Edits = []string{resources.ListPath}
	}
	out.Plan = vfs.Plan{Files: []vfs.File{{Path: resources.ListPath, Data: data, Class: string(manifest.Seed)}}}
	if !found || added || !list.Confirmed {
		out.Next = []string{"check the scope of each table in spinup.resources.toml", "set confirmed = true and commit the file"}
	}
	return out, nil
}
