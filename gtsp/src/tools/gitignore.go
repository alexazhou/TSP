package tools

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// gitignore.go 是 glob / list_dir / grep_search 共用的 `.gitignore` 忽略判定
// （全仓只有这一份实现，三个工具都只通过 gitignoreRules.Ignored 判定）。
//
// 口径：只认**搜索起点那一层**（`path` 参数解析后的目录，省略时为工作目录）的
// `.gitignore`；不读嵌套子目录里的 `.gitignore`，也不读 `.git/info/exclude` /
// 全局 core.excludesFile。语义按 git（gitignore(5)）：
//   - 空行、`#` 开头的注释行忽略；
//   - 行尾空格忽略（被反斜杠转义的除外）；
//   - `!` 前缀取反（重新包含），最后一条命中的规则胜；
//   - 结尾 `/` 只匹配目录；
//   - 前导 `/` 或中间含 `/` 的规则相对 `.gitignore` 所在层锚定，否则按名字在任意层匹配；
//   - `*` / `?` / `[...]` 不跨 `/`，`**` 跨目录（`a/**/b`、`**/x`、`dir/**`）；
//   - 父目录被忽略时，其下任何路径一律忽略（不能用 `!` 重新包含）。
const gitignoreFileName = ".gitignore"

// gitignoreRules 是从一份 `.gitignore` 解析出的规则集。零值/空规则集恒不忽略。
type gitignoreRules struct {
	rules []gitignoreRule
}

type gitignoreRule struct {
	pattern  string // 去掉 `!` / 前导 `/` / 结尾 `/` 后的 pattern（`/` 分隔）
	anchored bool   // 相对 `.gitignore` 所在层锚定（前导 `/` 或中间含 `/`）
	dirOnly  bool   // 结尾 `/`：只匹配目录
	negate   bool   // `!` 前缀：命中后重新包含
}

// loadGitignoreRules 读 dir 这一层的 `.gitignore`。文件不存在（或读不到）时返回
// 空规则集（恒不忽略），调用方无需判空。
func loadGitignoreRules(dir string) *gitignoreRules {
	r := &gitignoreRules{}
	data, err := os.ReadFile(filepath.Join(dir, gitignoreFileName))
	if err != nil {
		return r
	}
	r.parse(string(data))
	return r
}

// parse 按 gitignore(5) 逐行解析。解析不出有效 pattern 的行直接跳过。
func (g *gitignoreRules) parse(content string) {
	content = strings.TrimPrefix(content, "\ufeff") // UTF-8 BOM
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		line = trimGitignoreTrailingSpaces(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		var rule gitignoreRule
		if strings.HasPrefix(line, "!") {
			rule.negate = true
			line = line[1:]
		}
		if strings.HasSuffix(line, "/") {
			rule.dirOnly = true
			line = strings.TrimSuffix(line, "/")
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "/") {
			rule.anchored = true
			line = strings.TrimPrefix(line, "/")
		} else if strings.Contains(line, "/") {
			// 中间含 `/` 的 pattern 也相对 `.gitignore` 所在层锚定。
			rule.anchored = true
		}
		if line == "" {
			continue
		}
		rule.pattern = line
		g.rules = append(g.rules, rule)
	}
}

// trimGitignoreTrailingSpaces 去掉行尾未转义的空格（git：行尾空格被忽略，除非用
// 反斜杠转义）。
func trimGitignoreTrailingSpaces(line string) string {
	for len(line) > 0 && line[len(line)-1] == ' ' {
		backslashes := 0
		for i := len(line) - 2; i >= 0 && line[i] == '\\'; i-- {
			backslashes++
		}
		if backslashes%2 == 1 {
			break // 这个空格被转义，保留
		}
		line = line[:len(line)-1]
	}
	return line
}

// hasRules 报告是否有可用的规则（没有 .gitignore 或全是注释/空行时为 false，
// Ignored 据此短路返回 false）。
func (g *gitignoreRules) hasRules() bool {
	return g != nil && len(g.rules) > 0
}

// Ignored 报告相对**搜索起点**的路径 rel 是否被忽略（rel 可带系统分隔符，
// 内部会转成 `/`）。isDir 传该路径是否为目录（结尾 `/` 的规则只匹配目录）。
//
// 这是三个工具共用的唯一判定入口：目录与文件一视同仁，调用方拿到 true 时
// 该条目不出现在结果里，且目录不再下钻。
func (g *gitignoreRules) Ignored(rel string, isDir bool) bool {
	if !g.hasRules() {
		return false
	}
	rel = path.Clean(filepath.ToSlash(rel))
	if rel == "." || rel == "" || rel == "/" || rel == ".." || strings.HasPrefix(rel, "../") {
		return false
	}

	// 祖先目录先判：父目录被忽略 → 整个子树都被忽略（git 语义：不能用 `!`
	// 重新包含一个父目录已被排除的文件）。
	if strings.Contains(rel, "/") {
		parts := strings.Split(rel, "/")
		for k := 1; k < len(parts); k++ {
			if g.matchPath(strings.Join(parts[:k], "/"), true) {
				return true
			}
		}
	}
	return g.matchPath(rel, isDir)
}

// matchPath 只对该路径本身逐条规则求值（不含祖先），最后一条命中者胜。
func (g *gitignoreRules) matchPath(rel string, isDir bool) bool {
	ignored := false
	base := path.Base(rel)
	for _, rule := range g.rules {
		if rule.dirOnly && !isDir {
			continue
		}
		target := base
		if rule.anchored {
			target = rel
		}
		matched, err := doublestar.Match(rule.pattern, target)
		if err != nil {
			continue // 非法 pattern 视作不命中
		}
		if matched {
			ignored = !rule.negate
		}
	}
	return ignored
}

// gitignoreFS 是给 doublestar.Glob 用的 fs.FS 包装：ReadDir 时把 ignored 谓词
// 命中的条目滤掉 —— doublestar 展开目录靠的正是 ReadDir，所以被滤掉的目录不会
// 被下钻（既省遍历，也保证其下文件不出现）。谓词由调用方提供（glob 是
// 「`.git` 始终跳过 + 顶层 `.gitignore`」，见 globPathIgnored）。
type gitignoreFS struct {
	base    fs.FS  // os.DirFS(baseDir)
	baseDir string // fs 的 "." 对应的磁盘路径
	rootDir string // 搜索起点（.gitignore 所在层）
	ignored func(rel string, isDir bool) bool
}

// rel 把 fs 内的绝对路径换算成相对 rootDir 的路径；不在 rootDir 之下的返回 false
// （那部分不做忽略过滤）。
func (g *gitignoreFS) rel(abs string) (string, bool) {
	rel, err := filepath.Rel(g.rootDir, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

func (g *gitignoreFS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(g.base, name)
	if err != nil {
		return nil, err
	}
	dirAbs := filepath.Join(g.baseDir, filepath.FromSlash(name))
	kept := make([]fs.DirEntry, 0, len(entries))
	for _, entry := range entries {
		if rel, ok := g.rel(filepath.Join(dirAbs, entry.Name())); ok && g.ignored(rel, entry.IsDir()) {
			continue
		}
		kept = append(kept, entry)
	}
	return kept, nil
}

func (g *gitignoreFS) Open(name string) (fs.File, error) {
	return g.base.Open(name)
}

// Stat 原样透传（不做忽略过滤）：`.gitignore` 只决定「遍历时看不看得到」，
// 直接 stat 一个路径的存在性判断不归它管。
func (g *gitignoreFS) Stat(name string) (fs.FileInfo, error) {
	return fs.Stat(g.base, name)
}
