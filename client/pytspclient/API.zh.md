# API 参考

[English](API.md)

---

## TSPClient

### 构造函数

工厂方法。从命令启动 TSP 服务器。
```python
TSPClient.from_stdio(command: str, request_timeout_sec: int = 200) -> TSPClient
```

### 属性

```python
tsp.tools: List[TSPTool]    # 工具定义列表
tsp.workdir: str            # TSP 工作目录
```

### 方法

连接 + 初始化。返回 self 支持链式调用。
```python
await tsp.start() -> TSPClient
```

执行工具调用。核心结果放在 `output`；可选的扩展载荷（TSP 结果里的 `__extend`，
如 `edit` / `write_file` 的 unified diff）被摘到 `result.extend`，因此经 adapter 发给模型时
不会带上它。
```python
call = ToolCall(name="read_file", input={"file_path": "hello.txt"})
result = await tsp.call_tool(call) -> ToolResult

diff = result.get_extend("diff")        # 无扩展载荷时为 None
```

优雅关闭连接。
```python
await tsp.shutdown()
```

---

## Adapter

创建适配器对接 LLM。
```python
tsp.for_openai() -> TspOpenAIAdapter
tsp.for_anthropic() -> TspAnthropicAdapter
```

### 方法

LLM API 格式的工具 Schema。
```python
adapter.tools: List[dict]
```

从 LLM 响应解析工具调用。
```python
adapter.parse_tool_calls(response) -> List[ToolCall]  # response: OpenAI ChatCompletion | Anthropic Message
```

通过 TSP 执行所有工具调用。
```python
await adapter.execute_tool_calls(response) -> List[ToolResult]
```

将结果转换为 LLM 消息格式。
```python
adapter.to_tool_messages(results) -> List[dict]
```

---

## 数据类

### TSPTool

| 字段 | 类型 | 说明 |
|------|------|------|
| `name` | str | 工具名称 |
| `description` | str | 工具描述 |
| `input_schema` | dict | 输入参数 Schema |

### ToolResult

| 字段 | 类型 | 说明 |
|------|------|------|
| `call_id` | str | 工具调用 ID |
| `name` | str | 工具名称 |
| `output` | str | 核心结果（已剔除 `__extend`） |
| `extend` | dict \| None | 从结果 `__extend` 摘出的扩展载荷；无则为 `None` |

`ToolResult.get_extend(key, default=None)`：从 `extend` 里取一项（如 `"diff"`、`"diff_stats"`），
无扩展载荷或无该键时返回 `default`。

### `__extend`（扩展载荷）

`__extend` 是 TSP 结果里给**调用方**看、而非给模型看的字段。`call_tool()` 把它从 `output`
摘出并放进 `ToolResult.extend`，因此由 `output` 生成的一切（OpenAI 的 `tool` 消息、Anthropic 的
`tool_result` block）都不含它——除非你主动喂给模型，模型看不到 diff。

低层 `request()` 是裸通道，原样保留 `__extend`：

```python
raw = await tsp.request("tool", {"file_path": "a.txt", "old_string": "x", "new_string": "y"}, tool="edit")
raw["__extend"]["diff"]      # 在这里仍可见
```

### ToolCall

| 字段 | 类型 | 说明 |
|------|------|------|
| `name` | str | 工具名称 |
| `input` | dict | 工具参数 |
| `id` | str | 调用 ID（可选，用于关联结果） |

---

## 异常

### TSPException

| 字段 | 类型 | 说明 |
|------|------|------|
| `code` | str | 错误码（如 `resource/not_found`） |
| `message` | str | 错误信息 |