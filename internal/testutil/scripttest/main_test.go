package scripttest

import (
	"os"
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// TestMain puts the spies of testutil.WriteSpies (one for each Node tool) first on PATH. A test
// that calls a spy fails the package (ADR 0041 section 17.7). TestScripts also gives each script
// its own spies and checks them when the script ends.
func TestMain(m *testing.M) { os.Exit(testutil.NoNodeGuard(m)) }
