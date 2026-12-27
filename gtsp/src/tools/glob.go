package tools

import (
	"context"
	"encoding/json"
	"gTSP/src/api"
	"github.com/bmatcuk/doublestar/v4"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// GlobParams defines input for glob
type GlobParams struct {
	Pattern       string `json:"pattern"`
	Path          string `json:"path,omitempty"`
	CaseSensitive bool   `json:"case_sensitive,omitempty"`
}

// GlobResult wraps the list of matching file paths
type GlobResult struct {
	// Matches 一律是**相对 `path` 参数**的路径（`path` 省略时相对工作目录），
	// 与 `list_dir` 的 `items[].path` 同一口径。用绝对路径会把宿主机目录结构
	// 漏给模型，且换挂载点/换机器后同一份结果直接失效。
	Matches []string `json:"matches"`
	// Truncated：命中被上限截断（条数或字节数）时为 true，提示收窄 pattern / path。
	Truncated bool `json:"truncated,omitempty"`
}

// 复合上限（Operator 2026-12-26）：一次 glob 的结果必须同时满足「≤200 条」且
// 「整个结果 JSON < 5KB」。不加限时 `**/*` 在大仓库（含 build/、node_modules/ 等
// 构建产物）上能枚举几万条路径、几百万字符 —— 实测 tauri 目录 31,051 个文件 ≈ 3.1M 字符，
// 一次就把模型上下文顶爆（触发上下文压缩）。
const (
	globMaxMatches     = 200
	globMaxResultBytes = 5000
)

var GlobSchema = api.ToolDefinition{
	Name:        "glob",
	Description: "- Fast file pattern matching tool that works with any codebase size\n- Supports glob patterns like \"**/*.js\" or \"src/**/*.ts\"\n- Returns matching file paths sorted by modification time, relative to the `path` argument (relative to the working directory when `path` is omitted)\n- Respects the top-level `.gitignore` in the search directory: paths it ignores are excluded and ignored directories are not traversed\n- `.git` directories are always skipped: files under `.git` are never returned\n- Output is capped: at most 200 matches and the whole result stays under 5KB; `truncated: true` means hits were cut off — narrow the pattern or `path`\n- Use this tool when you need to find files by name patterns\n- When you are doing an open ended search that may require multiple rounds of globbing and grepping, use the Agent tool instead\n- You can call multiple tools in a single response. It is always better to speculatively perform multiple searches in parallel if they are potentially useful.",
	InputSchema: map[string]interface{}{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type":    "object",
		"properties": map[string]interface{}{
			"pattern": map[string]interface{}{
				"type":        "string",
				"description": "The glob pattern to match against (e.g., 'src/**/*.go').",
			},
			"path": map[string]interface{}{
				"type":        []interface{}{"string", "null"},
				"description": "The directory to search in. If not specified, the current working directory will be used. Returned matches are relative to this directory. IMPORTANT: Omit this field to use the default directory. DO NOT enter \"undefined\" or \"null\" - simply omit it for the default behavior. Must be a valid directory path if provided.",
			},
			"case_sensitive": map[string]interface{}{
				"type":        []interface{}{"boolean", "null"},
				"description": "Optional: Whether the glob search should be case-sensitive. Defaults to false.",
			},
		},
		"required":             []string{"pattern"},
		"additionalProperties": false,
	},
}

// GlobHandler implements path matching
func GlobHandler(ctx context.Context, session api.Session, params json.RawMessage) (interface{}, error) {
	var p GlobParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, typedErr(api.ErrInvalidParams, "invalid params: %v", err)
	}

	searchDir := p.Path
	if searchDir == "" {
		searchDir = "."
	}

	// Validate path against sandbox
	absSearchDir, err := api.ValidatePath(searchDir)
	if err != nil {
		return nil, err
	}
	if err := session.CheckRead(absSearchDir); err != nil {
		return nil, err
	}

	// Check that the search directory actually exists
	if _, err := os.Stat(absSearchDir); os.IsNotExist(err) {
		return nil, typedErr(api.ErrNotFound, "path not found: %s", absSearchDir)
	}
	// `.git` 目录（含其子目录）本身不作为搜索起点：glob 始终不返回 `.git` 下的文件。
	if globSearchDirInSkippedDir(absSearchDir) {
		return GlobResult{Matches: []string{}}, nil
	}

	searchPattern := filepath.Join(absSearchDir, p.Pattern)
	// 顶层 .gitignore（搜索起点这一层）：命中的文件不出现在结果里，命中的目录不下钻。
	ignoreRules := loadGitignoreRules(absSearchDir)

	opts := []doublestar.GlobOption{doublestar.WithFilesOnly()}
	if !p.CaseSensitive {
		opts = append(opts, doublestar.WithCaseInsensitive())
	}

	if ctx.Err() != nil {
		return nil, &api.TSPError{Code: api.ErrOperationCancelled, Message: "cancelled"}
	}

	matches, err := globFiles(absSearchDir, searchPattern, ignoreRules, opts...)
	if err != nil {
		return nil, typedErr(api.ErrInvalidParams, "invalid glob pattern: %v", err)
	}

	if matches == nil {
		matches = []string{}
	}

	// Sort by modification time (newest first)
	sort.Slice(matches, func(i, j int) bool {
		fi, errI := os.Stat(matches[i])
		fj, errJ := os.Stat(matches[j])
		if errI != nil || errJ != nil {
			return false
		}
		return fi.ModTime().After(fj.ModTime())
	})

	// 对外给相对路径：必须在排序之后换算（`os.Stat` 要的是真实可访问的路径）。
	// 用 `filepath.Rel` 而不是字符串去前缀：`path` 带 `..`、结尾带斜杠、
	// 符号链接等情形下字符串裁剪都会算错，`Rel` 会做规范化和清理。
	//
	// 截断在换算的同时做：按 mtime 从新到旧逐条装，条数到 200 或结果 JSON 的
	// 字节数将超 5KB 就停（`truncated: true`）。预算里预留 64 字节装外壳
	// `{"matches":[],"truncated":true}`，所以截断时最终 JSON 仍 < 5KB。
	budget := globMaxResultBytes - 64
	used := 0
	capHint := len(matches)
	if capHint > globMaxMatches {
		capHint = globMaxMatches
	}
	relative := make([]string, 0, capHint)
	truncated := false
	for _, match := range matches {
		if ctx.Err() != nil {
			return nil, &api.TSPError{Code: api.ErrOperationCancelled, Message: "cancelled"}
		}
		if len(relative) >= globMaxMatches {
			truncated = true
			break
		}
		rel, relErr := filepath.Rel(absSearchDir, match)
		if relErr != nil {
			// 退化：跨盘符（Windows）等无法求相对路径时保留原样，宁可给绝对
			// 路径也不能丢结果。
			rel = match
		}
		// 按 JSON 序列化后的真实字节数计（含引号与转义），与最终返回一致。
		encoded, marshalErr := json.Marshal(rel)
		if marshalErr != nil {
			encoded = []byte(rel)
		}
		if used+1+len(encoded) > budget {
			truncated = true
			break
		}
		used += 1 + len(encoded)
		relative = append(relative, rel)
	}

	return GlobResult{Matches: relative, Truncated: truncated}, nil
}

// globAlwaysSkipDirs 是 glob 一律不下钻、不返回的目录名。与 list_dir 的
// defaultIgnoreDirs / grep_search 的 defaultSkipDirs 里 `.git` 的口径一致；
// 只加 `.git`，其它硬编码目录（dist / build / node_modules 等）不扩到 glob。
var globAlwaysSkipDirs = map[string]bool{".git": true}

// globPathIgnored 报告相对搜索起点的路径 rel 是否应被 glob 忽略：任一路径段
// 是 globAlwaysSkipDirs 中的名字（`.git` 目录及其下文件一律不出结果），或被
// 顶层 `.gitignore` 忽略。
func globPathIgnored(rel string, isDir bool, rules *gitignoreRules) bool {
	clean := path.Clean(filepath.ToSlash(rel))
	if clean == "." || clean == "" || clean == "/" || clean == ".." || strings.HasPrefix(clean, "../") {
		return false
	}
	for _, seg := range strings.Split(clean, "/") {
		if globAlwaysSkipDirs[seg] {
			return true
		}
	}
	return rules.Ignored(rel, isDir)
}

// hasSkippedDirSegment 报告相对路径各段里是否有 globAlwaysSkipDirs 的目录名。
func hasSkippedDirSegment(rel string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if globAlwaysSkipDirs[seg] {
			return true
		}
	}
	return false
}

// globSearchDirInSkippedDir 报告搜索起点是否落在 `.git` 目录内（其自身或其
// 子目录）：这种搜索直接给空结果，保证 `.git` 下文件永不出现。按工作区根的
// 相对路径判断；无法求相对路径（Windows 跨盘符、沙箱外）时退化为按绝对路径的
// 各目录段判断（只看最后一段会漏掉 `.git` 的子目录，如 `.git/objects`）。
func globSearchDirInSkippedDir(absDir string) bool {
	if root := api.GetWorkdirRoot(); root != "" {
		if rel, err := filepath.Rel(root, absDir); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return hasSkippedDirSegment(rel)
		}
	}
	return hasSkippedDirSegment(filepath.Clean(absDir))
}

// globFiles 与 doublestar.FilepathGlob 同语义（`absPattern` 是绝对路径形式的
// pattern，结果也是绝对路径），但会剔除 `.git` 目录（始终）与顶层 `.gitignore`
// （`rootDir` 这一层）忽略的路径，且被忽略 / 跳过的目录不会被下钻 —— 靠
// gitignoreFS 在 ReadDir 层把它们藏掉实现，不是拿到结果再筛（后者仍会钻进
// node_modules 之类的大目录）。
func globFiles(rootDir, absPattern string, rules *gitignoreRules, opts ...doublestar.GlobOption) ([]string, error) {
	pattern := filepath.ToSlash(filepath.Clean(absPattern))
	base, f := doublestar.SplitPattern(pattern)

	if f == "" || f == "." || f == ".." {
		// 与 FilepathGlob 的退化分支一致：pattern 里没有通配符，最多一个精确路径。
		matches, err := doublestar.FilepathGlob(absPattern, opts...)
		if err != nil {
			return nil, err
		}
		return filterGlobIgnored(rootDir, matches, rules), nil
	}

	// `base` 是 pattern 里第一个通配符之前的字面量前缀，Glob 直接从它开始展开，
	// 不会经过它上级目录的 ReadDir 过滤 —— 这里补一道：前缀本身落在被忽略 /
	// 跳过的目录（`.git` 或顶层 .gitignore 命中的目录）里就什么都不返回。
	if rel, relErr := filepath.Rel(rootDir, base); relErr == nil && rel != "." && globPathIgnored(rel, true, rules) {
		return nil, nil
	}

	// 始终包一层：`.git` 不管有没有 .gitignore 都要过滤。
	var fsys fs.FS = os.DirFS(base)
	fsys = &gitignoreFS{
		base:    fsys,
		baseDir: base,
		rootDir: rootDir,
		ignored: func(rel string, isDir bool) bool { return globPathIgnored(rel, isDir, rules) },
	}
	hits, err := doublestar.Glob(fsys, f, opts...)
	if err != nil {
		return nil, err
	}
	matches := make([]string, 0, len(hits))
	for _, hit := range hits {
		// 与 FilepathGlob 一致：用 path.Join 拼（pattern 已转成 `/` 形式），
		// 最后再按系统分隔符还原。
		matches = append(matches, filepath.FromSlash(path.Join(base, hit)))
	}
	return filterGlobIgnored(rootDir, matches, rules), nil
}

// filterGlobIgnored 把命中里落在 `.git` 目录内或被顶层 .gitignore 忽略的剔掉。
// 遍历本身已经尽量不下钻被忽略 / 跳过的目录（gitignoreFS / 字面量前缀检查），
// 这里兜住不经 ReadDir 的命中：不含通配符的 pattern（`src/app.log`、
// `.git/config`）走的是 fs.Stat 存在性检查，不经过 ReadDir。
func filterGlobIgnored(rootDir string, matches []string, rules *gitignoreRules) []string {
	if len(matches) == 0 {
		return matches
	}
	kept := make([]string, 0, len(matches))
	for _, m := range matches {
		if rel, relErr := filepath.Rel(rootDir, m); relErr == nil && globPathIgnored(rel, isDirPath(m), rules) {
			continue
		}
		kept = append(kept, m)
	}
	return kept
}

func isDirPath(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
