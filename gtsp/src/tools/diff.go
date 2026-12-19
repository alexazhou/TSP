package tools

import (
	"path/filepath"
	"strings"

	"github.com/pmezard/go-difflib/difflib"
)

const (
	defaultDiffContext = 3
	maxDiffBytes       = 64 * 1024
)

// splitDiffLines splits text into '\n'-terminated lines for difflib,
// stripping a leading UTF-8 BOM and any '\r' before '\n'.
func splitDiffLines(s string) []string {
	s = strings.TrimPrefix(s, "\ufeff")
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := difflib.SplitLines(s)
	// Ensure the final line ends with '\n' so difflib produces clean unified diff lines.
	if len(lines) > 0 && !strings.HasSuffix(lines[len(lines)-1], "\n") {
		lines[len(lines)-1] += "\n"
	}
	return lines
}

// buildUnifiedDiff generates a standard unified diff between before and after using go-difflib.
// Returns the diff string and whether it was truncated to maxDiffBytes.
func buildUnifiedDiff(filePath, before, after string) (string, bool) {
	slashPath := filepath.ToSlash(filePath)
	diffText, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        splitDiffLines(before),
		B:        splitDiffLines(after),
		FromFile: "a/" + slashPath,
		ToFile:   "b/" + slashPath,
		Context:  defaultDiffContext,
	})
	if err != nil || diffText == "" {
		return "", false
	}

	if len(diffText) <= maxDiffBytes {
		return diffText, false
	}

	// Truncate cleanly at a line boundary within maxDiffBytes.
	cut := strings.LastIndexByte(diffText[:maxDiffBytes], '\n')
	if cut <= 0 {
		return diffText[:maxDiffBytes], true
	}
	return diffText[:cut+1], true
}
