package tools

import (
	"context"
	"bytes"
	"encoding/json"
	"fmt"
	"gTSP/src/api"
	"io"
	"os"
	"unicode/utf8"
)

// ReadFileParams defines input for read_file according to doc/tool_spec/read_file.md
type ReadFileParams struct {
	Path      string `json:"file_path"`
	StartLine int    `json:"start_line,omitempty"` // 1-based index
	EndLine   int    `json:"end_line,omitempty"`   // 1-based index, inclusive
	Encoding  string `json:"encoding,omitempty"`   // default utf-8
}

// ReadFileResult defines output for read_file
type ReadFileResult struct {
	FilePath   string `json:"file_path"`
	Content    string `json:"content"`
	TotalLines int    `json:"total_lines"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	Truncated  bool   `json:"truncated,omitempty"`
	Encoding   string `json:"encoding,omitempty"`
}

var ReadFileSchema = api.ToolDefinition{
	Name:        "read_file",
	Description: "- Reads and returns the content of a specified text file (max 16MB)\n- Supports line-based slicing for reading specific portions of large files\n- Full reads of files larger than 25KB are truncated to the first ~1KB of content and marked with 'truncated: true' (plus a notice); use 'start_line'/'end_line' or 'grep_search' to page through large files\n- Single lines longer than 2000 characters (in non-full-truncated reads) are truncated at rune boundaries with a notice\n- Strictly validates UTF-8 by default (rejects invalid byte sequences and binary files); supports explicit 'encoding' (utf-8, utf-16le, utf-16be, gbk/gb2312, gb18030, windows-1252/cp1252, iso-8859-1/latin1) with lossless round-trip verification\n- Each content line is prefixed with its 1-based line number (e.g. \"   12│code\") for reference\n- When using 'edit', provide the exact text WITHOUT the line-number prefix\n- Use this tool when you need to read the contents of a file to understand its logic or data",
	InputSchema: map[string]interface{}{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type":    "object",
		"properties": map[string]interface{}{
			"file_path": map[string]interface{}{
				"type":        "string",
				"description": "The path to the file to read.",
			},
			"start_line": map[string]interface{}{
				"type":                  []interface{}{"integer", "null"},
				"x-gtsp-strict-integer": true,
				"description":           "Optional: The 1-based line number to start reading from. Defaults to 1. Use a decimal integer such as 2; an exactly equal decimal or exponent form (2.0, 2e0) is converted losslessly, while non-integral values (2.5) are rejected.",
			},
			"end_line": map[string]interface{}{
				"type":                  []interface{}{"integer", "null"},
				"x-gtsp-strict-integer": true,
				"description":           "Optional: The 1-based line number to end reading at (inclusive). Defaults to the end of the file or 500 lines. Use a decimal integer such as 2; an exactly equal decimal or exponent form (2.0, 2e0) is converted losslessly, while non-integral values (2.5) are rejected.",
			},
			"encoding": map[string]interface{}{
				"type":        []interface{}{"string", "null"},
				"description": "Optional: The file encoding to use (utf-8, utf-16le, utf-16be, gbk, gb2312, gb18030, windows-1252, cp1252, iso-8859-1, latin1). Defaults to utf-8.",
			},
		},
		"required":             []string{"file_path"},
		"additionalProperties": false,
	},
}

const (
	// truncateThresholdBytes: a full read (no start_line/end_line) of a file
	// larger than this is truncated to the first truncatedReturnBytes.
	truncateThresholdBytes = 25 * 1024 // 25KB
	truncatedReturnBytes   = 1024      // 1KB
	maxLinesToReturn       = 500       // Safety limit for a single call
)

// appendNumberedLine writes "N│<line>\n" to buf. When capBytes > 0 the line is
// cut at a UTF-8 rune boundary so buf never exceeds capBytes; wrote reports
// whether a line was written, and more reports whether further lines may be
// collected.
func appendNumberedLine(buf *bytes.Buffer, lineNum int, line []byte, capBytes int) (wrote bool, more bool) {
	prefix := fmt.Sprintf("%4d│", lineNum)
	if capBytes <= 0 {
		buf.WriteString(prefix)
		buf.Write(line)
		buf.WriteByte('\n')
		return true, true
	}
	room := capBytes - buf.Len() - 1 // reserve the trailing '\n'
	if room <= 0 {
		return false, false
	}
	avail := room - len(prefix)
	if avail <= 0 {
		return false, false
	}
	if avail < len(line) {
		cut := utf8FloorByteLen(line, avail)
		if cut == 0 {
			return false, false
		}
		buf.WriteString(prefix)
		buf.Write(line[:cut])
		buf.WriteByte('\n')
		return true, false
	}
	buf.WriteString(prefix)
	buf.Write(line)
	buf.WriteByte('\n')
	return true, buf.Len() < capBytes
}

// truncateLineRunes caps a single line to maxRunes Unicode characters.
// Fast path: if len(line) <= maxRunes, the rune count cannot exceed maxRunes.
func truncateLineRunes(line []byte, maxRunes int) ([]byte, bool) {
	if len(line) <= maxRunes {
		return line, false
	}
	runeCount := 0
	cutByte := 0
	for i := 0; i < len(line); {
		_, size := utf8.DecodeRune(line[i:])
		runeCount++
		i += size
		if runeCount == maxRunes {
			cutByte = i
		}
	}
	if runeCount <= maxRunes {
		return line, false
	}
	notice := fmt.Sprintf("... [line truncated: first %d of %d chars shown]", maxRunes, runeCount)
	out := make([]byte, cutByte+len(notice))
	copy(out, line[:cutByte])
	copy(out[cutByte:], notice)
	return out, true
}

// ReadFileHandler implements read_file with line-based slicing and safety protections
func ReadFileHandler(ctx context.Context, session api.Session, params json.RawMessage) (interface{}, error) {
	var p ReadFileParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, typedErr(api.ErrInvalidParams, "invalid params: %v", err)
	}

	// 1. Resolve encoding
	enc, err := resolveEncoding(p.Encoding)
	if err != nil {
		return nil, err
	}

	// 2. Validate path against sandbox and stat
	absPath, err := api.ValidatePath(p.Path)
	if err != nil {
		return nil, err
	}
	if err := session.CheckRead(absPath); err != nil {
		return nil, err
	}

	f, err := os.Open(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, typedErr(api.ErrNotFound, "file not found: %s", p.Path)
		}
		return nil, classifiedErr(err, "error opening file: %v", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, classifiedErr(err, "error opening file: %v", err)
	}
	if info.IsDir() {
		return nil, typedErr(api.ErrIsDirectory, "path is a directory: %s", p.Path)
	}

	// 3. File size cap (16MB)
	if info.Size() > maxTextFileBytes {
		return nil, typedErr(
			api.ErrTooLarge,
			"file is too large (%d bytes, max %d bytes); use 'grep_search' or shell tools instead",
			info.Size(), maxTextFileBytes,
		)
	}

	// 4. Read raw file bytes (bounded to protect against concurrent growth or special files)
	raw, err := io.ReadAll(io.LimitReader(f, maxTextFileBytes+1))
	if err != nil {
		return nil, classifiedErr(err, "error opening file: %v", err)
	}
	if int64(len(raw)) > maxTextFileBytes {
		return nil, typedErr(
			api.ErrTooLarge,
			"file is too large (>%d bytes, max %d bytes); use 'grep_search' or shell tools instead",
			maxTextFileBytes, maxTextFileBytes,
		)
	}

	// 5. Binary protection on first 512 bytes for UTF-8 path
	if enc.isUTF8 {
		headLen := len(raw)
		if headLen > 512 {
			headLen = 512
		}
		if isBinary(raw[:headLen]) {
			return nil, typedErr(api.ErrUnsupportedFormat, "file appears to be binary and cannot be read as text")
		}
	}

	// 6. Strict decode to valid UTF-8
	decoded, err := decodeStrict(raw, enc)
	if err != nil {
		return nil, err
	}

	// 7. Full-read truncation & line-based slicing
	fullTruncated := p.StartLine <= 0 && p.EndLine <= 0 && info.Size() > truncateThresholdBytes
	lineTruncated := false

	var content bytes.Buffer
	currentLine := 0
	totalLines := 0
	contentEndLine := 0 // last line actually written to content
	collecting := true
	byteCap := 0
	if fullTruncated {
		byteCap = truncatedReturnBytes
	}

	startLine := p.StartLine
	if startLine <= 0 {
		startLine = 1
	}
	endLine := p.EndLine

	// Optimization: if we have a huge endLine, cap it for safety
	if endLine > 0 && endLine-startLine > maxLinesToReturn {
		endLine = startLine + maxLinesToReturn - 1
	}

	rest := decoded
	for len(rest) > 0 {
		var line []byte
		if idx := bytes.IndexByte(rest, '\n'); idx >= 0 {
			line = rest[:idx]
			rest = rest[idx+1:]
		} else {
			line = rest
			rest = nil
		}
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}

		currentLine++
		totalLines++

		// Collect lines within range
		if currentLine >= startLine && (endLine <= 0 || currentLine <= endLine) {
			// If we hit a hard line count limit without an explicit endLine
			if endLine <= 0 && (currentLine-startLine) >= maxLinesToReturn {
				continue // Keep counting total lines but stop collecting
			}
			if !collecting {
				continue // already filled the truncation cap; keep counting
			}
			if !fullTruncated {
				var wasCut bool
				line, wasCut = truncateLineRunes(line, maxLineRunes)
				if wasCut {
					lineTruncated = true
				}
			}
			wrote, more := appendNumberedLine(&content, currentLine, line, byteCap)
			if wrote {
				contentEndLine = currentLine
			}
			collecting = more
		}
	}

	// end_line 是「实际写入 content 的末行」（spec: "Actual last line returned"）。
	// 除 full-read 字节截断（fullTruncated）外，单次 500 行上限（maxLinesToReturn）
	// 也会在 EOF 之前停止收集而 total_lines 继续计数 —— 若仍用 currentLine，
	// 600 行文件全量读会报 end_line=600 但 content 只到第 500 行。
	actualEnd := currentLine
	if endLine > 0 && endLine < actualEnd {
		actualEnd = endLine
	}
	if fullTruncated || contentEndLine > 0 {
		actualEnd = contentEndLine
	}
	if startLine > totalLines && totalLines > 0 {
		return nil, typedErr(api.ErrInvalidParams, "start_line (%d) is beyond total lines (%d)", startLine, totalLines)
	}

	if fullTruncated {
		fmt.Fprintf(&content, "... (file truncated: first %d of %d bytes shown; use 'grep_search' or specify 'start_line'/'end_line')\n",
			truncatedReturnBytes, info.Size())
	}

	return ReadFileResult{
		FilePath:   p.Path,
		Content:    content.String(),
		TotalLines: totalLines,
		StartLine:  startLine,
		EndLine:    actualEnd,
		Truncated:  fullTruncated || lineTruncated,
		Encoding:   enc.Name,
	}, nil
}

// isBinary checks if a byte slice contains NUL bytes.
// Full-file UTF-8 validation is handled separately by decodeStrict so that
// non-UTF-8 text files (e.g. GBK) receive an actionable encoding hint rather
// than being misclassified as binary.
func isBinary(data []byte) bool {
	return bytes.IndexByte(data, 0) != -1
}
