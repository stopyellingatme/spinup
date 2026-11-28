// Package repocheck holds tests that read the files of the repository itself.
//
// The exit rule of ADR 0041 (sections 1.3 and 1.4) lives here. TestNoNodeWords fails when a
// tracked file names Node, npm, npx, corepack, or pnpm outside the allow table in rows_test.go.
// TestNoRemovedWebTerms fails when a tracked file names a removed web term outside the files of
// the history, the guide, and the code that forbids the old stack.
package repocheck
