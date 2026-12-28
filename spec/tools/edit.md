# edit

Perform a precise string replacement within a file.

## When to Use

Use `edit` to make surgical changes to a specific part of a file without rewriting the entire content. This is preferable to [`write_file`](./write_file.md) when modifying a small section of a large file.

The replacement is **exact** — `old_string` must match the file content character-for-character, including whitespace and line endings.

## Request

```json
{
    "id": "1",
    "method": "tool",
    "tool": "edit",
    "input": {
        "file_path": "src/main.go",
        "old_string": "const Version = \"v0.1.0\"",
        "new_string": "const Version = \"v0.2.0\""
    }
}
```

### Parameters

| Field | Type | Required | Description |
|---|---|---|---|
| `file_path` | `string` | **Yes** | Path to the file to modify. Subject to workspace sandbox. |
| `old_string` | `string` | **Yes** | The exact literal text to find and replace. Whitespace is significant. |
| `new_string` | `string` | **Yes** | The replacement text. May be empty string to delete `old_string`. |
| `allow_multiple` | `boolean` \| `null` | No | If `true`, replace all occurrences. Default: `false` — fails if more than one occurrence is found. |
| `instruction` | `string` \| `null` | No | Optional human-readable description of the change (for logging). |
| `encoding` | `string` \| `null` | No | File encoding. Default: `utf-8`. Supported: `utf-8` (`utf8`), `utf-16le`, `utf-16be`, `gbk` (`gb2312`), `gb18030`, `windows-1252` (`cp1252`), `iso-8859-1` (`latin1`). Bare `utf-16` is rejected. |

## Response

```json
{
    "id": "1",
    "type": "result",
    "result": {
        "file_path": "src/main.go",
        "status": "success",
        "message": "Successfully replaced 1 occurrence(s)",
        "__extend": {
            "diff": "--- a/src/main.go\n+++ b/src/main.go\n@@ -3,7 +3,7 @@\n...",
            "diff_stats": {"added": 1, "removed": 1, "hunks": 1, "context_lines": 3}
        }
    }
}
```

### Result Fields

| Field | Type | Description |
|---|---|---|
| `file_path` | `string` | The input path as provided. |
| `status` | `string` | Always `"success"` on a successful edit. |
| `message` | `string` | Human-readable summary, e.g. `"Successfully replaced 2 occurrence(s)"`. |
| `__extend` | `object` | **Optional** extension payload, currently carrying the rendered change as a standard unified diff — see [`__extend`](#extend) below. Clients targeted at LLMs strip it so the model does not see it; front-ends read it to render the change. |

### `__extend`

`__extend` is an **extension carrier**: the core result fields above never change shape, and any
unknown key here may be ignored. It is omitted entirely when there is nothing to report (for
example when the replacement produced no textual change).

| Field | Type | Description |
|---|---|---|
| `diff` | `string` | Standard **unified diff** of the change (`--- a/<file_path>` / `+++ b/<file_path>`, `@@ -l,s +l,s @@` hunks, 3 lines of context, `\ No newline at end of file` where applicable). Absolute `file_path` values are emitted verbatim **without** the `a/` `b/` prefixes. |
| `diff_stats` | `object` | `{added, removed, hunks, context_lines}` computed on the **full** diff, so it stays correct even when `diff` is truncated. |
| `diff_truncated` | `boolean` | Present (`true`) when `diff` hit the 16 KB / 400 line budget and was cut at a line boundary; a trailing `... (N bytes omitted) ...` marker is appended. |
| `diff_omitted` | `string` | Present when no diff could be produced: `binary` (NUL byte in the first 8 KB), `non_utf8`, or `too_large` (either side > 1 MB). |

Notes:

- The diff text is **always LF**; CRLF line endings are stripped in the diff only (the file on disk is
  untouched). Applying such a patch reproduces the *LF view* of the new content.
- **The trailing newline is part of a line's identity.** A text that ends with `\n` and the same text
  at end-of-file without `\n` are different lines, so a change that only adds/removes the final
  newline yields a real hunk whose last line appears as a `-`/`+` pair (exactly what `git diff`
  does). Context lines are always byte-identical on both sides, so `\ No newline at end of file`
  never follows a context line.
- Generating the diff never affects the edit itself: if it cannot be produced, the tool still returns
  `status: "success"` and simply omits `diff` (with `diff_omitted` explaining why).

## Implementation Details

- **Atomic write:** The edited content is written to a `.tmp` file and then renamed, preventing corruption on failure.
- **Uniqueness check:** By default, the tool counts occurrences of `old_string` before replacing. If multiple are found and `allow_multiple` is `false`, the request is rejected — this prevents accidental mass changes.
- **Strict encoding & BOM/CRLF preservation:** Files up to 16 MB are decoded strictly (valid UTF-8 or lossless round-trip in the specified `encoding`), edited in Unicode, and re-encoded strictly before writing. Existing BOM and line endings (`\r\n` vs `\n`) are preserved.

## Error Cases

| Condition | Error code | Error message |
|---|---|---|
| `old_string` not found | `protocol/invalid_params` | `could not find old_string in file. Ensure exact match including whitespace (if the file uses CRLF line endings, include \r\n in old_string)` |
| `old_string` found multiple times (and `allow_multiple` is false) | `protocol/invalid_params` | `found <N> occurrences of old_string. Please provide more context or set 'allow_multiple' to true` |
| `old_string` equals `new_string` | `protocol/invalid_params` | `no changes to apply: old_string and new_string are identical` |
| File not found | `resource/not_found` | `failed to read file <path>: ...` |
| Path is a directory | `resource/is_directory` | `failed to read file <path>: is a directory` |
| File exceeds 16 MB | `resource/too_large` | `file is too large (<N> bytes, max 16777216 bytes); use shell tools for large files` |
| Invalid UTF-8 or non-round-trip encoding | `resource/unsupported_format` | `file is not valid utf-8...` / `file cannot be losslessly decoded as <enc>...` |
| Permission denied | `security/os_denied` | `failed to read file <path>: ... permission denied` |
| Path outside workspace | `security/sandbox_denied` | `security error: path "..." is outside of workdir root "..."` |
| Invalid / unsupported `encoding`, unencodable char, or invalid params | `protocol/invalid_params` | `unsupported encoding "<name>"...`, `cannot encode character '<c>' (U+XXXX) as <enc>`, or `invalid parameter "<name>": <details>` |

## Examples

### Rename a function

```json
{
    "id": "1",
    "method": "tool",
    "tool": "edit",
    "input": {
        "file_path": "src/api/dispatcher.go",
        "old_string": "func (d *Dispatcher) HandleRequest(",
        "new_string": "func (d *Dispatcher) Dispatch("
    }
}
```

### Replace all occurrences of a string (rename variable)

```json
{
    "id": "2",
    "method": "tool",
    "tool": "edit",
    "input": {
        "file_path": "src/main.go",
        "old_string": "oldVarName",
        "new_string": "newVarName",
        "allow_multiple": true
    }
}
```

### Delete a line by replacing with empty string

```json
{
    "id": "3",
    "method": "tool",
    "tool": "edit",
    "input": {
        "file_path": "config.json",
        "old_string": "    \"debug\": true,\n",
        "new_string": ""
    }
}
```
