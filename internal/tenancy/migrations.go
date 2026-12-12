package tenancy

import (
	"path/filepath"
	"strconv"
	"strings"
)

// CompareMigrationNames orders migration names or paths by their numeric prefix.
// Unnumbered files follow numbered files. Equal numbers and unnumbered files use text order.
func CompareMigrationNames(a, b string) int {
	number := func(path string) (uint64, error) {
		prefix, _, _ := strings.Cut(filepath.Base(path), "_")
		return strconv.ParseUint(strings.TrimSuffix(prefix, ".sql"), 10, 64)
	}
	x, xerr := number(a)
	y, yerr := number(b)
	switch {
	case xerr == nil && yerr != nil:
		return -1
	case xerr != nil && yerr == nil:
		return 1
	case xerr == nil && yerr == nil && x < y:
		return -1
	case xerr == nil && yerr == nil && x > y:
		return 1
	default:
		return strings.Compare(a, b)
	}
}
