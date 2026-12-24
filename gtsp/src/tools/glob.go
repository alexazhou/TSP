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
}

var GlobSchema = api.ToolDefinition{
	Name:        "glob",
	Description: "- Fast file pattern matching tool that works with any codebase size\n- Supports glob patterns like \"**/*.js\" or \"src/**/*.ts\"\n- Returns matching file paths sorted by modification time, relative to the `path` argument (relative to the working directory when `path` is omitted)\n- Use this tool when you need to find files by name patterns\n- When you are doing an open ended search that may require multiple rounds of globbing and grepping, use the Agent tool instead\n- You can call multiple tools in a single response. It is always better to speculatively perform multiple searches in parallel if they are potentially useful.",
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
	relative := make([]string, 0, len(matches))
	for _, match := range matches {
		if ctx.Err() != nil {
			return nil, &api.TSPError{Code: api.ErrOperationCancelled, Message: "cancelled"}
		}
		rel, relErr := filepath.Rel(absSearchDir, match)
		if relErr != nil {
			// 退化：跨盘符（Windows）等无法求相对路径时保留原样，宁可给绝对
			// 路径也不能丢结果。
			relative = append(relative, match)
			continue
		}
		relative = append(relative, rel)
	}

	return GlobResult{Matches: relative}, nil
}
