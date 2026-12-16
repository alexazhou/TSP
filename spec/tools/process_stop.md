# process_stop

Terminate a background process.

## When to Use

Use `process_stop` to kill a background process started by a long-running `execute_bash` call — for example, to stop a server, cancel a build, or clean up after an error.

## Request

```json
{
    "id": "5",
    "method": "tool",
    "tool": "process_stop",
    "input": {
        "process_id": "proc-abc123"
    }
}
```

### Parameters

| Field | Type | Required | Description |
|---|---|---|---|
| `process_id` | `string` | **Yes** | The process handle returned by `execute_bash`. |

## Response

```json
{
    "id": "5",
    "type": "result",
    "result": {}
}
```

The process has been terminated by the time the response is returned.

## Error Cases

| Condition | Error code | Error message |
|---|---|---|
| Unknown `process_id` | `resource/not_found` | `process "<id>" not found` |
| `process_id` missing or empty | `protocol/invalid_params` | `missing required parameter "process_id"` / `process_id is required` |
| Process has already exited | *(not an error — returns a result with `success: true`)* | `process already exited` |
| Invalid parameters | `protocol/invalid_params` | `invalid parameter "<name>": <details>` |

## Examples

### Stop a background server

```json
{"id":"5","method":"tool","tool":"process_stop","input":{"process_id":"proc-abc123"}}
```
