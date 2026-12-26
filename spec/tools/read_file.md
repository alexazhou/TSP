# read_file

Read the content of a text file, with optional line-range selection.

## When to Use

Use `read_file` to inspect the content of a known file. For large files, use `start_line` / `end_line` to read specific sections. To search across many files without reading each one, use [`grep_search`](./grep_search.md) instead.

The returned `content` is line-numbered: each line is prefixed with its 1-based file line number (e.g. `"   12│code"`), so the model can reference specific lines when reasoning or when preparing an [`edit`](./edit.md) call.

## Request

```json
{
    "id": "1",
    "method": "tool",
    "tool": "read_file",
    "input": {
        "file_path": "src/main.go",
        "start_line": 1,
        "end_line": 50
    }
}
```

### Parameters

| Field | Type | Required | Description |
|---|---|---|---|
| `file_path` | `string` | **Yes** | Path to the file to read. Subject to workspace sandbox. |
| `start_line` | `integer` \| `null` | No | 1-based line number to start reading from. Default: `1`. |
| `end_line` | `integer` \| `null` | No | 1-based line number to stop reading at (inclusive). Default: end of file, capped at `start_line + 499`. |
| `encoding` | `string` \| `null` | No | File encoding. Default: `utf-8`. Supported: `utf-8` (`utf8`), `utf-16le`, `utf-16be`, `gbk` (`gb2312`), `gb18030`, `windows-1252` (`cp1252`), `iso-8859-1` (`latin1`). Bare `utf-16` is rejected. |

> **Integer parameters** (`integer | null`): an exactly equal decimal or exponent form (`2.0`, `2e0`, `1.5e1`) is converted losslessly before validation and the tool receives the integer; non-integral values (`2.5`) and out-of-range values are rejected. See [Protocol §4.2.1](../Protocol.md#421-parameter-validation).

## Response

```json
{
    "id": "1",
    "type": "result",
    "result": {
        "file_path": "src/main.go",
        "content": "   1│package main\n   2│\n   3│import (\n   4│    \"fmt\"\n",
        "total_lines": 171,
        "start_line": 1,
        "end_line": 50,
        "encoding": "utf-8"
    }
}
```

### Result Fields

| Field | Type | Description |
|---|---|---|
| `file_path` | `string` | The input path as provided. |
| `content` | `string` | The file content for the requested line range. Each line is prefixed with its 1-based file line number in `%4d│` format (e.g. `"   12│code"`), so the model can reference specific lines. |
| `total_lines` | `integer` | Total number of lines in the file. |
| `start_line` | `integer` | Actual start line returned. |
| `end_line` | `integer` | Actual last line returned: the last line present in `content`. When the 500-line per-call cap or the full-read byte cap stops collection before EOF, `total_lines` still reports the whole file's line count while `end_line` is the last line actually returned (e.g. a 600-line file read in full returns lines 1–500 with `end_line: 500`, `total_lines: 600`). |
| `truncated` | `boolean` | `true` when the file exceeded the full-read size limit (25 KB) or any returned line exceeded 2000 characters. Omitted when `false`. |
| `encoding` | `string` | Normalized encoding name used to decode the file (e.g. `"utf-8"`, `"gbk"`). |

> **Note for `edit`**: the line-number prefix is for reference only. When using the [`edit`](./edit.md) tool, provide the exact text **without** the prefix.

> **Truncation**: a full read (no `start_line`/`end_line`) of a file larger than 25 KB returns only the first ~1 KB of `content` (aligned to UTF-8 rune boundaries), sets `truncated: true`, and appends a notice with the raw file size (`info.Size()`). Use `start_line`/`end_line` or [`grep_search`](./grep_search.md) to page through large files. In non-full-truncated reads, individual lines exceeding 2000 Unicode characters are truncated at rune boundaries with `... [line truncated: first 2000 of N chars shown]` and `truncated: true`.

## Safety Limits

| Limit | Value | Behavior on Exceed |
|---|---|---|
| Max file size | 16 MB | Rejected with `resource/too_large` (use `grep_search` or shell tools) |
| Full-read file size | 25 KB | Truncated to the first ~1 KB (rune-aligned), sets `truncated: true` |
| Max line length | 2000 chars | Truncated to first 2000 Unicode characters, sets `truncated: true` |
| Max lines per call | 500 lines | Silently capped (use `start_line`/`end_line` to page); `total_lines` reports the full line count and `end_line` the last line actually returned |
| Encoding & binary files | Strict | UTF-8 path checks first 512 B for binary NUL/invalid bytes and validates full-file UTF-8; non-UTF-8 paths require lossless round-trip decoding |

## Error Cases

| Condition | Error code | Error message |
|---|---|---|
| Path component is not a directory | `resource/not_found` | `path component is not a directory: <non-dir path> (requested path: <absolute path>)` — a middle segment of the path is a regular file, not a directory |
| Parent directory not found | `resource/not_found` | `parent directory not found: <first-missing-dir> (requested path: <absolute path>)` — `<first-missing-dir>` is the first directory, walking down from the path root, that does not exist |
| File not found (directory exists) | `resource/not_found` | `file not found: <path> (directory exists: <dir>)` |
| Path is a directory | `resource/is_directory` | `path is a directory: <path>` |
| File exceeds 16 MB | `resource/too_large` | `file is too large (<N> bytes, max 16777216 bytes); use 'grep_search' or shell tools instead` |
| File is binary (UTF-8 path) | `resource/unsupported_format` | `file appears to be binary and cannot be read as text` |
| Invalid UTF-8 or non-round-trip encoding | `resource/unsupported_format` | `file is not valid utf-8...` / `file cannot be losslessly decoded as <enc>...` |
| `start_line` beyond EOF | `protocol/invalid_params` | `start_line (<N>) is beyond total lines (<M>)` |
| Path outside workspace | `security/sandbox_denied` | `security error: path "..." is outside of workdir root "..."` |
| Permission denied | `security/os_denied` | `error opening file: ... permission denied` |
| Invalid / unsupported `encoding` or params | `protocol/invalid_params` | `unsupported encoding "<name>"...` or `invalid parameter "<name>": <details>` |

## Examples

### Read an entire (small) file

```json
{"id":"1","method":"tool","tool":"read_file","input":{"file_path":"go.mod"}}
```

### Read lines 100–150 of a large file

```json
{"id":"2","method":"tool","tool":"read_file","input":{"file_path":"src/main.go","start_line":100,"end_line":150}}
```
