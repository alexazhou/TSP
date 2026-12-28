# write_file

Create a new file or completely overwrite an existing file with provided content.

## When to Use

Use `write_file` to create a new file or replace a file's content in its entirety. To make targeted changes to part of a file without rewriting it, use [`edit`](./edit.md) instead.

## Request

```json
{
    "id": "1",
    "method": "tool",
    "tool": "write_file",
    "input": {
        "file_path": "src/config.go",
        "content": "package main\n\nconst DefaultPort = 8080\n"
    }
}
```

### Parameters

| Field | Type | Required | Description |
|---|---|---|---|
| `file_path` | `string` | **Yes** | Destination path. Subject to workspace sandbox. |
| `content` | `string` | **Yes** | Complete file content to write. Must be the full content — do not use placeholders like `// ... existing code ...`. |
| `encoding` | `string` \| `null` | No | File encoding. Default: `utf-8`. Supported: `utf-8` (`utf8`), `utf-16le`, `utf-16be`, `gbk` (`gb2312`), `gb18030`, `windows-1252` (`cp1252`), `iso-8859-1` (`latin1`). Bare `utf-16` is rejected. |

## Response

```json
{
    "id": "1",
    "type": "result",
    "result": {
        "file_path": "src/config.go",
        "written": 42,
        "__extend": {
            "diff": "--- a/src/config.go\n+++ b/src/config.go\n@@ -1,3 +1,4 @@\n...",
            "diff_stats": {"added": 2, "removed": 1, "hunks": 1, "context_lines": 3}
        }
    }
}
```

### Result Fields

| Field | Type | Description |
|---|---|---|
| `file_path` | `string` | The input path as provided. |
| `written` | `integer` | Number of encoded bytes written to disk. |
| `__extend` | `object` | **Optional** extension payload with the change as a standard unified diff (new files use `--- /dev/null`). Same fields, limits and trailing-newline semantics as [`edit`](./edit.md#extend); omitted when the new content equals the old content or when the previous content cannot be read. |

## Implementation Details

- **Atomic write:** The server writes to a `.tmp` file alongside the target and then renames it. This prevents partial writes from corrupting the destination file.
- **Parent directory creation:** Missing parent directories are created automatically (equivalent to `mkdir -p`).
- **File permissions:** Created files have mode `0644`.

## Safety Limits

| Limit | Value | Behavior on Exceed |
|---|---|---|
| Maximum written file size | 100 KB (102,400 bytes), measured on the **encoded bytes written to disk** (`written`), i.e. after applying `encoding` | Error `resource/too_large`; split the content or use multiple writes. For `utf-8` this is the UTF-8 byte length of `content`; for `utf-16le` / `utf-16be` ASCII content doubles on disk (≤ 51,200 chars fits); for `gbk` / `gb18030` / `latin1`, non-ASCII content usually shrinks, so `content` may exceed 100 KB as a UTF-8 string as long as the encoded bytes fit. |

## Error Cases

| Condition | Error code | Error message |
|---|---|---|
| Encoded content exceeds 100 KB (102,400 bytes after `encoding`) | `resource/too_large` | `content is too large (<N> bytes after <encoding> encoding). Maximum allowed is 102400 bytes...` |
| Path outside workspace | `security/sandbox_denied` | `security error: path "..." is outside of workdir root "..."` |
| Target path is an existing directory | `resource/is_directory` | `path is a directory: <path>` |
| Cannot create parent directory (a path component is a file) | `resource/not_found` | `failed to create directory <dir>: ... not a directory` |
| Cannot create parent directory (permission denied) | `security/os_denied` | `failed to create directory <dir>: ... permission denied` |
| Write failure (permission denied) | `security/os_denied` | `failed to write temporary file: ... permission denied` |
| Write failure (other) | `server/internal_error` | `failed to write temporary file: ...` / `failed to commit file write: ...` |
| Invalid / unsupported `encoding`, unencodable char, or invalid params | `protocol/invalid_params` | `unsupported encoding "<name>"...`, `cannot encode character '<c>' (U+XXXX) as <enc>`, or `invalid parameter "<name>": <details>` |

## Examples

### Create a new file

```json
{
    "id": "1",
    "method": "tool",
    "tool": "write_file",
    "input": {
        "file_path": "scripts/deploy.sh",
        "content": "#!/bin/bash\nset -e\necho 'Deploying...'\n"
    }
}
```

### Overwrite an existing file (creates parent dirs if missing)

```json
{
    "id": "2",
    "method": "tool",
    "tool": "write_file",
    "input": {
        "file_path": "config/app/production.json",
        "content": "{\"env\":\"production\",\"port\":443}\n"
    }
}
```
