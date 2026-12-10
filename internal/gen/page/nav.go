package page

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/spf13/pflag"
	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/gen/registry"
	"github.com/stopyellingatme/spinup/internal/gen/resource"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

func init() {
	registry.Register(gen.Generator{
		Name:    "nav",
		Short:   "Rebuild sidebar navigation from resource pages and markers",
		Example: "  spinup g nav\n  spinup g nav --dry-run",
		Run:     planNav,
	})
}

func planNav(_ context.Context, in gen.Input) (*gen.Output, error) {
	if len(in.Args) != 0 {
		return nil, fmt.Errorf("cannot rebuild navigation because this generator accepts no arguments\nTry: spinup g nav")
	}
	if in.Lock == nil || !slices.Contains(in.Lock.Packs, "web") {
		return nil, fmt.Errorf("the app has no web pack, so it has no web/src/routes\nTry: generate pages in an app made without --api-only")
	}
	p, err := resource.PlanNav(in.Root, vfs.Plan{}, nil)
	if err != nil {
		return nil, err
	}
	return &gen.Output{Plan: p}, nil
}

func pageNavMarker(flags *pflag.FlagSet) (string, error) {
	if flags == nil {
		return "", nil
	}
	nav, _ := flags.GetBool("nav")
	labelSet, orderSet := flags.Changed("nav-label"), flags.Changed("nav-order")
	if !nav {
		if labelSet || orderSet {
			return "", fmt.Errorf("cannot add navigation options because --nav is missing\nTry: add --nav")
		}
		return "", nil
	}
	marker := "<!-- spinup:nav"
	if labelSet {
		label, _ := flags.GetString("nav-label")
		if utf8.RuneCountInString(label) < 1 || utf8.RuneCountInString(label) > 40 || strings.ContainsAny(label, "'\"\\<>\r\n") {
			return "", fmt.Errorf("cannot add navigation because the label needs 1 to 40 characters without quotes, backslashes, angle brackets, or line breaks\nTry: use --nav-label \"Call log\"")
		}
		marker += " label=\"" + label + "\""
	}
	if orderSet {
		order, _ := flags.GetInt("nav-order")
		if order < 0 || order > 9999 {
			return "", fmt.Errorf("cannot add navigation because the order is outside 0 to 9999\nTry: use --nav-order 20")
		}
		marker += fmt.Sprintf(" order=%d", order)
	}
	return marker + " -->\n", nil
}
