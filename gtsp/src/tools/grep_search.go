package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"gTSP/src/api"
	"github.com/bmatcuk/doublestar/v4"
	"io"
	"os"
	"path/filepath"
	"regexp/syntax"
	"strings"
	"unicode"
	"unicode/utf8"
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
	Description: "- High-performance code searching tool\n- Supports both literal strings and regular expressions\n- Provides context lines around matches to help understand code logic\n- Includes built-in safety limits for total matches and matches per file\n- Returns match file paths relative to the `path` argument (relative to the working directory when `path` is omitted)\n- Respects the top-level `.gitignore` in the search directory: ignored files are not searched and ignored directories are not traversed\n- Use this tool when you need to find specific strings, patterns, or definitions across multiple files without reading them one by one\n- NOTE: Common build, dependency, and version control directories (e.g., .git, node_modules, dist, build, .venv) and binary/media file types are automatically excluded to improve performance and reduce noise.",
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
				"description": "Optional: Glob pattern to filter files (e.g., '*.go', '*.{ts,tsx}', 'src/**/*.ts'). Patterns without '/' match the filename; patterns with '/' match the path relative to 'path'.",
			},
			"exclude_pattern": map[string]interface{}{
				"type":        []interface{}{"string", "null"},
				"description": "Optional: Glob pattern to exclude files or paths (e.g., '*_test.go', '*.{min.js,map}', 'dist/**'). Patterns without '/' match the filename; patterns with '/' match the path relative to 'path'.",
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

func GrepSearchHandler(ctx context.Context, session api.Session, params json.RawMessage) (interface{}, error) {
	var p GrepSearchParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, typedErr(api.ErrInvalidParams, "invalid params: %v", err)
	}

	if err := validateGlobPattern("include_pattern", p.IncludePattern); err != nil {
		return nil, err
	}
	if err := validateGlobPattern("exclude_pattern", p.ExcludePattern); err != nil {
		return nil, err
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

	var prog *syntax.Prog
	var err error
	if !p.FixedStrings {
		prog, err = compileLineProg(p.Pattern, p.CaseSensitive)
		if err != nil {
			return nil, typedErr(api.ErrInvalidParams, "invalid regex: %v", err)
		}
	}

	result := GrepSearchResult{Matches: []MatchInfo{}}
	count := 0
	// 大小上限的记账基准：空结果 JSON 的字节数（`{"matches":[],"truncated":false}`）。
	// 之后每加一条 match 只把「这一条」marshal 出来累加（外加条目间 1 字节逗号），
	// 不再把整份结果反复 marshal；累加值 == 最终返回 JSON 的实际字节数。
	emptyResultJSON, _ := json.Marshal(GrepSearchResult{Matches: []MatchInfo{}})
	resultBytes := len(emptyResultJSON)
	// 顶层 .gitignore（搜索起点这一层）：命中的文件不搜、命中的目录不下钻。
	ignoreRules := loadGitignoreRules(searchDir)

	err = filepath.Walk(searchDir, func(path string, info os.FileInfo, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || info.IsDir() {
			if err != nil {
				// 无法访问的条目（如无权限的目录）意味着结果可能不完整。
				result.Truncated = true
			}
			if info != nil && defaultSkipDirs[info.Name()] {
				return filepath.SkipDir
			}
			if err == nil && info.IsDir() && path != searchDir {
				if relDir, relErr := filepath.Rel(searchDir, path); relErr == nil && ignoreRules.Ignored(relDir, true) {
					return filepath.SkipDir
				}
			}
			return nil
		}

		// Skip default excluded extensions
		if defaultSkipExts[strings.ToLower(filepath.Ext(info.Name()))] {
			return nil
		}

		relPath, relErr := filepath.Rel(searchDir, path)
		matchRelPath := relPath
		if relErr != nil {
			matchRelPath = path
		}

		// 被顶层 .gitignore 忽略的文件不搜（被忽略的目录在上面已经 SkipDir）。
		if relErr == nil && ignoreRules.Ignored(relPath, false) {
			return nil
		}

		// File filtering: patterns without '/' match filename; patterns with '/' match relative path.
		if p.IncludePattern != "" {
			if !matchGlobPattern(p.IncludePattern, info.Name(), matchRelPath) {
				return nil
			}
		}
		if p.ExcludePattern != "" {
			if matchGlobPattern(p.ExcludePattern, info.Name(), matchRelPath) {
				return nil
			}
		}

		if count >= totalMax {
			result.Truncated = true
			return filepath.SkipAll
		}

		matches, fileErr := searchInFile(path, p, prog, perFileMax)
		if fileErr != nil {
			// 打开失败或读到一半失败：保留这个文件已经找到的命中，标记结果不完整，
			// 继续搜其他文件。取消不在这里处理，由遍历入口的 ctx 检查负责。
			result.Truncated = true
		}
		// 对外给相对 `path` 的路径（与 glob / list_dir 同口径）：遍历用的是
		// 绝对路径（`filepath.Walk` 的 `path`），这里只换展示形式。
		// `Rel` 失败（跨盘符等）时退回绝对路径，不丢结果。
		displayPath := path
		if relErr == nil {
			displayPath = relPath
		}
		for _, m := range matches {
			m.FilePath = displayPath
			// 总返回大小上限：按「最终会返回的 JSON」逐条累加计 —— 只 marshal 这一条
			// match（不加整份结果），加上它与前一条之间的 ',' 是否超限。
			// m.Content / Context 在构造时已把超长行换成 Omitted 占位符，量的就是
			// 真正会发出去的那份内容。
			encoded, marshalErr := json.Marshal(m)
			if marshalErr == nil {
				need := len(encoded)
				if len(result.Matches) > 0 {
					need++ // 与前一条之间的 ','
				}
				if resultBytes+need > grepMaxResultBytes {
					result.Truncated = true
					return filepath.SkipAll
				}
				resultBytes += need
			}
			result.Matches = append(result.Matches, m)
			count++
			if count >= totalMax {
				result.Truncated = true
				return filepath.SkipAll
			}
		}

		return nil
	})

	if err != nil {
		if ctx.Err() != nil {
			return nil, &api.TSPError{Code: api.ErrOperationCancelled, Message: "cancelled"}
		}
		return nil, err
	}
	return result, nil
}

// validateGlobPattern checks that pattern is valid doublestar syntax (normalized to '/').
func validateGlobPattern(paramName, pattern string) error {
	if pattern == "" {
		return nil
	}
	if !doublestar.ValidatePattern(filepath.ToSlash(pattern)) {
		return typedErr(api.ErrInvalidParams, "invalid parameter %q: invalid glob pattern %q", paramName, pattern)
	}
	return nil
}

// matchGlobPattern matches pattern against name when pattern has no directory
// separator, or against relPath when pattern contains a directory separator.
func matchGlobPattern(pattern, name, relPath string) bool {
	normPattern := filepath.ToSlash(pattern)
	target := name
	if strings.Contains(normPattern, "/") {
		target = filepath.ToSlash(relPath)
	}
	matched, _ := doublestar.Match(normPattern, target)
	return matched
}

type pendingContext struct {
	matchIdx  int
	remaining int
}

func searchInFile(path string, p GrepSearchParams, prog *syntax.Prog, limit int) ([]MatchInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	ctxLines := p.Context
	if ctxLines < 0 {
		ctxLines = 0
	}

	var matches []MatchInfo
	var prevLines []string
	var pending []pendingContext
	// 按块读取，单行内存不随行长增长；也不受 bufio.Scanner 的 64 KB 单行上限限制。
	scanner := newLineScanner(bufio.NewReaderSize(f, grepReadChunkSize), p, prog)
	lineNum := 0
	fileMatches := 0

	for {
		line, ok, readErr := scanner.next()
		if !ok {
			if readErr != nil {
				return matches, readErr
			}
			break
		}
		lineNum++
		content := line.text

		if len(pending) > 0 {
			nextPending := pending[:0]
			for _, pc := range pending {
				matches[pc.matchIdx].Context = append(matches[pc.matchIdx].Context, content)
				pc.remaining--
				if pc.remaining > 0 {
					nextPending = append(nextPending, pc)
				}
			}
			pending = nextPending
		}

		if fileMatches < limit && line.matched {
			m := MatchInfo{
				FilePath:   path,
				LineNumber: lineNum,
				Content:    content,
			}
			if ctxLines > 0 {
				ctx := make([]string, 0, len(prevLines)+1+ctxLines)
				ctx = append(ctx, prevLines...)
				ctx = append(ctx, content)
				m.Context = ctx
			}
			matches = append(matches, m)
			if ctxLines > 0 {
				pending = append(pending, pendingContext{
					matchIdx:  len(matches) - 1,
					remaining: ctxLines,
				})
			}
			fileMatches++
		}

		if ctxLines > 0 && fileMatches < limit {
			if len(prevLines) == ctxLines {
				copy(prevLines, prevLines[1:])
				prevLines[ctxLines-1] = content
			} else {
				prevLines = append(prevLines, content)
			}
		}

		if fileMatches >= limit && len(pending) == 0 {
			break
		}

		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return matches, readErr
		}
	}

	return matches, nil
}

// grepReadChunkSize 是按块读取时每块的最大字节数。
const grepReadChunkSize = 64 * 1024

// lineScanner 按块读取一行，一边读一边匹配、统计 rune 数。
// 只有不超过 maxLineRunes 个字符的行保留原文；确认超长后丢弃已读正文，
// 只记住该行是否命中。因此单行占用的内存不随行长增长。
type lineScanner struct {
	r *bufio.Reader

	fixed    bool
	fold     bool
	pat      []byte // 固定字符串（大小写不敏感时已转小写）
	tail     []byte // 固定字符串跨块匹配所需的尾部重叠
	fixedHit bool
	nfa      *nfaMatcher

	carry     []byte // 块末尾不完整的 UTF-8 序列
	pendingCR bool   // 块末尾的 '\r'，要看下一个字节才能决定是否属于行尾
	runes     int
	kept      []byte
	long      bool
	eof       bool
}

// scannedLine 是一行处理完后的结果。text 是返回用的显示内容：
// 不超长时为原文，超长时为省略提示。
type scannedLine struct {
	text    string
	matched bool
}

func newLineScanner(r *bufio.Reader, p GrepSearchParams, prog *syntax.Prog) *lineScanner {
	ls := &lineScanner{r: r, fixed: p.FixedStrings}
	if p.FixedStrings {
		ls.fold = !p.CaseSensitive
		if ls.fold {
			ls.pat = []byte(strings.ToLower(p.Pattern))
		} else {
			ls.pat = []byte(p.Pattern)
		}
		if len(ls.pat) == 0 {
			ls.fixedHit = true
		}
	} else if prog != nil {
		ls.nfa = newNFAMatcher(prog)
	}
	return ls
}

func (ls *lineScanner) reset() {
	ls.carry = ls.carry[:0]
	ls.pendingCR = false
	ls.runes = 0
	ls.kept = ls.kept[:0]
	ls.long = false
	ls.tail = ls.tail[:0]
	ls.fixedHit = ls.fixed && len(ls.pat) == 0
	if ls.nfa != nil {
		ls.nfa.reset()
	}
}

// next 读取下一行。ok 为 false 表示没有更多行；此时 err 非空表示读取失败。
// 读到一半出错时，已读到的部分仍作为一行返回（ok 为 true），同时返回该错误。
func (ls *lineScanner) next() (scannedLine, bool, error) {
	if ls.eof {
		return scannedLine{}, false, nil
	}
	ls.reset()
	got := false
	for {
		chunk, err := ls.r.ReadSlice('\n')
		if len(chunk) > 0 {
			got = true
		}
		switch {
		case err == nil:
			ls.feed(chunk[:len(chunk)-1], true)
			return ls.finish(), true, nil
		case errors.Is(err, bufio.ErrBufferFull):
			ls.feed(chunk, false)
		case errors.Is(err, io.EOF):
			ls.eof = true
			if !got {
				return scannedLine{}, false, nil
			}
			ls.feed(chunk, true)
			return ls.finish(), true, nil
		default:
			if !got {
				return scannedLine{}, false, err
			}
			ls.feed(chunk, true)
			return ls.finish(), true, err
		}
	}
}

// feed 处理一块内容（不含换行）。endLine 表示这一块之后就是行尾或文件末尾。
func (ls *lineScanner) feed(chunk []byte, endLine bool) {
	var buf []byte
	if len(ls.carry) > 0 || ls.pendingCR {
		buf = make([]byte, 0, len(ls.carry)+1+len(chunk))
		buf = append(buf, ls.carry...)
		if ls.pendingCR {
			buf = append(buf, '\r')
		}
		buf = append(buf, chunk...)
		ls.carry = ls.carry[:0]
		ls.pendingCR = false
	} else {
		buf = chunk
	}

	if endLine {
		// 与 bufio.ScanLines 一致：去掉行尾的一个 '\r'（'\r\n' 或文件末尾的 '\r'）。
		if len(buf) > 0 && buf[len(buf)-1] == '\r' {
			buf = buf[:len(buf)-1]
		}
	} else if len(buf) > 0 && buf[len(buf)-1] == '\r' {
		buf = buf[:len(buf)-1]
		ls.pendingCR = true
	}

	if !endLine {
		// 块末尾可能是被切开的多字节字符，留到下一块再解码。
		if n := incompleteSuffix(buf); n > 0 {
			ls.carry = append(ls.carry[:0], buf[len(buf)-n:]...)
			buf = buf[:len(buf)-n]
		}
	}
	ls.consume(buf)
}

// incompleteSuffix 返回 b 末尾属于不完整 UTF-8 序列的字节数（0 到 3）。
func incompleteSuffix(b []byte) int {
	for n := 1; n < utf8.UTFMax && n <= len(b); n++ {
		if utf8.RuneStart(b[len(b)-n]) {
			if !utf8.FullRune(b[len(b)-n:]) {
				return n
			}
			return 0
		}
	}
	return 0
}

func (ls *lineScanner) consume(b []byte) {
	if len(b) == 0 {
		return
	}
	if !ls.long {
		ls.kept = append(ls.kept, b...)
	}
	if ls.fixed && !ls.fold {
		ls.matchFixedBytes(b)
	}
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		ls.runes++
		if ls.nfa != nil {
			ls.nfa.step(r)
		}
		if ls.fixed && ls.fold {
			ls.matchFoldRune(r, b[:size])
		}
		b = b[size:]
	}
	if !ls.long && ls.runes > maxLineRunes {
		ls.long = true
		ls.kept = nil
	}
}

func (ls *lineScanner) matchFixedBytes(b []byte) {
	if ls.fixedHit {
		return
	}
	buf := append(ls.tail, b...)
	if bytes.Contains(buf, ls.pat) {
		ls.fixedHit = true
		ls.tail = nil
		return
	}
	keep := len(ls.pat) - 1
	if len(buf) > keep {
		buf = buf[len(buf)-keep:]
	}
	ls.tail = append(ls.tail[:0], buf...)
}

// matchFoldRune 按 strings.ToLower 的规则把一个 rune 转成小写后做跨块匹配。
// 无效 UTF-8 字节与 strings.Map 一致，按 U+FFFD 处理。
func (ls *lineScanner) matchFoldRune(r rune, raw []byte) {
	if ls.fixedHit {
		return
	}
	var enc [utf8.UTFMax]byte
	var low []byte
	if r < utf8.RuneSelf && len(raw) == 1 {
		c := raw[0]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		enc[0] = c
		low = enc[:1]
	} else {
		n := utf8.EncodeRune(enc[:], unicode.ToLower(r))
		low = enc[:n]
	}
	ls.matchFixedBytes(low)
}

func (ls *lineScanner) finish() scannedLine {
	matched := ls.fixedHit
	if ls.nfa != nil {
		matched = ls.nfa.done()
	}
	if ls.long {
		if matched {
			return scannedLine{text: omittedLongMatchingLine, matched: true}
		}
		return scannedLine{text: omittedLongContextLine, matched: false}
	}
	return scannedLine{text: string(ls.kept), matched: matched}
}

// nfaMatcher 用 regexp/syntax 编译出的程序做逐 rune 的流式匹配，
// 只判断是否命中，不记录位置。状态大小只与模式有关。
type nfaMatcher struct {
	prog    *syntax.Prog
	curr    []uint32
	next    []uint32
	closed  []uint32
	seen    []uint32
	gen     uint32
	prev    rune
	matched bool
}

func newNFAMatcher(prog *syntax.Prog) *nfaMatcher {
	n := len(prog.Inst)
	m := &nfaMatcher{
		prog:   prog,
		seen:   make([]uint32, n),
		curr:   make([]uint32, 0, n),
		next:   make([]uint32, 0, n),
		closed: make([]uint32, 0, n),
		prev:   -1,
	}
	return m
}

func (m *nfaMatcher) reset() {
	m.curr = m.curr[:0]
	m.next = m.next[:0]
	m.prev = -1
	m.matched = false
}

// add 把 pc 及其 epsilon 闭包加入 dst。before/after 是当前位置前后的 rune。
func (m *nfaMatcher) bump() {
	if m.gen == ^uint32(0) {
		for i := range m.seen {
			m.seen[i] = 0
		}
		m.gen = 0
	}
	m.gen++
}

func (m *nfaMatcher) add(dst []uint32, pc uint32, before, after rune) []uint32 {
	if m.seen[pc] == m.gen {
		return dst
	}
	m.seen[pc] = m.gen
	i := &m.prog.Inst[pc]
	switch i.Op {
	case syntax.InstAlt, syntax.InstAltMatch:
		dst = m.add(dst, i.Out, before, after)
		dst = m.add(dst, i.Arg, before, after)
	case syntax.InstCapture, syntax.InstNop:
		dst = m.add(dst, i.Out, before, after)
	case syntax.InstEmptyWidth:
		if i.MatchEmptyWidth(before, after) {
			dst = m.add(dst, i.Out, before, after)
		}
	case syntax.InstMatch:
		m.matched = true
	case syntax.InstFail:
	default:
		dst = append(dst, pc)
	}
	return dst
}

func (m *nfaMatcher) step(r rune) {
	if m.matched {
		m.prev = r
		return
	}
	m.bump()
	list := m.curr
	list = m.add(list, uint32(m.prog.Start), m.prev, r)
	m.curr = list
	// 先在当前位置做 epsilon 闭包，判断零宽命中。
	m.bump()
	closed := m.closed[:0]
	for _, pc := range list {
		closed = m.add(closed, pc, m.prev, r)
	}
	m.closed = closed
	if m.matched {
		m.prev = r
		return
	}
	m.next = m.next[:0]
	for _, pc := range closed {
		i := &m.prog.Inst[pc]
		switch i.Op {
		case syntax.InstRune, syntax.InstRune1:
			if i.MatchRune(r) {
				m.next = append(m.next, i.Out)
			}
		case syntax.InstRuneAny:
			m.next = append(m.next, i.Out)
		case syntax.InstRuneAnyNotNL:
			if r != '\n' {
				m.next = append(m.next, i.Out)
			}
		}
	}
	m.curr, m.next = m.next, m.curr[:0]
	m.prev = r
}

func (m *nfaMatcher) done() bool {
	if m.matched {
		return true
	}
	m.bump()
	list := m.curr
	list = m.add(list, uint32(m.prog.Start), m.prev, -1)
	m.bump()
	for _, pc := range list {
		m.add(nil, pc, m.prev, -1)
	}
	return m.matched
}

func compileLineProg(pattern string, caseSensitive bool) (*syntax.Prog, error) {
	if !caseSensitive {
		pattern = "(?i)" + pattern
	}
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil, err
	}
	return syntax.Compile(re.Simplify())
}

const (
	// grepMaxResultBytes 是 grep_search 结果 JSON 的字节上限（20 KB）。
	grepMaxResultBytes = 20 * 1024

	omittedLongMatchingLine = "[Omitted long matching line]"
	omittedLongContextLine  = "[Omitted long context line]"
)
