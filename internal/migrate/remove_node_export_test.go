package migrate

import "io"

// RemoveNodeWith builds the codemod 0007 with out as its output, so a test can read the lines.
func RemoveNodeWith(out io.Writer) Migration { return removeNode(out) }

// RemoveNodeReportWith builds the codemod 0008 with out as its output.
func RemoveNodeReportWith(out io.Writer) Migration { return removeNodeReport(out) }
