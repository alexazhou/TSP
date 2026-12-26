# Built-in Tools Reference

gTSP ships with the following built-in tools. Each tool is registered as a TSP method and exposed in the schema output.

| Tool | Method | Category | Description |
|---|---|---|---|
| [list_dir](./list_dir.md) | `list_dir` | File System | List directory entries |
| [read_file](./read_file.md) | `read_file` | File System | Read file content with optional line range |
| [read_image](./read_image.md) | `read_image` | File System | Read an image file as base64 + metadata |
| [write_file](./write_file.md) | `write_file` | File System | Create or overwrite a file |
| [edit](./edit.md) | `edit` | File System | Exact string replacement within a file |
| [grep_search](./grep_search.md) | `grep_search` | Search | Search file contents by regex |
| [glob](./glob.md) | `glob` | Search | Find files by glob pattern |
| [execute_bash](./execute_bash.md) | `execute_bash` | Shell | Execute a shell command |
| [process_output](./process_output.md) | `process_output` | Process | Retrieve output from a background process |
| [process_stop](./process_stop.md) | `process_stop` | Process | Terminate a background process |
| [process_list](./process_list.md) | `process_list` | Process | List all currently running background processes |

## Common Conventions

### Path Parameters

All tools that accept file paths enforce the [workspace sandbox](../Protocol.md#5-security-model). Paths may be:

- **Relative** — resolved relative to the workspace root.
- **Absolute** — must fall within the workspace root.

### Error Handling

All tools return an [Error Response](../Protocol.md#26-error-response) on failure. Common error codes (each tool's full list is in its own `Error Cases` section):

| Condition | Error code | Error message |
|---|---|---|
| Path outside workspace | `security/sandbox_denied` | `security error: path "..." is outside of workdir root "..."` |
| Path component is not a directory | `resource/not_found` | `path component is not a directory: <non-dir path> (requested path: <absolute path>)` — a middle segment of the path is a regular file, not a directory |
| Parent directory not found | `resource/not_found` | `parent directory not found: <first-missing-dir> (requested path: <absolute path>)` — `<first-missing-dir>` is the first directory, walking down from the path root, that does not exist |
| File not found (directory exists) | `resource/not_found` | `file not found: <path> (directory exists: <dir>)` |
| Path is a directory | `resource/is_directory` | `path is a directory: <path>` |
| File is binary | `resource/unsupported_format` | `file appears to be binary and cannot be read as text` |
| OS-level permission denied | `security/os_denied` | `... permission denied` |
| Parameter validation failed | `protocol/invalid_params` | `invalid parameter "<name>": <details>` (or `missing required parameter "<name>"` / `unknown parameter "<name>"`) |

`server/internal_error` is reserved for **unexpected** server-side failures (e.g. an OS I/O error that cannot be classified, or failure to launch the shell). Failures caused by the request's parameter values or the current state of the target file — such as `edit` not finding `old_string`, an invalid regex/glob pattern, or a `start_line` beyond EOF — are expected tool failures and use `protocol/invalid_params` (or the matching `resource/*` / `security/*` code) instead.

### Schema Format

The `input_schema` of each tool follows [JSON Schema draft 2020-12](https://json-schema.org/specification.html). The schema can be retrieved via:

```sh
./gtsp schema
```

### Type Notation in This Reference

The tables below describe types in prose, not as raw JSON Schema. Three conventions matter:

- `integer | null`, `string | null`, … — the actual schema declares a type union `["integer","null"]`. For **parameters** this means the field is optional and may be sent as `null` (equivalent to omitting it); for **results** it means the value may be `null` in the stated conditions.
- `string[]` — a JSON array of strings.
- **Every optional parameter in these tables is nullable.** `string | null`, `boolean | null`, `string[] | null` are all the same mechanism as above; an optional row never means "must be a string and nothing else". Integer columns are no different — they merely carry the extra `x-gtsp-strict-integer` keyword.

### Integer Parameters

Integer parameters carry the gtsp extension keyword `"x-gtsp-strict-integer": true` (an extension, ignored by standard validators), which guarantees that the handler receives a decimal integer literal within the platform `int` range. An equal value written as a decimal or exponent form is **converted losslessly before validation** — `2.0`, `2.000` and `2e0` reach the handler as `2`, and `1.5e1` as `15` — while non-integral (`2.5`, `2.0000000000000001`), non-numeric (`"2"`, `true`) and out-of-range values are rejected with `protocol/invalid_params`. See [Protocol §4.2.1](../Protocol.md#421-parameter-validation) for the exact rules and error texts.

### Number Processing Budget

Before schema validation, every JSON number in `input` is checked against a processing budget: **literal length ≤ 4096 characters** and **|exponent| ≤ 1024**. Exceeding either rejects the request with `protocol/invalid_params` and the tool does not run. This applies to all numbers regardless of field type or position (plain field, `anyOf`/`oneOf` branch, array element). Ordinary notation such as `1e3` or `2.5e-3` is unaffected; only inputs that cannot be processed in bounded time (e.g. `1e1000000000`) are rejected. See [Protocol §4.2.1](../Protocol.md#421-parameter-validation).
