//go:build !windows

package scripttest

import (
	"os"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// TestNoNodeScript runs testdata/nonode.txtar. It proves the commands bunwarm, nonode, and
// nonode-check, and the condition [bun] (ADR 0039 section 12.11.2).
func TestNoNodeScript(t *testing.T) {
	bun := findScriptBun(t)
	testscript.Run(t, testscript.Params{
		Dir: "testdata",
		Condition: func(cond string) (bool, error) {
			if cond == "bun" {
				return bunCondition(bun)
			}
			return false, nil
		},
		Cmds: bunCmds(bun),
		Setup: func(env *testscript.Env) error {
			env.Values[noNodeKey{}] = &noNodeState{}
			spyBin, err := scriptSpies(env)
			if err != nil {
				return err
			}
			env.Setenv("PATH", spyBin+string(os.PathListSeparator)+os.Getenv("PATH"))
			env.Setenv("SPINUP_REPO", testutil.RepoRoot(t))
			env.Setenv("HOME", env.WorkDir)
			return nil
		},
	})
}
