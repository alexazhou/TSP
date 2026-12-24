package unit_test

import (
	"context"
	"encoding/json"
	"gTSP/src/tools"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestGlobHandler_DoubleStar(t *testing.T) {
	// Create a temporary directory structure
	tmpDir := t.TempDir()

	// Create files
	files := []string{
		"codex.md",
		"dir1/codex.md",
		"dir1/dir2/codex.md",
		"other.md",
		"dir1/other.md",
	}

	for _, f := range files {
		path := filepath.Join(tmpDir, f)
		err := os.MkdirAll(filepath.Dir(path), 0755)
		if err != nil {
			t.Fatalf("failed to create dir: %v", err)
		}
		err = os.WriteFile(path, []byte("test"), 0644)
		if err != nil {
			t.Fatalf("failed to create file: %v", err)
		}
	}

	tests := []struct {
		name          string
		pattern       string
		caseSensitive bool
		expected      []string
	}{
		{
			name:          "match **/codex.md (case-insensitive)",
			pattern:       "**/codex.md",
			caseSensitive: false,
			expected: []string{
				"codex.md",
				filepath.Join("dir1", "codex.md"),
				filepath.Join("dir1", "dir2", "codex.md"),
			},
		},
		{
			name:          "match **/codex.md (case-sensitive)",
			pattern:       "**/codex.md",
			caseSensitive: true,
			expected: []string{
				"codex.md",
				filepath.Join("dir1", "codex.md"),
				filepath.Join("dir1", "dir2", "codex.md"),
			},
		},
	}

	session := setupTestSession(tmpDir)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params := tools.GlobParams{
				Pattern:       tt.pattern,
				Path:          tmpDir,
				CaseSensitive: tt.caseSensitive,
			}
			paramBytes, _ := json.Marshal(params)

			res, err := tools.GlobHandler(context.Background(), session, paramBytes)
			if err != nil {
				t.Fatalf("GlobHandler error: %v", err)
			}

			globRes, ok := res.(tools.GlobResult)
			if !ok {
				t.Fatalf("expected GlobResult, got %T", res)
			}

			// 返回的必须全是相对 `path` 的路径：不能有绝对路径，也不能带 "./" 前缀。
			for _, m := range globRes.Matches {
				if filepath.IsAbs(m) {
					t.Errorf("expected path relative to %q, got absolute path %q", tmpDir, m)
				}
				if strings.HasPrefix(m, "."+string(filepath.Separator)) {
					t.Errorf("expected clean relative path, got %q", m)
				}
				// 相对路径能落到真实文件上（换算没把目录层级弄丢）
				if _, statErr := os.Stat(filepath.Join(tmpDir, m)); statErr != nil {
					t.Errorf("relative match %q does not resolve under %q: %v", m, tmpDir, statErr)
				}
			}

			// Sort both slices to compare easily
			var actual []string = globRes.Matches
			sort.Strings(actual)
			sort.Strings(tt.expected)

			if len(actual) != len(tt.expected) {
				t.Errorf("expected %d matches, got %d: %v", len(tt.expected), len(actual), actual)
				return
			}

			for i := range actual {
				if actual[i] != tt.expected[i] {
					t.Errorf("at index %d: expected %s, got %s", i, tt.expected[i], actual[i])
				}
			}
		})
	}
}

// TestGlobHandler_RelativeToPathArgument 钉死「结果相对 `path` 参数」这条口径：
// 同一个文件，从不同 `path` 进去必须得到不同的相对形式；`path` 省略时相对工作目录。
func TestGlobHandler_RelativeToPathArgument(t *testing.T) {
	tmpDir := t.TempDir()
	sub := filepath.Join(tmpDir, "sub")

	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatalf("failed to create dir: %v", err)
	}
	for _, f := range []string{filepath.Join(tmpDir, "root.go"), filepath.Join(sub, "a.go")} {
		if err := os.WriteFile(f, []byte("package x"), 0644); err != nil {
			t.Fatalf("failed to create file: %v", err)
		}
	}

	session := setupTestSession(tmpDir)

	call := func(t *testing.T, params tools.GlobParams) []string {
		t.Helper()
		raw, _ := json.Marshal(params)
		res, err := tools.GlobHandler(context.Background(), session, raw)
		if err != nil {
			t.Fatalf("GlobHandler error: %v", err)
		}
		return res.(tools.GlobResult).Matches
	}

	t.Run("path 是子目录时相对子目录", func(t *testing.T) {
		matches := call(t, tools.GlobParams{Pattern: "*.go", Path: sub})
		if len(matches) != 1 || matches[0] != "a.go" {
			t.Fatalf("expected [a.go] (relative to %q), got %v", sub, matches)
		}
	})

	t.Run("同名模式从根目录进去带子目录前缀", func(t *testing.T) {
		matches := call(t, tools.GlobParams{Pattern: "**/*.go", Path: tmpDir})
		want := map[string]bool{
			"root.go":                    true,
			filepath.Join("sub", "a.go"): true,
		}
		if len(matches) != len(want) {
			t.Fatalf("expected %d matches, got %v", len(want), matches)
		}
		for _, m := range matches {
			if !want[m] {
				t.Errorf("unexpected match %q (want keys of %v)", m, want)
			}
			if filepath.IsAbs(m) {
				t.Errorf("expected relative path, got absolute %q", m)
			}
		}
	})

	t.Run("模式越出 path 时给出带 .. 的相对路径", func(t *testing.T) {
		matches := call(t, tools.GlobParams{Pattern: "../*.go", Path: sub})
		if len(matches) != 1 {
			t.Fatalf("expected 1 match, got %v", matches)
		}
		if filepath.IsAbs(matches[0]) {
			t.Fatalf("expected relative match, got absolute %q", matches[0])
		}
		resolved, err := filepath.Abs(filepath.Join(sub, matches[0]))
		if err != nil {
			t.Fatalf("resolve match failed: %v", err)
		}
		if wantAbs, _ := filepath.Abs(filepath.Join(tmpDir, "root.go")); resolved != wantAbs {
			t.Errorf("relative match %q resolves to %q, want %q", matches[0], resolved, wantAbs)
		}
	})

	t.Run("path 省略时相对工作目录", func(t *testing.T) {
		chdirTemp(t, tmpDir)
		matches := call(t, tools.GlobParams{Pattern: "*.go"})
		if len(matches) != 1 || matches[0] != "root.go" {
			t.Fatalf("expected [root.go] relative to cwd, got %v", matches)
		}
	})
}
