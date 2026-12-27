package unit_test

// 三个文件工具（glob / list_dir / grep_search）统一遵循**搜索起点那一层**
// `.gitignore` 的行为判据（共用实现在 src/tools/gitignore.go，其本身的语义判据在
// src/tools/gitignore_internal_test.go）。这里钉的是「工具侧真的按它过滤了」：
//   - 命中 .gitignore 的文件/目录在三个工具的结果里都不出现；
//   - 被忽略的目录不再被下钻；
//   - 只认搜索起点这一层（父目录/子目录的 .gitignore 都不认）；
//   - 既有硬编码忽略名单与 glob 的复合上限都没被破坏。

import (
	"context"
	"encoding/json"
	"fmt"
	"gTSP/src/tools"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// writeTree 按「斜杠相对路径 → 内容」写一棵测试目录树。
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
}

// gitignoreFixture 是一棵共用的小目录树：`.gitignore` 忽略 *.log 与 build/，
// 但用 `!keep.log` 重新包含 keep.log。
func gitignoreFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		".gitignore":         "*.log\nbuild/\n!keep.log\n",
		"keep.log":           "NEEDLE keep\n",
		"drop.log":           "NEEDLE drop\n",
		"docs/readme.md":     "NEEDLE docs\n",
		"src/main.go":        "NEEDLE main\n",
		"src/app.log":        "NEEDLE applog\n",
		"src/build/inner.go": "NEEDLE srcbuild\n",
		"build/out.go":       "NEEDLE build\n",
	})
	return dir
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// slashAll 把路径统一成 `/` 分隔。glob 返回的 matches 和 list_dir 的 items[].path
// 一样是**平台原生分隔符**（Windows 下是 `\`），断言前统一成 `/` 再比，
// 避免 `\` 与 `/` 的字面差异把功能判据变成平台判据。
func slashAll(in []string) []string {
	out := make([]string, len(in))
	for i, p := range in {
		out[i] = filepath.ToSlash(p)
	}
	return out
}

func callGlob(t *testing.T, dir, pattern string) tools.GlobResult {
	t.Helper()
	s := setupTestSession(dir)
	raw, _ := json.Marshal(tools.GlobParams{Pattern: pattern, Path: dir})
	res, err := tools.GlobHandler(context.Background(), s, raw)
	if err != nil {
		t.Fatalf("GlobHandler(%q) error: %v", pattern, err)
	}
	return res.(tools.GlobResult)
}

// glob 始终不返回 `.git` 目录及其下文件（与 list_dir / grep_search 的 `.git`
// 口径一致，不依赖 .gitignore）；且只加 `.git`，其它硬编码目录不扩到 glob。
func TestGlob_AlwaysSkipsGitDir(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		".git/config":          "x",
		".git/objects/ab/cdef": "x",
		".git/HEAD":            "ref: refs/heads/main\n",
		"src/main.go":          "package main\n",
		"docs/a.md":            "doc\n",
		"sub/.git/config":      "x",
		"sub/keep.txt":         "keep\n",
	})

	t.Run("无 .gitignore 时也不返回 .git 及其下文件（含嵌套 .git）", func(t *testing.T) {
		got := sortedCopy(slashAll(callGlob(t, dir, "**/*").Matches))
		want := sortedCopy([]string{"docs/a.md", "src/main.go", "sub/keep.txt"})
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
		for _, m := range got {
			if strings.Contains(filepath.ToSlash(m), ".git/") {
				t.Errorf("path under .git must not be returned: %q", m)
			}
		}
	})

	t.Run("pattern 指名 .git 也不返回", func(t *testing.T) {
		for _, pattern := range []string{".git/*", ".git/**", ".git/**/*", ".git/config", "**/.git/**/*", "sub/.git/*"} {
			if got := callGlob(t, dir, pattern).Matches; len(got) != 0 {
				t.Errorf("pattern %q: expected no matches under .git, got %v", pattern, got)
			}
		}
	})

	t.Run("搜索起点是 .git 或其子目录：直接空结果", func(t *testing.T) {
		for _, p := range []string{filepath.Join(dir, ".git"), filepath.Join(dir, ".git", "objects")} {
			if got := callGlob(t, p, "**/*").Matches; len(got) != 0 {
				t.Errorf("path %q: expected no matches, got %v", p, got)
			}
		}
	})

	t.Run("与顶层 .gitignore 叠加：.git 仍始终跳过", func(t *testing.T) {
		dir3 := t.TempDir()
		writeTree(t, dir3, map[string]string{
			".gitignore":  "*.log\n",
			".git/config": "x",
			"app.log":     "x",
			"main.go":     "x",
		})
		got := sortedCopy(callGlob(t, dir3, "**/*").Matches)
		want := sortedCopy([]string{".gitignore", "main.go"})
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("只加 .git：node_modules / dist / build 仍返回", func(t *testing.T) {
		dir2 := t.TempDir()
		writeTree(t, dir2, map[string]string{
			".git/config":               "x",
			"node_modules/pkg/index.js": "x",
			"dist/out.js":               "x",
			"build/b.js":                "x",
			"main.go":                   "x",
		})
		got := sortedCopy(slashAll(callGlob(t, dir2, "**/*").Matches))
		want := sortedCopy([]string{"build/b.js", "dist/out.js", "main.go", "node_modules/pkg/index.js"})
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v (only .git may be hard-coded skipped in glob)", got, want)
		}
	})
}

func TestGlob_TopLevelGitignore(t *testing.T) {
	dir := gitignoreFixture(t)

	t.Run("忽略的文件不出现在结果里（含取反重新包含）", func(t *testing.T) {
		got := sortedCopy(callGlob(t, dir, "*.log").Matches)
		want := []string{"keep.log"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("被忽略目录下的文件不返回", func(t *testing.T) {
		got := callGlob(t, dir, "**/*").Matches
		want := sortedCopy([]string{".gitignore", "keep.log", "docs/readme.md", "src/main.go"})
		gotSorted := sortedCopy(slashAll(got))
		if !reflect.DeepEqual(gotSorted, want) {
			t.Errorf("got %v, want %v", gotSorted, want)
		}
		for _, m := range got {
			switch filepath.ToSlash(m) {
			case "build/out.go", "src/build/inner.go", "src/app.log", "drop.log":
				t.Errorf("ignored path %q must not be returned", m)
			}
		}
	})

	t.Run("pattern 的字面量前缀落在被忽略目录里也不返回", func(t *testing.T) {
		for _, pattern := range []string{"build/*.go", "build/**/*", "src/build/*.go"} {
			got := callGlob(t, dir, pattern).Matches
			if len(got) != 0 {
				t.Errorf("pattern %q: expected no matches under ignored dir, got %v", pattern, got)
			}
		}
	})

	t.Run("不含通配符的精确路径也受 .gitignore 约束", func(t *testing.T) {
		for _, pattern := range []string{"drop.log", "src/app.log", "build/out.go"} {
			got := callGlob(t, dir, pattern).Matches
			if len(got) != 0 {
				t.Errorf("pattern %q: expected no matches, got %v", pattern, got)
			}
		}
		if got := callGlob(t, dir, "keep.log").Matches; len(got) != 1 || got[0] != "keep.log" {
			t.Errorf("keep.log must still be returned, got %v", got)
		}
	})

	t.Run("只认搜索起点这一层：父目录的 .gitignore 不生效", func(t *testing.T) {
		srcDir := filepath.Join(dir, "src")
		res := callGlob(t, srcDir, "*.log")
		if len(res.Matches) != 1 || res.Matches[0] != "app.log" {
			t.Fatalf("expected [app.log] when searching from src (root .gitignore not applied), got %v", res.Matches)
		}
	})

	t.Run("搜索起点自己的 .gitignore 生效", func(t *testing.T) {
		srcDir := filepath.Join(dir, "src")
		writeTree(t, srcDir, map[string]string{".gitignore": "*.log\n"})
		res := callGlob(t, srcDir, "*.log")
		if len(res.Matches) != 0 {
			t.Fatalf("expected no matches with src/.gitignore ignoring *.log, got %v", res.Matches)
		}
	})
}

func TestGlob_GitignoreKeepsOutputCaps(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-time.Hour)
	// 260 个文件，其中 f250..f259 被 .gitignore 忽略 → 剩 250 条可返回，必须仍被截到 200。
	for i := 0; i < 260; i++ {
		p := filepath.Join(dir, fmt.Sprintf("f%03d.txt", i))
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		mt := base.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
	}
	writeTree(t, dir, map[string]string{".gitignore": "f25*.txt\n"})

	got := callGlob(t, dir, "*.txt")
	if !got.Truncated {
		t.Fatalf("expected truncated=true (250 non-ignored matches), got false (matches=%d)", len(got.Matches))
	}
	if len(got.Matches) != 200 {
		t.Fatalf("expected 200 matches, got %d", len(got.Matches))
	}
	has := map[string]bool{}
	for _, m := range got.Matches {
		has[filepath.ToSlash(m)] = true
	}
	if has["f250.txt"] || has["f259.txt"] {
		t.Errorf("ignored files must not appear in capped result")
	}
	if !has["f249.txt"] {
		t.Errorf("newest non-ignored file f249.txt missing from result")
	}
	encoded, _ := json.Marshal(got)
	if len(encoded) >= 5000 {
		t.Errorf("serialized result is %d bytes, want < 5000", len(encoded))
	}
}

func TestListDir_TopLevelGitignore(t *testing.T) {
	dir := gitignoreFixture(t)
	// 再加一个硬编码忽略名单里的目录，验证既有 Hidden 行为没被破坏。
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}

	run := func(t *testing.T, params tools.ListDirParams) tools.ListDirResult {
		t.Helper()
		s := setupTestSession(dir)
		raw, _ := json.Marshal(params)
		res, err := tools.ListDirHandler(context.Background(), s, raw)
		if err != nil {
			t.Fatalf("ListDirHandler error: %v", err)
		}
		return res.(tools.ListDirResult)
	}

	t.Run("顶层列表不出现被忽略的文件与目录", func(t *testing.T) {
		res := run(t, tools.ListDirParams{Path: dir})
		got := make([]string, 0, len(res.Items))
		hiddenGit := false
		for _, it := range res.Items {
			got = append(got, filepath.ToSlash(it.Path))
			if filepath.ToSlash(it.Path) == ".git" {
				hiddenGit = it.Hidden
			}
		}
		want := sortedCopy([]string{".git", ".gitignore", "docs", "keep.log", "src"})
		if !reflect.DeepEqual(sortedCopy(got), want) {
			t.Errorf("got %v, want %v", sortedCopy(got), want)
		}
		if !hiddenGit {
			t.Errorf("hard-coded ignore dir .git should still be listed as hidden")
		}
	})

	t.Run("递归时不出现被忽略目录下的内容（不下钻）", func(t *testing.T) {
		res := run(t, tools.ListDirParams{Path: dir, Recursive: true, Depth: 2})
		got := make([]string, 0, len(res.Items))
		for _, it := range res.Items {
			got = append(got, filepath.ToSlash(it.Path))
		}
		want := sortedCopy([]string{
			".git", ".gitignore", "docs", "docs/readme.md", "keep.log", "src", "src/main.go",
		})
		if !reflect.DeepEqual(sortedCopy(got), want) {
			t.Errorf("got %v, want %v", sortedCopy(got), want)
		}
	})

	t.Run("只认 dir_path 这一层", func(t *testing.T) {
		srcDir := filepath.Join(dir, "src")
		res := run(t, tools.ListDirParams{Path: srcDir})
		got := make([]string, 0, len(res.Items))
		for _, it := range res.Items {
			got = append(got, filepath.ToSlash(it.Path))
		}
		want := sortedCopy([]string{"app.log", "build", "main.go"})
		if !reflect.DeepEqual(sortedCopy(got), want) {
			t.Errorf("root .gitignore must not apply when dir_path is %s: got %v, want %v", srcDir, sortedCopy(got), want)
		}
	})
}

func TestGrepSearch_TopLevelGitignore(t *testing.T) {
	dir := gitignoreFixture(t)
	// 硬编码名单里的目录仍然跳过。
	writeTree(t, dir, map[string]string{"node_modules/pkg/index.js": "NEEDLE nm\n"})

	run := func(t *testing.T, p tools.GrepSearchParams) []string {
		t.Helper()
		s := setupTestSession(dir)
		p.Pattern = "NEEDLE"
		p.FixedStrings = true
		if p.Path == "" {
			p.Path = dir
		}
		raw, _ := json.Marshal(p)
		res, err := tools.GrepSearchHandler(context.Background(), s, raw)
		if err != nil {
			t.Fatalf("GrepSearchHandler error: %v", err)
		}
		out := res.(tools.GrepSearchResult)
		got := make([]string, 0, len(out.Matches))
		for _, m := range out.Matches {
			got = append(got, filepath.ToSlash(m.FilePath))
		}
		sort.Strings(got)
		return got
	}

	t.Run("被忽略的文件与目录下的内容都搜不到", func(t *testing.T) {
		got := run(t, tools.GrepSearchParams{})
		want := []string{"docs/readme.md", "keep.log", "src/main.go"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("只认 path 这一层：从 src 搜时根目录 .gitignore 不生效", func(t *testing.T) {
		// src/app.log 被根 .gitignore 忽略，但这里搜索起点是 src，所以能搜到；
		// src/build 不出现是硬编码 defaultSkipDirs 的效果（与 .gitignore 无关）。
		got := run(t, tools.GrepSearchParams{Path: filepath.Join(dir, "src")})
		want := []string{"app.log", "main.go"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})
}
