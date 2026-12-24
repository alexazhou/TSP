package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"gTSP/src/api"
	"io"
	"os"
	"strings"
)

// EditParams defines input for edit according to doc/tool_spec/edit.md
type EditParams struct {
	FilePath      string `json:"file_path"`
	OldString     string `json:"old_string"`
	NewString     string `json:"new_string"`
	AllowMultiple bool   `json:"allow_multiple,omitempty"`
	Instruction   string `json:"instruction,omitempty"`
	Encoding      string `json:"encoding,omitempty"` // default utf-8
}

// EditExtend carries host/UI-only metadata excluded from LLM context.
type EditExtend struct {
	Diff          string `json:"diff,omitempty"`
	DiffTruncated bool   `json:"diff_truncated,omitempty"`
}

// EditResult defines output for edit
type EditResult struct {
	FilePath string      `json:"file_path"`
	Status   string      `json:"status"`
	Message  string      `json:"message"`
	Extend   *EditExtend `json:"__extend,omitempty"`
}

var EditSchema = api.ToolDefinition{
	Name:        "edit",
	Description: "- Performs precision string replacement in a text file (max 16MB)\n- Requires an exact, unique match for the 'old_string' unless 'allow_multiple' is set\n- Preserves indentation, BOM, and line endings (for CRLF files, include \\r\\n in old_string/new_string)\n- Strictly validates UTF-8 by default; supports explicit 'encoding' (utf-8, utf-16le, utf-16be, gbk/gb2312, gb18030, windows-1252/cp1252, iso-8859-1/latin1) with lossless round-trip verification\n- Use this tool when you need to make surgical changes to specific parts of a file without rewriting it entirely",
	InputSchema: map[string]interface{}{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type":    "object",
		"properties": map[string]interface{}{
			"file_path": map[string]interface{}{
				"type":        "string",
				"description": "The path to the file to modify.",
			},
			"old_string": map[string]interface{}{
				"type":        "string",
				"description": "The exact literal text to replace. Must match exactly including whitespace.",
			},
			"new_string": map[string]interface{}{
				"type":        "string",
				"description": "The exact literal text to replace 'old_string' with.",
			},
			"allow_multiple": map[string]interface{}{
				"type":        []interface{}{"boolean", "null"},
				"description": "Optional: If true, replace all occurrences of 'old_string'. Defaults to false.",
			},
			"instruction": map[string]interface{}{
				"type":        []interface{}{"string", "null"},
				"description": "Optional: A brief description of the change.",
			},
			"encoding": map[string]interface{}{
				"type":        []interface{}{"string", "null"},
				"description": "Optional: The file encoding to use (utf-8, utf-16le, utf-16be, gbk, gb2312, gb18030, windows-1252, cp1252, iso-8859-1, latin1). Defaults to utf-8.",
			},
		},
		"required":             []string{"file_path", "old_string", "new_string"},
		"additionalProperties": false,
	},
}

// EditHandler implements precision editing via string replacement
func EditHandler(ctx context.Context, session api.Session, params json.RawMessage) (interface{}, error) {
	var p EditParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, typedErr(api.ErrInvalidParams, "invalid params: %v", err)
	}

	enc, err := resolveEncoding(p.Encoding)
	if err != nil {
		return nil, err
	}

	// Validate path against sandbox
	absPath, err := api.ValidatePath(p.FilePath)
	if err != nil {
		return nil, err
	}
	if err := session.CheckWrite(absPath); err != nil {
		return nil, err
	}

	if p.OldString == p.NewString {
		return nil, typedErr(api.ErrInvalidParams, "no changes to apply: old_string and new_string are identical")
	}

	f, err := os.Open(absPath)
	if err != nil {
		return nil, classifiedErr(err, "failed to read file %s: %v", p.FilePath, err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, classifiedErr(err, "failed to read file %s: %v", p.FilePath, err)
	}
	if info.IsDir() {
		f.Close()
		return nil, typedErr(api.ErrIsDirectory, "failed to read file %s: is a directory", p.FilePath)
	}
	if info.Size() > maxTextFileBytes {
		f.Close()
		return nil, typedErr(
			api.ErrTooLarge,
			"file is too large (%d bytes, max %d bytes); use shell tools for large files",
			info.Size(), maxTextFileBytes,
		)
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxTextFileBytes+1))
	f.Close()
	if err != nil {
		return nil, classifiedErr(err, "failed to read file %s: %v", p.FilePath, err)
	}
	if int64(len(raw)) > maxTextFileBytes {
		return nil, typedErr(
			api.ErrTooLarge,
			"file is too large (>%d bytes, max %d bytes); use shell tools for large files",
			maxTextFileBytes, maxTextFileBytes,
		)
	}

	decoded, err := decodeStrict(raw, enc)
	if err != nil {
		return nil, err
	}

	fileContent := string(decoded)
	count := strings.Count(fileContent, p.OldString)

	if count == 0 {
		return nil, typedErr(api.ErrInvalidParams, "could not find old_string in file. Ensure exact match including whitespace (if the file uses CRLF line endings, include \\r\\n in old_string)")
	}

	if count > 1 && !p.AllowMultiple {
		return nil, typedErr(api.ErrInvalidParams, "found %d occurrences of old_string. Please provide more context or set 'allow_multiple' to true", count)
	}

	// Perform replacement
	var newContent string
	if p.AllowMultiple {
		newContent = strings.ReplaceAll(fileContent, p.OldString, p.NewString)
	} else {
		newContent = strings.Replace(fileContent, p.OldString, p.NewString, 1)
	}

	encoded, err := encodeStrict(newContent, enc)
	if err != nil {
		return nil, err
	}

	// Atomic write back
	tmpPath := absPath + ".tmp"
	if err := os.WriteFile(tmpPath, encoded, 0644); err != nil {
		return nil, classifiedErr(err, "failed to write temp file for editing: %v", err)
	}

	if err := os.Rename(tmpPath, absPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, classifiedErr(err, "failed to commit edits: %v", err)
	}

	diffText, diffTruncated := buildUnifiedDiff(p.FilePath, fileContent, newContent)
	var extend *EditExtend
	if diffText != "" {
		extend = &EditExtend{
			Diff:          diffText,
			DiffTruncated: diffTruncated,
		}
	}

	return EditResult{
		FilePath: p.FilePath,
		Status:   "success",
		Message:  fmt.Sprintf("Successfully replaced %d occurrence(s)", count),
		Extend:   extend,
	}, nil
}
