# API Reference

[中文版](API.zh.md)

---

## TSPClient

### Constructor

Factory method. Start TSP server from command.
```python
TSPClient.from_stdio(command: str, request_timeout_sec: int = 200) -> TSPClient
```

### Properties

```python
tsp.tools: List[TSPTool]    # Tool definitions
tsp.workdir: str            # TSP working directory
```

### Methods

Connect + initialize. Returns self for chaining.
```python
await tsp.start() -> TSPClient
```

Execute tool call. Returns the core result in `output`; an optional extension payload
(the TSP result's `__extend`, e.g. the unified diff of `edit` / `write_file`) is extracted
into `result.extend` so that it never reaches the model through adapters.
```python
call = ToolCall(name="read_file", input={"file_path": "hello.txt"})
result = await tsp.call_tool(call) -> ToolResult

diff = result.get_extend("diff")        # None when there is no extension
```

Close connection gracefully.
```python
await tsp.shutdown()
```

---

## Adapter

Create adapter for LLM integration.
```python
tsp.for_openai() -> TspOpenAIAdapter
tsp.for_anthropic() -> TspAnthropicAdapter
```

### Methods

Tool schemas in LLM API format.
```python
adapter.tools: List[dict]
```

Extract tool calls from LLM response.
```python
adapter.parse_tool_calls(response) -> List[ToolCall]  # response: OpenAI ChatCompletion | Anthropic Message
```

Execute all tool calls via TSP.
```python
await adapter.execute_tool_calls(response) -> List[ToolResult]
```

Convert results to LLM message format.
```python
adapter.to_tool_messages(results) -> List[dict]
```

---

## Data Classes

### TSPTool

| Field | Type | Description |
|-------|------|-------------|
| `name` | str | Tool name |
| `description` | str | Tool description |
| `input_schema` | dict | Input parameters schema |

### ToolResult

| Field | Type | Description |
|-------|------|-------------|
| `call_id` | str | Tool call ID |
| `name` | str | Tool name |
| `output` | str | Core result (`__extend` removed) |
| `extend` | dict \| None | Extension payload extracted from the result's `__extend`; `None` when absent |

`ToolResult.get_extend(key, default=None)` reads one item from `extend` (e.g. `"diff"`,
`"diff_stats"`), returning `default` when there is no payload or no such key.

### `__extend` (extension payload)

`__extend` is a TSP result field that carries data meant for the **caller**, not for the model.
`call_tool()` removes it from `output` and puts it into `ToolResult.extend`, so anything built from
`output` (OpenAI `tool` messages, Anthropic `tool_result` blocks) is free of it — the model never
sees a diff unless you feed it explicitly.

The low-level `request()` is a raw channel and keeps `__extend` untouched:

```python
raw = await tsp.request("tool", {"file_path": "a.txt", "old_string": "x", "new_string": "y"}, tool="edit")
raw["__extend"]["diff"]      # still visible here
```

### ToolCall

| Field | Type | Description |
|-------|------|-------------|
| `name` | str | Tool name |
| `input` | dict | Tool parameters |
| `id` | str | Call ID (optional, for result correlation) |

---

## Exceptions

### TSPException

| Field | Type | Description |
|-------|------|-------------|
| `code` | str | Error code (e.g. `resource/not_found`) |
| `message` | str | Error message |