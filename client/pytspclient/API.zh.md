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

执行工具调用。
```python
call = ToolCall(name="read_file", input={"file_path": "hello.txt"})
result = await tsp.call_tool(call) -> ToolResult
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
| `output` | str | 结果（JSON 字符串） |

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

## Cancel

```python
await client.cancel(target_operation_id)
```

Cancels an in-flight tool call. The cancelled call raises `TSPException` with code `operation/cancelled`. Protocol field `id` was renamed to `operation_id`; tool calls first receive `type: accepted` then a final `result`/`error`.


调用工具有两种方式：

1. 一次调用。调用方不需要 `operation_id`。
```python
result = await client.call_tool(call) -> ToolResult
```

2. 两次调用。`start_tool_call` 发出请求后立即返回句柄。`operation_id` 由客户端内部生成，可以从句柄上读取，因此可以在执行过程中取消这次调用。
```python
op = await client.start_tool_call(call) -> ToolOperation
op.operation_id                      # str，只读，由客户端内部生成

# 执行过程中
await client.cancel(op.operation_id)

result = await op.wait() -> ToolResult   # 与 call_tool() 相同
```

底层请求也有同样的用法：
```python
result = await client.request(method, input_params, tool=None)

op = await client.start_request(method, input_params, tool=None) -> Operation
op.operation_id
result = await op.wait()                 # 与 request() 相同
```

`wait()` 等待最终结果。`accepted` 只是中间确认，不会让 `wait()` 提前返回。操作被取消时，`wait()` 抛出 `TSPException`，code 为 `operation/cancelled`。超时和连接断开的行为与 `request()` 一致：超时从请求发出时开始计算，超时抛出 `TimeoutError`。
