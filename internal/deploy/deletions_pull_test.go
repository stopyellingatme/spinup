package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestDeletionsPullWarning(t *testing.T) {
	t.Parallel()
	x := newFx(t, "")
	x.d.PostRelease = func() []Hook {
		return []Hook{{Name: "backup-deletions", Run: func(context.Context, *HookContext) error {
			return errors.New("pull delete list: fake read failed\nTry: run spinup backup deletions pull --env staging")
		}}}
	}
	f := &flow{d: x.d, l: &local{}, out: &x.out, errOut: &x.errOut}
	if _, err := f.post(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(x.errOut.String(), "Warning:") || !strings.Contains(x.errOut.String(), "Try: run spinup backup deletions pull") {
		t.Fatalf("warning = %s", x.errOut.String())
	}
}

func TestDeletionsPullAfterFailedHook(t *testing.T) {
	t.Parallel()
	x := newFx(t, "")
	pulled := false
	x.d.PostRelease = func() []Hook {
		return []Hook{
			{Name: "annotation", Run: func(context.Context, *HookContext) error { return errors.New("fake hook failed\nTry: retry the hook") }},
			{Name: "backup-deletions", Run: func(context.Context, *HookContext) error { pulled = true; return nil }},
		}
	}
	f := &flow{d: x.d, l: &local{}, out: &x.out, errOut: &x.errOut}
	if _, err := f.post(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !pulled {
		t.Fatal("another warning prevented the delete list pull")
	}
}
