package tools

import (
	"context"
	"encoding/json"
	"gTSP/src/api"
	"github.com/bmatcuk/doublestar/v4"
	"os"
	"path/filepath"
	"sort"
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
	Description: "- Fast file pattern matching tool that works with any codebase size\n- Supports glob patterns like \"**/*.js\" or \"src/**/*.ts\"\n- Returns matching file paths sorted by modification time, relative to the `path` argument (relative to the working directory when `path` is omitted)\n- Output is capped: at most 200 matches and the whole result stays under 5KB; `truncated: true` means hits were cut off — narrow the pattern or `path`\n- Use this tool when you need to find files by name patterns\n- When you are doing an open ended search that may require multiple rounds of globbing and grepping, use the Agent tool instead\n- You can call multiple tools in a single response. It is always better to speculatively perform multiple searches in parallel if they are potentially useful.",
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

	searchPattern := filepath.Join(absSearchDir, p.Pattern)

	opts := []doublestar.GlobOption{doublestar.WithFilesOnly()}
	if !p.CaseSensitive {
		opts = append(opts, doublestar.WithCaseInsensitive())
	}

	if ctx.Err() != nil {
		return nil, &api.TSPError{Code: api.ErrOperationCancelled, Message: "cancelled"}
	}

	matches, err := doublestar.FilepathGlob(searchPattern, opts...)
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
