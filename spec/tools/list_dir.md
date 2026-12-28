# list_dir

List the contents of a directory, with optional recursive traversal.

## When to Use

Use `list_dir` when you need to understand the structure of a directory or locate files within a known path. For pattern-based file searching across the entire workspace, prefer [`glob`](./glob.md).

## Request

```json
{
    "id": "1",
    "method": "tool",
    "tool": "list_dir",
    "input": {
        "dir_path": "src",
        "recursive": true,
        "depth": 2
    }
}
```

### Parameters

| Field | Type | Required | Description |
|---|---|---|---|
| `dir_path` | `string` | **Yes** | Path to the directory to list. Subject to workspace sandbox. |
| `recursive` | `boolean` \| `null` | No | Whether to list subdirectories recursively. Default: `false`. |
| `depth` | `integer` \| `null` | No | Maximum recursion depth. `0` means current directory only. Default: `0`. When `recursive` is `true` and `depth` is unset or `0`, defaults to `1`. |
| `limit` | `integer` \| `null` | No | Maximum number of entries to return. Default: `50`. Maximum allowed value: `200`. Values above `200` are clamped to `200`. Increase it when the response reports `truncated: true`. |
| `ignore_patterns` | `string[]` \| `null` | No | Additional glob patterns to skip (e.g., `["*.tmp", "node_modules"]`). |

> **Integer parameters** (`integer | null`): an exactly equal decimal or exponent form (`2.0`, `2e0`, `1.5e1`) is converted losslessly before validation and the tool receives the integer; non-integral values (`2.5`) and out-of-range values are rejected. See [Protocol §4.2.1](../Protocol.md#421-parameter-validation).

**Always ignored:** `.git`, `.DS_Store`

**Also ignored — top-level `.gitignore`:** entries matched by the `.gitignore` in `dir_path` are omitted from `items` entirely (not even listed as hidden), and matching directories are not descended into when `recursive` is `true`. Standard `.gitignore` semantics apply — comments and blank lines, trailing `/` for directory-only rules, `*` / `?` / `**`, leading `!` to re-include, and the last matching rule wins (a file cannot be re-included while its parent directory is ignored). Only that single `.gitignore` is read: nested `.gitignore` files, `.git/info/exclude` and the global `core.excludesFile` are not consulted.

## Response

```json
{
    "id": "1",
    "type": "result",
    "result": {
        "dir_path": "/workspace/src",
        "items": [
            {
                "name": "main.go",
                "path": "main.go",
                "is_dir": false,
                "size": 4096,
                "mod_time": "2024-01-15T10:30:00Z",
                "type": "file"
            },
            {
                "name": "tools",
                "path": "tools",
                "is_dir": true,
                "size": 128,
                "mod_time": "2024-01-15T09:00:00Z",
                "type": "dir"
            }
        ]
    }
}
```

### Result Fields

| Field | Type | Description |
|---|---|---|
| `dir_path` | `string` | The resolved absolute path of the listed directory. |
| `items` | `FileInfo[]` | Array of entries. |

### FileInfo Object

| Field | Type | Description |
|---|---|---|
| `name` | `string` | Entry name (filename or directory name). |
| `path` | `string` | Path relative to the listed `dir_path`. |
| `is_dir` | `boolean` | `true` if this entry is a directory. |
| `size` | `integer` | File size in bytes. For directories, this is the directory entry size. |
| `mod_time` | `string` | Last modification time in RFC 3339 format (e.g., `"2024-01-15T10:30:00Z"`). |
| `type` | `string` | One of `"file"`, `"dir"`, or `"symlink"`. |

## Error Cases

| Condition | Error code | Error message |
|---|---|---|
| Directory does not exist | `resource/not_found` | `directory not found: <path>` |
| Path outside workspace | `security/sandbox_denied` | `security error: path "..." is outside of workdir root "..."` |
| Permission denied | `security/os_denied` | `error accessing directory: ...` |
| Invalid parameters | `protocol/invalid_params` | `invalid parameter "<name>": <details>` (or `missing required parameter "<name>"` / `unknown parameter "<name>"`) |

## Examples

### List current directory (flat)

```json
{"id":"1","method":"tool","tool":"list_dir","input":{"dir_path":"."}}
```

### Recursive listing up to 3 levels deep

```json
{"id":"2","method":"tool","tool":"list_dir","input":{"dir_path":".","recursive":true,"depth":3}}
```

### List and ignore build artifacts

```json
{"id":"3","method":"tool","tool":"list_dir","input":{"dir_path":".","ignore_patterns":["*.o","dist","build"]}}
```
