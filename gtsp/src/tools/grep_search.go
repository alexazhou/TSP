package tools

import (
	"bufio"
	"encoding/json"
	"fmt"
	"gTSP/src/api"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// GrepSearchParams defines input for grep_search according to doc/tool_spec/grep_search.md
type GrepSearchParams struct {
	Pattern           string `json:"pattern"`
	Path              string `json:"path,omitempty"`
	IncludePattern    string `json:"include_pattern,omitempty"`
	ExcludePattern    string `json:"exclude_pattern,omitempty"`
	FixedStrings      bool   `json:"fixed_strings,omitempty"`
	CaseSensitive     bool   `json:"case_sensitive,omitempty"`
	Context           int    `json:"context,omitempty"`
	TotalMaxMatches   int    `json:"total_max_matches,omitempty"`
	MaxMatchesPerFile int    `json:"max_matches_per_file,omitempty"`
}

// MatchInfo defines a single search result
type MatchInfo struct {
	// FilePath 与 `glob` / `list_dir` 同口径：**相对 `path` 参数**（`path` 省略时
	// 相对工作目录）。绝对路径会把宿主机目录结构漏给模型，且换挂载点后即失效。
	FilePath   string   `json:"file_path"`
	LineNumber int      `json:"line_number"`
	Content    string   `json:"content"`
	Context    []string `json:"context,omitempty"`
}

// GrepSearchResult defines output for grep_search
type GrepSearchResult struct {
	Matches   []MatchInfo `json:"matches"`
	Truncated bool        `json:"truncated"`
}

var GrepSearchSchema = api.ToolDefinition{
	Name:        "grep_search",
	Description: "- High-performance code searching tool\n- Supports both literal strings and regular expressions\n- Provides context lines around matches to help understand code logic\n- Includes built-in safety limits for total matches and matches per file\n- Returns match file paths relative to the `path` argument (relative to the working directory when `path` is omitted)\n- Use this tool when you need to find specific strings, patterns, or definitions across multiple files without reading them one by one\n- NOTE: Common build, dependency, and version control directories (e.g., .git, node_modules, dist, build, .venv) and binary/media file types are automatically excluded to improve performance and reduce noise.",
	InputSchema: map[string]interface{}{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type":    "object",
		"properties": map[string]interface{}{
			"pattern": map[string]interface{}{
				"type":        "string",
				"description": "The regex or literal pattern to search for.",
			},
			"path": map[string]interface{}{
				"type":        []interface{}{"string", "null"},
				"description": "Optional: Subdirectory to search within. Defaults to the current directory. Returned match paths are relative to this directory.",
			},
			"include_pattern": map[string]interface{}{
				"type":        []interface{}{"string", "null"},
				"description": "Optional: Glob pattern to filter files (e.g., '*.go').",
			},
			"exclude_pattern": map[string]interface{}{
				"type":        []interface{}{"string", "null"},
				"description": "Optional: Glob pattern to exclude files or paths.",
			},
			"fixed_strings": map[string]interface{}{
				"type":        []interface{}{"boolean", "null"},
				"description": "Optional: If true, treat the pattern as a literal string. Defaults to false (regex).",
			},
			"case_sensitive": map[string]interface{}{
				"type":        []interface{}{"boolean", "null"},
				"description": "Optional: Whether the search should be case-sensitive. Defaults to false.",
			},
			"context": map[string]interface{}{
				"type":                  []interface{}{"integer", "null"},
				"x-gtsp-strict-integer": true,
				"description":           "Optional: Number of context lines to return around each match. Use a decimal integer such as 2; an exactly equal decimal or exponent form (2.0, 2e0) is converted losslessly, while non-integral values (2.5) are rejected.",
			},
			"total_max_matches": map[string]interface{}{
				"type":                  []interface{}{"integer", "null"},
				"x-gtsp-strict-integer": true,
				"description":           "Optional: Maximum total matches to return across all files. Defaults to 100. Use a decimal integer such as 2; an exactly equal decimal or exponent form (2.0, 2e0) is converted losslessly, while non-integral values (2.5) are rejected.",
			},
			"max_matches_per_file": map[string]interface{}{
				"type":                  []interface{}{"integer", "null"},
				"x-gtsp-strict-integer": true,
				"description":           "Optional: Maximum matches to return per individual file. Defaults to 10. Use a decimal integer such as 2; an exactly equal decimal or exponent form (2.0, 2e0) is converted losslessly, while non-integral values (2.5) are rejected.",
			},
		},
		"required":             []string{"pattern"},
		"additionalProperties": false,
	},
}

// defaultSkipDirs are directories always skipped during grep_search traversal.
var defaultSkipDirs = map[string]bool{
	".git": true, "node_modules": true, ".hg": true, ".svn": true,
	"__pycache__": true, ".venv": true, "venv": true,
	".tox": true, "dist": true, "build": true, ".idea": true, ".vscode": true,
}

// defaultSkipExts are file extensions always excluded from grep_search results.
var defaultSkipExts = map[string]bool{
	".pyc": true, ".pyo": true, ".pyd": true,
	".class": true, ".jar": true,
	".o": true, ".a": true, ".so": true, ".dylib": true, ".dll": true, ".exe": true,
	".zip": true, ".tar": true, ".gz": true, ".bz2": true, ".xz": true, ".rar": true,
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".bmp": true, ".ico": true, ".svg": true,
	".pdf": true, ".doc": true, ".docx": true, ".xls": true, ".xlsx": true,
	".mp3": true, ".mp4": true, ".mov": true, ".avi": true,
}

func GrepSearchHandler(session api.Session, params json.RawMessage) (interface{}, error) {
	var p GrepSearchParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %v", err)
	}

	totalMax := p.TotalMaxMatches
	if totalMax <= 0 {
		totalMax = 100 // Default as per spec
	}
	perFileMax := p.MaxMatchesPerFile
	if perFileMax <= 0 {
		perFileMax = 10 // Default as per spec
	}

	searchDir := p.Path
	if searchDir == "" {
		searchDir = "."
	}

	// Validate path against sandbox
	absSearchDir, vErr := api.ValidatePath(searchDir)
	if vErr != nil {
		return nil, vErr
	}
	if vErr = session.CheckRead(absSearchDir); vErr != nil {
		return nil, vErr
	}
	searchDir = absSearchDir

	// Check that the search directory actually exists
	if _, err := os.Stat(searchDir); os.IsNotExist(err) {
		return nil, typedErr(api.ErrNotFound, "path not found: %s", searchDir)
	}

	var re *regexp.Regexp
	var err error
	if !p.FixedStrings {
		pattern := p.Pattern
		if !p.CaseSensitive {
			pattern = "(?i)" + pattern
		}
		re, err = regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("invalid regex: %v", err)
		}
	}

	result := GrepSearchResult{Matches: []MatchInfo{}}
	count := 0

	err = filepath.Walk(searchDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			if info != nil && defaultSkipDirs[info.Name()] {
				return filepath.SkipDir
			}
			return nil
		}

		// Skip default excluded extensions
		if defaultSkipExts[strings.ToLower(filepath.Ext(info.Name()))] {
			return nil
		}

		// Basic file filtering
		if p.IncludePattern != "" {
			if matched, _ := filepath.Match(p.IncludePattern, info.Name()); !matched {
				return nil
			}
		}
		if p.ExcludePattern != "" {
			if matched, _ := filepath.Match(p.ExcludePattern, info.Name()); matched {
				return nil
			}
		}

		if count >= totalMax {
			result.Truncated = true
			return filepath.SkipAll
		}

		matches, fileErr := searchInFile(path, p, re, perFileMax)
		if fileErr == nil {
			// 对外给相对 `path` 的路径（与 glob / list_dir 同口径）：遍历用的是
			// 绝对路径（`filepath.Walk` 的 `path`），这里只换展示形式。
			// `Rel` 失败（跨盘符等）时退回绝对路径，不丢结果。
			displayPath := path
			if rel, relErr := filepath.Rel(searchDir, path); relErr == nil {
				displayPath = rel
			}
			for _, m := range matches {
				m.FilePath = displayPath
				result.Matches = append(result.Matches, m)
				count++
				if count >= totalMax {
					result.Truncated = true
					return filepath.SkipAll
				}
			}
		}

		return nil
	})

	return result, err
}

func searchInFile(path string, p GrepSearchParams, re *regexp.Regexp, limit int) ([]MatchInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var matches []MatchInfo
	scanner := bufio.NewScanner(f)
	lineNum := 0
	fileMatches := 0

	for scanner.Scan() {
		lineNum++
		content := scanner.Text()
		matched := false

		if p.FixedStrings {
			if p.CaseSensitive {
				matched = strings.Contains(content, p.Pattern)
			} else {
				matched = strings.Contains(strings.ToLower(content), strings.ToLower(p.Pattern))
			}
		} else {
			matched = re.MatchString(content)
		}

		if matched {
			matches = append(matches, MatchInfo{
				FilePath:   path,
				LineNumber: lineNum,
				Content:    content,
			})
			fileMatches++
			if fileMatches >= limit {
				break
			}
		}
	}

	return matches, scanner.Err()
}
