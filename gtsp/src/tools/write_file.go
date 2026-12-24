package tools

import (
	"context"
	"encoding/json"
	"gTSP/src/api"
	"os"
	"path/filepath"
)

// WriteFileParams defines input for write_file according to doc/tool_spec/write_file.md
type WriteFileParams struct {
	Path     string `json:"file_path"`
	Content  string `json:"content"`
	Encoding string `json:"encoding,omitempty"` // default utf-8
}

// WriteFileResult defines output for write_file
type WriteFileResult struct {
	Path    string `json:"file_path"`
	Written int64  `json:"written"`
}

var WriteFileSchema = api.ToolDefinition{
	Name:        "write_file",
	Description: "- Writes complete content to a specified file\n- Automatically creates missing parent directories\n- Uses atomic writing (temp file then rename) for safety\n- Enforces a size limit to prevent accidental large writes\n- Supports explicit 'encoding' (utf-8, utf-16le, utf-16be, gbk/gb2312, gb18030, windows-1252/cp1252, iso-8859-1/latin1) with strict character encoding validation\n- Use this tool when you need to create a new file or fully overwrite an existing one",
	InputSchema: map[string]interface{}{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type":    "object",
		"properties": map[string]interface{}{
			"file_path": map[string]interface{}{
				"type":        "string",
				"description": "The path to the file to write.",
			},
			"content": map[string]interface{}{
				"type":        "string",
				"description": "The complete content to write. Provide the full file; do not use placeholders.",
			},
			"encoding": map[string]interface{}{
				"type":        []interface{}{"string", "null"},
				"description": "Optional: The file encoding to use (utf-8, utf-16le, utf-16be, gbk, gb2312, gb18030, windows-1252, cp1252, iso-8859-1, latin1). Defaults to utf-8.",
			},
		},
		"required":             []string{"file_path", "content"},
		"additionalProperties": false,
	},
}

const maxWriteFileSize = 100 * 1024 // 100KB limit for safety

// WriteFileHandler implements write_file with atomic writing and dir creation
func WriteFileHandler(ctx context.Context, session api.Session, params json.RawMessage) (interface{}, error) {
	var p WriteFileParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, typedErr(api.ErrInvalidParams, "invalid params: %v", err)
	}

	enc, err := resolveEncoding(p.Encoding)
	if err != nil {
		return nil, err
	}

	// Validate path against sandbox
	absPath, err := api.ValidatePath(p.Path)
	if err != nil {
		return nil, err
	}
	if err := session.CheckWrite(absPath); err != nil {
		return nil, err
	}

	// 目标是已存在的目录：期望文件却拿到目录。
	// 不能靠 rename 的 errno 归类 —— macOS 上 os.Rename(file, existingDir) 返回
	// EEXIST（不是 EISDIR，Linux 才是），那样会落回 server/internal_error。
	if info, statErr := os.Stat(absPath); statErr == nil && info.IsDir() {
		return nil, typedErr(api.ErrIsDirectory, "path is a directory: %s", p.Path)
	}

	// 1. Encode content strictly before creating directories or temp files
	encoded, err := encodeStrict(p.Content, enc)
	if err != nil {
		return nil, err
	}

	// 2. Safety check: file size, measured on the encoded bytes that would be written
	// to disk (spec/tools/write_file.md) — not on the UTF-8 byte length of the input
	// string. utf-16le/utf-16be double ASCII content (~51,200 chars max), while
	// gbk/gb18030/latin1 usually shrink CJK/non-ASCII content.
	if len(encoded) > maxWriteFileSize {
		return nil, typedErr(api.ErrTooLarge, "content is too large (%d bytes after %s encoding). Maximum allowed is %d bytes. Consider splitting or using 'edit' for partial updates", len(encoded), enc.Name, maxWriteFileSize)
	}

	// 3. Ensure parent directory exists (recursive creation)
	dir := filepath.Dir(absPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, classifiedErr(err, "failed to create directory %s: %v", dir, err)
	}

	// 4. Atomic write: write to temp file first
	tmpPath := absPath + ".tmp"
	err = os.WriteFile(tmpPath, encoded, 0644)
	if err != nil {
		return nil, classifiedErr(err, "failed to write temporary file: %v", err)
	}

	// Rename temp file to target path
	if err := os.Rename(tmpPath, absPath); err != nil {
		// Clean up temp file on failure
		_ = os.Remove(tmpPath)
		return nil, classifiedErr(err, "failed to commit file write: %v", err)
	}

	return WriteFileResult{
		Path:    p.Path,
		Written: int64(len(encoded)),
	}, nil
}
