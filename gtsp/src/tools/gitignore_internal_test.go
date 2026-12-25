package tools

// 顶层 `.gitignore` 共用实现（gitignore.go）的判据：三个工具（glob / list_dir /
// grep_search）都只调 gitignoreRules.Ignored 这一处判定，所以语义在这里钉死：
// 注释、空行、目录规则（结尾 `/`）、`*` / `**`、`!` 取反、锚定、最后命中者胜、
// 父目录被忽略不可用 `!` 重新包含。

import (
	"os"
	"path/filepath"
	"testing"
)

func parseRules(content string) *gitignoreRules {
	r := &gitignoreRules{}
	r.parse(content)
	return r
}

func TestGitignoreRules_Ignored(t *testing.T) {
	cases := []struct {
		name    string
		content string
		rel     string
		isDir   bool
		want    bool
	}{
		{"空规则不忽略", "", "a.txt", false, false},
		{"注释与空行被忽略", "# *.log\n\n", "x.log", false, false},
		{"名字规则匹配顶层同名文件", "*.log\n", "x.log", false, true},
		{"名字规则匹配任意层同名文件", "*.log\n", "a/b/x.log", false, true},
		{"名字规则不匹配其它扩展名", "*.log\n", "a/b/x.log.txt", false, false},
		{"目录规则不匹配同名文件", "build/\n", "build", false, false},
		{"目录规则命中目录", "build/\n", "build", true, true},
		{"目录被忽略则其下文件也被忽略", "build/\n", "build/a.txt", false, true},
		{"目录规则在任意层生效", "build/\n", "sub/build", true, true},
		{"前导斜杠命中顶层", "/root.txt\n", "root.txt", false, true},
		{"前导斜杠锚定在顶层", "/root.txt\n", "sub/root.txt", false, false},
		{"中间斜杠命中锚定路径", "doc/frotz\n", "doc/frotz", false, true},
		{"中间斜杠锚定在顶层", "doc/frotz\n", "a/doc/frotz", false, false},
		{"双星匹配任意层的同名项", "**/foo\n", "a/b/foo", false, true},
		{"双星匹配顶层同名项", "**/foo\n", "foo", false, true},
		{"中间双星匹配零层目录", "a/**/b\n", "a/b", false, true},
		{"中间双星匹配多层目录", "a/**/b\n", "a/x/y/b", false, true},
		{"结尾双星匹配目录下所有内容", "logs/**\n", "logs/a/b.txt", false, true},
		{"取反重新包含顶层文件", "*.log\n!important.log\n", "important.log", false, false},
		{"取反重新包含任意层同名文件", "*.log\n!important.log\n", "a/important.log", false, false},
		{"最后命中者胜（取反后又被忽略）", "!*.log\n*.log\n", "x.log", false, true},
		{"父目录被忽略时不可取反重新包含", "build/\n!build/keep.txt\n", "build/keep.txt", false, true},
		{"取反可重新包含父目录", "build/\n!build/\n", "build/a.txt", false, false},
		{"行尾空格被忽略", "foo   \n", "foo", false, true},
		{"反斜杠转义的行尾空格保留", "foo\\ \n", "foo ", false, true},
		{"转义的井号是字面量", "\\#foo\n", "#foo", false, true},
		{"问号不跨目录", "a?.txt\n", "ab.txt", false, true},
		{"相对搜索起点之外的路径不忽略", "*.log\n", "../x.log", false, false},
		{"当前目录本身不忽略", "*.log\n", ".", true, false},
		{"CRLF 行尾不破坏规则", "*.log\r\n", "x.log", false, true},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			rules := parseRules(tt.content)
			if got := rules.Ignored(tt.rel, tt.isDir); got != tt.want {
				t.Errorf("Ignored(%q, isDir=%v) with rules %q = %v, want %v",
					tt.rel, tt.isDir, tt.content, got, tt.want)
			}
		})
	}
}

func TestGitignoreRules_NilAndEmptyAreSafe(t *testing.T) {
	var nilRules *gitignoreRules
	if nilRules.Ignored("a.log", false) {
		t.Error("nil rules must not ignore anything")
	}
	if (&gitignoreRules{}).Ignored("a.log", false) {
		t.Error("empty rules must not ignore anything")
	}
}

func TestLoadGitignoreRules(t *testing.T) {
	t.Run("读搜索起点这一层的 .gitignore", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("\ufeff*.log\nbuild/\n"), 0o644); err != nil {
			t.Fatalf("write .gitignore: %v", err)
		}
		rules := loadGitignoreRules(dir)
		if !rules.Ignored("a.log", false) {
			t.Error("expected a.log ignored (BOM must not break the first rule)")
		}
		if !rules.Ignored("build", true) {
			t.Error("expected build/ ignored")
		}
		if rules.Ignored("src/main.go", false) {
			t.Error("src/main.go must not be ignored")
		}
	})

	t.Run("没有 .gitignore 时返回空规则集", func(t *testing.T) {
		rules := loadGitignoreRules(t.TempDir())
		if rules.Ignored("anything", false) {
			t.Error("missing .gitignore must not ignore anything")
		}
	})

	t.Run("只认这一层，不读子目录里的 .gitignore", func(t *testing.T) {
		dir := t.TempDir()
		sub := filepath.Join(dir, "sub")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(sub, ".gitignore"), []byte("*.log\n"), 0o644); err != nil {
			t.Fatalf("write nested .gitignore: %v", err)
		}
		rules := loadGitignoreRules(dir)
		if rules.Ignored("x.log", false) {
			t.Error("nested .gitignore rules must not be applied")
		}
	})
}
