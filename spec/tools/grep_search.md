# grep_search

Search file contents using a regular expression or literal string pattern.

## When to Use

Use `grep_search` to find where a symbol, string, or pattern appears across many files without reading each one individually. It is the primary tool for code exploration and cross-file navigation.

For finding files by name rather than content, use [`glob`](./glob.md).

> [!NOTE]
> Common build, dependency, and version control directories (e.g., `.git`, `node_modules`, `dist`, `build`, `.venv`) and binary/media/document file types are automatically excluded to improve performance and reduce noise.

## Request

```json
{
    "id": "1",
    "method": "tool",
    "tool": "grep_search",
    "input": {
        "pattern": "func\\s+New\\w+",
        "path": "src",
        "include_pattern": "*.go",
        "context": 2
    }
}
```

### Parameters

| Field | Type | Required | Description |
|---|---|---|---|
| `pattern` | `string` | **Yes** | The search pattern. Interpreted as a Go regular expression unless `fixed_strings` is `true`. |
| `path` | `string` \| `null` | No | Subdirectory to search within. Default: workspace root (`.`). Subject to workspace sandbox. Returned match paths are relative to this directory. |
| `include_pattern` | `string` \| `null` | No | Glob pattern to restrict which files are searched (e.g., `"*.go"`, `"*.{ts,tsx}"`, `"src/**/*.ts"`). Supports braces (`{a,b}`) and `**`. Patterns without `/` match the filename; patterns containing `/` match the path relative to `path`. |
| `exclude_pattern` | `string` \| `null` | No | Glob pattern to exclude files or paths (e.g., `"*_test.go"`, `"*.{min.js,map}"`, `"dist/**"`). Supports braces (`{a,b}`) and `**`. Patterns without `/` match the filename; patterns containing `/` match the path relative to `path`. |
| `fixed_strings` | `boolean` \| `null` | No | Treat `pattern` as a literal string (no regex). Default: `false`. |
| `case_sensitive` | `boolean` \| `null` | No | Whether the match is case-sensitive. Default: `false` (case-insensitive). |
| `context` | `integer` \| `null` | No | Number of lines to include before and after each match. Default: `0`. |
| `total_max_matches` | `integer` \| `null` | No | Maximum total matches to return across all files. Default: `100`. |
| `max_matches_per_file` | `integer` \| `null` | No | Maximum matches to return per file. Default: `10`. |

> **Integer parameters** (`integer | null`): an exactly equal decimal or exponent form (`2.0`, `2e0`, `1.5e1`) is converted losslessly before validation and the tool receives the integer; non-integral values (`2.5`) and out-of-range values are rejected. See [Protocol §4.2.1](../Protocol.md#421-parameter-validation).

**Always skipped directories:** `.git/`, `.hg/`, `.svn/`, `node_modules/`, `__pycache__/`, `.venv/`, `venv/`, `.tox/`, `dist/`, `build/`, `.idea/`, `.vscode/`

**Also skipped — top-level `.gitignore`:** files and directories matched by the `.gitignore` in `path` produce no matches, and matching directories are not descended into. Standard `.gitignore` semantics apply — comments and blank lines, trailing `/` for directory-only rules, `*` / `?` / `**`, leading `!` to re-include, and the last matching rule wins (a file cannot be re-included while its parent directory is ignored). Only that single `.gitignore` is read: nested `.gitignore` files, `.git/info/exclude` and the global `core.excludesFile` are not consulted.

**Always skipped file types:** compiled/binary artifacts (`.pyc`, `.class`, `.o`, `.so`, `.exe`, …), archives (`.zip`, `.tar`, `.gz`, …), media (`.png`, `.jpg`, `.mp4`, …), documents (`.pdf`, `.docx`, …)

## Response

```json
{
    "id": "1",
    "type": "result",
    "result": {
        "matches": [
            {
                "file_path": "src/api/dispatcher.go",
                "line_number": 22,
                "content": "func NewDispatcher() *Dispatcher {",
                "context": [
                    "// NewDispatcher creates a new RPC dispatcher",
                    "func NewDispatcher() *Dispatcher {"
                ]
            }
        ],
        "truncated": false
    }
}
```

### Result Fields

| Field | Type | Description |
|---|---|---|
| `matches` | `MatchInfo[]` | Array of matching lines. |
| `truncated` | `boolean` | `true` if the results are incomplete: cut short by `total_max_matches`, cut short by the 20 KB total response size limit, or a file could not be opened or fully read. Narrow your search if this is `true`. Replacing a long line with an omission placeholder does not by itself set `truncated`. |

### MatchInfo Object

| Field | Type | Description |
|---|---|---|
| `file_path` | `string` | Path to the file containing the match, **relative to the `path` argument** (`path` defaults to the workspace root, so paths are relative to it). Never absolute. |
| `line_number` | `integer` | 1-based line number of the match. |
| `content` | `string` | The matching line text. If the line is longer than 2000 characters, it is replaced with `[Omitted long matching line]`. |
| `context` | `string[]` | Surrounding lines (only present when `context > 0`), including the matching line itself. A line longer than 2000 characters is replaced with `[Omitted long context line]`, or with `[Omitted long matching line]` if that line itself matches the pattern. |

## Safety Limits

| Limit | Default | Override |
|---|---|---|
| Max total matches | 100 | `total_max_matches` parameter |
| Max matches per file | 10 | `max_matches_per_file` parameter |
| Max line length | 2000 characters | Not configurable. Longer lines are still searched in full, but are replaced in the result by an omission placeholder (see below). |
| Max total response size | 20 KB (20480 bytes) | Not configurable. Measured as the byte size of the result JSON. |

**Long lines:** line length is counted in Unicode characters. A line of exactly 2000 characters is returned as is. A longer matching line is replaced entirely by `[Omitted long matching line]`; a longer context line is replaced entirely by `[Omitted long context line]`. If a long line that appears in `context` is itself a match, it uses `[Omitted long matching line]`. Lines of any length are searched, and a long line does not cause matches from the same file to be dropped.

**Unreadable files:** if a file cannot be opened or cannot be read completely, the matches already found in that file and in other files are still returned, and `truncated` is `true`.

When `truncated` is `true`, increase these limits or narrow the search with `path` or `include_pattern`.

## Error Cases

| Condition | Error code | Error message |
|---|---|---|
| Invalid regex | `protocol/invalid_params` | `invalid regex: <details>` |
| `path` does not exist | `resource/not_found` | `path not found: /absolute/path` |
| `path` outside workspace | `security/sandbox_denied` | `security error: path "..." is outside of workdir root "..."` |
| Invalid parameters | `protocol/invalid_params` | `invalid parameter "<name>": <details>` (or `missing required parameter "<name>"` / `unknown parameter "<name>"`) |

## Examples

### Find all usages of a function

```json
{"id":"1","method":"tool","tool":"grep_search","input":{"pattern":"ValidatePath","include_pattern":"*.go"}}
```

### Case-sensitive literal string search

```json
{"id":"2","method":"tool","tool":"grep_search","input":{"pattern":"TODO","fixed_strings":true,"case_sensitive":true}}
```

### Find struct definitions with surrounding context

```json
{"id":"3","method":"tool","tool":"grep_search","input":{"pattern":"^type \\w+ struct","include_pattern":"*.go","context":3}}
```
