# process_output

Retrieve output from a background process, incrementally or from the tail, and check whether it has finished.

## When to Use

Use `process_output` after receiving a `process_id` from `execute_bash`. Three ways to use it:

- **Poll for completion / new output**: `block: false` + the `stdout_offset` / `stderr_offset` you got last time (they are *committed* byte positions: bytes finalized by a newline or by the EOF flush).
- **Wait for the process (and its surviving descendants) to finish**: `block: true` with a `timeout`.
- **Just look at the latest result**: no output parameters — the default mode returns the **tail** of each stream.

**Where `process_id` comes from** (three sources, all from `execute_bash`):

1. `run_in_background: true` — started in the background immediately;
2. `task_timeout` expiry with `timeout_action: "background"` (the default) — promoted to background;
3. **handover**: a synchronous command whose main shell exited but whose descendant processes are still alive. The result then carries `process_id`, `leftover_processes` and a `message`.

A command that completes synchronously **without** surviving descendants produces no `process_id`.

**Lifecycle and scope:**

- Process IDs are opaque strings (shape `proc_1`; never parse them) and are only valid while the TSP server session is active. They are lost on server restart.
- `GlobalProcessRegistry.Get` does **not** validate the session, so any client that knows an ID can read it.
- A reaper runs every 5 minutes and removes entries whose **main shell exited more than 30 minutes ago** *and* that currently have **no surviving descendants** (`gtsp/src/api/process.go:674-704`). The 30-minute clock starts when the **main shell** exits (`doneAt`, set at `cmd.Wait()` return, `:597`) — **not** when the last descendant dies. Consequence: an entry whose descendants outlive the main shell by 40 minutes is removed on the **very next tick** after they exit, with no further wait. Entries with live descendants are never auto-killed or auto-removed.
- When a WebSocket session closes, `KillSession` kills and removes that session's processes.

## Request

```json
{
    "id": "2",
    "method": "tool",
    "tool": "process_output",
    "input": {
        "process_id": "proc_1",
        "block": true,
        "timeout": 30000
    }
}
```

### Parameters

| Field | Type | Required | Default | Description |
|---|---|---|---|---|
| `process_id` | `string` | **Yes** | — | Opaque handle returned by `execute_bash` (background start, timeout promotion, or sync handover). |
| `block` | `boolean` \| `null` | No | `true` | If `true`, wait until the process exits **and its surviving descendants exit** (polled at 100 ms intervals) or the deadline expires. If `false`, return the current snapshot immediately; `timeout` is ignored. |
| `timeout` | `integer` \| `null` | No | `30000` | Maximum milliseconds to wait when `block: true`. Values `> 60000` are silently clamped to `60000`; values `<= 0` (including `0`) return immediately. This is an **absolute** deadline covering both the main process and the descendant wait — it is not restarted between stages. **Note:** the actual effective wait time is also limited by the client's transport request timeout (typically 30–65 s); if you need to wait longer, use `block: false` and poll repeatedly. |
| `stdout_offset` | `integer` \| `null` | No | `null` (tail mode) | Explicit incremental read start for stdout. `minimum: 0`. Omit it to get the default tail mode. |
| `stderr_offset` | `integer` \| `null` | No | `null` (tail mode) | Explicit incremental read start for stderr. `minimum: 0`. |
| `tail_lines` | `integer` \| `null` | No | `null` | Return at most the last N lines of **both** streams. `minimum: 1`, `maximum: 1000`; values `> 1000` are silently clamped to `1000`. **Mutually exclusive** with `stdout_offset` / `stderr_offset`. |
| `include_output` | `boolean` \| `null` | No | `true` | When `false`, no output is returned at all (zero-copy status read) and the cursors advance to the latest **finalized** position (`max(passed offset, committed bytes)`). Use `tail_lines`, or pass an earlier `*_offset`, afterwards to read the results. |

> **Integer parameters** (`integer | null`): an exactly equal decimal or exponent form (`2.0`, `2e0`, `1.5e1`) is converted losslessly before validation and the tool receives the integer; non-integral values (`2.5`) and out-of-range values are rejected. See [Protocol §4.2.1](../Protocol.md#421-parameter-validation).

## Response

```json
{
    "id": "2",
    "type": "result",
    "result": {
        "process_id": "proc_1",
        "stdout": "... (53248 bytes earlier output omitted/evicted) ...\nBUILD SUCCESS\n",
        "stderr": "",
        "running": false,
        "exit_code": 0,
        "truncated": true,
        "stdout_offset": 532480,
        "stderr_offset": 0,
        "stdout_pending_bytes": 0
    }
}
```

Handover / leftover example (main shell exited, a descendant is still alive):

```json
{
    "id": "3",
    "type": "result",
    "result": {
        "process_id": "proc_7",
        "stdout": "handed_over\n",
        "stderr": "",
        "running": true,
        "exit_code": null,
        "truncated": false,
        "stdout_offset": 12,
        "stderr_offset": 0,
        "leftover_processes": {
            "alive": 1,
            "tree": {
                "pid": 80331,
                "ppid": 80072,
                "command": "bash -c 'sleep 57 & echo child=$!'",
                "alive": false,
                "children": [
                    {"pid": 80332, "ppid": 1, "command": "sleep 57", "alive": true, "children": []}
                ]
            }
        }
    }
}
```

### Result Fields

| Field | Type | Description |
|---|---|---|
| `process_id` | `string` | Echoes the input `process_id`. |
| `stdout` / `stderr` | `string` | The truncated text of that stream (see [Output Limits](#output-limits)). May contain markers, so **`len(stdout)` is not the number of bytes it represents** — never derive a cursor from it. These are **text** fields: when the result is serialized, every invalid UTF-8 byte becomes U+FFFD, so do not use them to carry binary data (write a file and read it with `read_file`, or `base64`-encode it). The buffer itself never drops the stream's leading bytes, even when the first byte is a UTF-8 continuation byte. |
| `running` | `boolean` | `true` while the main process is alive **or** any surviving descendant is alive. |
| `exit_code` | `integer` \| `null` | Exit code, only when `running == false`. **`null`** while the main process is still running **and also** when the main process exited but descendants are still alive. |
| `truncated` | `boolean` | Stream-level completeness flag: `clipped \|\| stdout_overflow \|\| stderr_overflow`. It is **per stream, not per page**: in explicit `*_offset` mode the value is `*_offset_expired \|\| *_overflow`, so a page fetched from a still-retained offset of an **already overflowed** stream also reports `truncated: true`. The precise "the offset you passed was lost" signal is `*_offset_expired`. Walking a stream that never overflowed page by page keeps it `false` — use `has_more` to continue. |
| `stdout_offset` / `stderr_offset` | `integer` | Continuation cursors: bytes-absolute positions to pass back as `stdout_offset` / `stderr_offset` next call. Always present. |
| `stdout_overflow` / `stderr_overflow` | `boolean` | Present (omitempty) when that stream's ring buffer had to evict its oldest bytes; those bytes are gone for good. In a future Phase 2 file-backed buffer (`false` always) nothing is evicted. |
| `stdout_offset_expired` / `stderr_offset_expired` | `boolean` | Present (omitempty) when the `offset` you passed was already overwritten. **Even then, the returned `*_offset` is a valid new cursor — continue from it, do not reset to 0.** |
| `leftover_processes` | `object` | Present (omitempty) when the main process exited but descendants are alive: `{alive, tree: {pid, ppid, command, alive, children}}`. |
| `has_more` | `boolean` | Present (omitempty, `true` only) in explicit `*_offset` mode: more **finalized** bytes remain beyond the returned `*_offset`. Loop until it is absent instead of parsing the trailing marker. |
| `stdout_pending_bytes` / `stderr_pending_bytes` | `integer` | Present (omitempty, `> 0` only): bytes written but not yet finalized into a complete line (`TotalBytes - CommittedBytes`). A non-zero value with an empty page body means the stream has an unterminated tail (an interactive prompt or a `\r` progress bar); read the default tail mode to see it now — it becomes readable through `*_offset` once a newline (or EOF) finalizes it. |

## Output Limits

The buffer per stream keeps the **true first 4 KB** (`DefaultHeadBytes`, never evicted) plus a **512 KB sliding tail ring** (`DefaultProcRingBytes`), so both the beginning and the end of a stream survive; only the middle can be lost. **Which reader can see what:** the retained head is served only by the **Head+Tail** view (`execute_bash` results); **Prefix** (`*_offset`) pagination reads the sliding ring alone, so after eviction an `offset` below the ring start is reported as `*_offset_expired` and the page resumes at the ring start — the head bytes are **not** retrievable through `*_offset`. The truncation limit per call is **300 lines / 20 KB per stream** (`tail_lines` may raise the line cap to 1000, but never the byte cap), with a 256-byte marker budget reserved so the total never exceeds the byte limit.

`*_offset` cursors count **finalized** bytes (the pending, not-yet-newline-terminated tail is excluded). That is why an offset page can be empty while output is still arriving: an unterminated progress frame is visible in tail mode and reported by `*_pending_bytes`, but only becomes readable through `*_offset` after it is finalized.

Three modes:

| Mode | Trigger | What you get |
|---|---|---|
| **Tail** (default) | no `stdout_offset` / `stderr_offset` / `tail_lines` | The last ≤ 300 lines and ≤ 20 KB of each stream — i.e. the latest result, not a repeated head. To inspect the beginning, pass `stdout_offset: 0`. |
| **Tail with N lines** | `tail_lines: N` | The last ≤ N lines (N clamped to 1000) and ≤ 20 KB of each stream. |
| **Prefix** (sequential pagination) | explicit `stdout_offset` / `stderr_offset` | Up to ≤ 300 lines / ≤ 20 KB of **finalized** bytes starting at that offset, plus `has_more` and a trailing marker when more finalized bytes remain. |

**Prefix mode contracts** (read these before writing pagination code):

1. **Page boundaries may fall inside a line.** Do not re-align to lines yourself; just pass the returned offset back.
2. **The buffer layer is pure bytes.** `ProcBuffer.ReadFrom` does no UTF-8 work at all: `len(page) == min(window, committed - offset)` exactly, and a page may end inside a multi-byte character. Rune alignment happens **once, at the tool layer**, on the page tail only (and never when the page ends at a `\n` boundary). Consequence: a lossless multi-byte pagination reports `truncated: false` and `has_more: true`; it is not truncation.
3. **Concatenation is byte-exact.** Feeding each returned offset back and concatenating the page bodies reproduces the retained stream byte-for-byte (before the buffer overflow point); after overflow, the concatenation equals the tail of the stream. Across pages, the page boundary is a rune boundary, so the concatenation is also valid UTF-8.
4. **Pages only carry finalized bytes.** A page never ends with an unterminated line: the last partial line (a prompt, a `\r` progress frame) stays pending (`*_pending_bytes`) and appears in the next page after a newline finalizes it. Tail mode is the way to watch it live.

Markers you may see inside `stdout` / `stderr`:

| Marker | Meaning |
|---|---|
| `... (N bytes omitted) ...` | Head+Tail truncation dropped N bytes between the true head and the true tail (only produced by `execute_bash`). |
| `... (N bytes omitted; M bytes evicted by buffer) ...` | **Both at once**: the ring buffer evicted M bytes that are not covered by the true head, **and** Head+Tail dropped N bytes in the middle. Both numbers are real byte counts. |
| `... (N bytes earlier output omitted/evicted) ...` | Tail mode: N earlier bytes are not included (evicted and/or beyond the line/byte window). |
| `... (N bytes evicted by buffer before this point) ...` | Your `stdout_offset` was already overwritten (`*_offset_expired: true`); the returned cursor is the new valid starting point. |
| `... (N bytes remaining in buffer) ...` | Prefix mode: N **finalized** bytes remain after this page; pass the returned offset (or check `has_more`). |

There is no alignment marker any more: the buffer layer never skips bytes, so a page start is always the offset you asked for (or `start_offset` after eviction).

## Parameter Combination Matrix

| Combination | `stdout` / `stderr` behavior | `*_offset` returned | `truncated` | `*_offset_expired` | Validation |
|---|---|---|---|---|---|
| none (default tail mode) | tail mode for each stream (≤ 300 lines, ≤ 20 KB) | `committedBytes` of each stream | `hasByteTrunc \|\| *_overflow` | omitted (`false`) | `process_id == ""` → `protocol/invalid_params` |
| only `stdout_offset` | stdout = prefix pagination; stderr = default tail mode | `stdout_offset = nextBaseOffset + deliveredBytes` (echoed unchanged when `offset >= committedBytes`); `stderr_offset = stderrCommittedBytes` | `stdout_offset_expired \|\| *_overflow` (**false** only while no stream has overflowed) | stdout: `offset < startOffset`; stderr: omitted | `offset < 0` → `protocol/invalid_params` |
| `tail_lines` | last N lines of each stream (split on `\n` only) | `committedBytes` of each stream | `hasByteTrunc \|\| *_overflow` | omitted (`false`) | `tail_lines <= 0` → `protocol/invalid_params`; `> 1000` clamped |
| `tail_lines` + any `*_offset` | — | — | — | — | `protocol/invalid_params` (mutually exclusive) |
| `include_output: false` (may be combined with a legal `offset` or `tail_lines`) | `""` / `""` — truncation and expiry are skipped entirely | `max(passedOffset, committedBytes)` per stream | `*_overflow` only | always omitted (`false`) | parameter range and exclusivity checks still apply |

## Error Cases

| Condition | Error code | Error message |
|---|---|---|
| Unknown `process_id` | `resource/not_found` | `process "<id>" not found` |
| `process_id` missing or empty | `protocol/invalid_params` | `missing required parameter "process_id"` / `process_id is required` |
| `stdout_offset` / `stderr_offset` negative | `protocol/invalid_params` | `invalid parameter "stdout_offset": must be >= 0 but found <N>; received <N>` |
| `tail_lines <= 0` | `protocol/invalid_params` | `invalid parameter "tail_lines": must be >= 1 but found <N>; received <N>` |
| `tail_lines` combined with `stdout_offset` / `stderr_offset` | `protocol/invalid_params` | `tail_lines is mutually exclusive with stdout_offset/stderr_offset` |
| Wrong parameter type (e.g. `stdout_offset: "abc"`) | `protocol/invalid_params` | `invalid parameter "stdout_offset": expected integer or null, but got string; received "abc"` |

## Examples

### Wait for process to finish (up to 60 seconds)

```json
{"id":"2","method":"tool","tool":"process_output","input":{"process_id":"proc_1","block":true,"timeout":60000}}
```

### Non-blocking poll — check current output without waiting

```json
{"id":"3","method":"tool","tool":"process_output","input":{"process_id":"proc_1","block":false}}
```

### Incremental polling — read only what is new

```json
{"id":"4","method":"tool","tool":"process_output","input":{"process_id":"proc_1","block":false,"stdout_offset":40960,"stderr_offset":0}}
```

Then pass back the returned `stdout_offset` / `stderr_offset`. This is the recommended pattern for long builds: each call returns only the new bytes.

### Wait-loop with no output (zero-copy)

```json
{"id":"5","method":"tool","tool":"process_output","input":{"process_id":"proc_1","block":true,"timeout":30000,"include_output":false}}
```

Only the status and cursors are returned; nothing is copied out of the buffer.

### See the last 50 lines after the process finished

```json
{"id":"6","method":"tool","tool":"process_output","input":{"process_id":"proc_1","block":false,"tail_lines":50}}
```

### Re-read what the buffer still retains from the beginning

```json
{"id":"7","method":"tool","tool":"process_output","input":{"process_id":"proc_1","block":false,"stdout_offset":0}}
```

If the beginning was already evicted you get `stdout_offset_expired: true` and a `... (N bytes evicted by buffer before this point) ...` marker; continue from the returned offset.
