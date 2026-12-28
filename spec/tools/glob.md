# glob

Find files by name pattern using glob syntax.

## When to Use

Use `glob` when you know the naming convention of the files you're looking for (e.g., "all Go test files", "all TypeScript files under `src/`"). For searching by file *content*, use [`grep_search`](./grep_search.md).

## Request

```json
{
    "id": "1",
    "method": "tool",
    "tool": "glob",
    "input": {
        "pattern": "src/**/*.go",
        "path": "."
    }
}
```

### Parameters

| Field | Type | Required | Description |
|---|---|---|---|
| `pattern` | `string` | **Yes** | A glob pattern relative to `path`. Supports `*`, `**`, `?`, and `{a,b}` syntax. |
| `path` | `string` \| `null` | No | Base directory to search within. Default: workspace root. Subject to workspace sandbox. Returned matches are relative to this directory. |
| `case_sensitive` | `boolean` \| `null` | No | Whether pattern matching is case-sensitive. Default: `false`. |

### Glob Pattern Syntax

| Pattern | Description |
|---|---|
| `*` | Matches any sequence of non-separator characters |
| `**` | Matches any sequence of characters including path separators (recursive) |
| `?` | Matches exactly one non-separator character |
| `[abc]` | Matches any character in the set |
| `{a,b}` | Matches either `a` or `b` |

**Examples:** `*.go`, `**/*.test.ts`, `src/**/*.{js,ts}`, `cmd/*/main.go`

## Response

```json
{
    "id": "1",
    "type": "result",
    "result": {
        "matches": [
            "src/main.go",
            "src/api/dispatcher.go",
            "src/tools/read_file.go"
        ],
        "truncated": true
    }
}
```

The result is an object with `matches` — an array of file paths **relative to the `path` argument** (`path` defaults to the workspace root, so paths are relative to it) — or an empty array `[]` if no files match. Paths are never absolute; a pattern that walks outside `path` yields a relative path containing `..` (e.g. `../main.go`). This matches the `path` convention of [`list_dir`](./list_dir.md) and keeps results independent of where the workspace is mounted.

### Output Caps

Results are sorted by modification time (newest first) and capped: at most **200** matches, and the whole serialized result stays under **5KB**. When hits are cut off by either cap, the response carries `"truncated": true` (the field is omitted when the result is complete). Narrow the `pattern` or `path` to see the rest.

### Ignored Files

The **top-level `.gitignore`** of the search directory (the `path` argument, or the working directory when `path` is omitted) is honored: files it ignores never appear in `matches`, and directories it ignores are not descended into. Standard `.gitignore` semantics apply — comments and blank lines, trailing `/` for directory-only rules, `*` / `?` / `**`, leading `!` to re-include, and the last matching rule wins (a file cannot be re-included while its parent directory is ignored). Only that single `.gitignore` is read: nested `.gitignore` files, `.git/info/exclude` and the global `core.excludesFile` are not consulted. Ignored files are excluded before the output caps are applied, so they do not consume the 200-match / 5KB budget.

**Always skipped — `.git`:** `.git` directories are always skipped regardless of `.gitignore` (matching `list_dir` / `grep_search`): files under any `.git` directory are never returned, and a `path` that points inside a `.git` directory yields no matches. No other hard-coded directories (e.g. `node_modules`, `dist`, `build`) are skipped by `glob`.

Ordering: matches are sorted by **file modification time, newest first** (not lexicographic), so the element order is meaningful — do not re-sort if you rely on "most recently changed first".

## Error Cases

| Condition | Error code | Error message |
|---|---|---|
| Invalid glob syntax | `protocol/invalid_params` | `invalid glob pattern: ...` |
| `path` does not exist | `resource/not_found` | `path not found: /absolute/path` |
| `path` outside workspace | `security/sandbox_denied` | `security error: path "..." is outside of workdir root "..."` |
| Invalid parameters | `protocol/invalid_params` | `invalid parameter "<name>": <details>` (or `missing required parameter "<name>"` / `unknown parameter "<name>"`) |

## Examples

### Find all Go source files

```json
{"id":"1","method":"tool","tool":"glob","input":{"pattern":"**/*.go"}}
```

### Find all test files under `test/`

```json
{"id":"2","method":"tool","tool":"glob","input":{"pattern":"*_test.go","path":"test"}}
```

### Find all config files at any depth

```json
{"id":"3","method":"tool","tool":"glob","input":{"pattern":"**/*.{json,yaml,toml}"}}
```
