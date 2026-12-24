"""TSP 客户端 — 纯 TSP 协议实现"""

import asyncio
import json
import logging
import uuid
from typing import Any, Callable, Dict, List, Optional, Union

from .types import (
    TSPRequest, TSPResponse, TSPEvent, TSPException,
    TSPInitializeResult, TSPTool, TSPToolResponse,
    ToolCall, ToolResult,
    TSP_ERROR_STDOUT_CLOSED, TSP_ERROR_CONNECTION_CLOSED,
)
from .adapters.anthropic import TspAnthropicAdapter
from .adapters.openai import TspOpenAIAdapter

logger = logging.getLogger(__name__)

_DEFAULT_PROTOCOL_VERSION = "0.4"

# 子进程 stdout/stderr 的 StreamReader buffer 上限。
# asyncio 默认 64KB（2**16），read_image 等大响应（base64 可达数 MB）会超出导致读取失败，
# 这里放宽到 10MB 以支持大图片等大 payload。
_STREAM_READER_LIMIT = 10 * 1024 * 1024


class Operation:
    """已发出、尚未取回最终结果的请求句柄。

    operation_id 由客户端内部生成，只读。
    """

    def __init__(self, client: "TSPClient", operation_id: str, future: asyncio.Future, started_at: float):
        self._client = client
        self._operation_id = operation_id
        self._future = future
        self._started_at = started_at
        self._timed_out = False

    @property
    def operation_id(self) -> str:
        """本次请求的 operation_id（客户端内部生成）。"""
        return self._operation_id

    def _timeout_error(self) -> TimeoutError:
        return TimeoutError(f"TSP request timeout after {self._client.request_timeout_sec}s")

    async def _wait_response(self) -> TSPResponse:
        """等待最终响应，超时与连接关闭的行为和原 request() 一致。"""
        client = self._client
        future = self._future
        if self._timed_out:
            raise self._timeout_error()
        if future.done():
            # 结果已到达：即使超过超时时间也直接返回，与 wait_for 对已完成 future 的处理一致。
            return future.result()

        # 超时从请求发出时开始计算，与 request() 一致。
        remaining = client.request_timeout_sec - (asyncio.get_running_loop().time() - self._started_at)
        if remaining <= 0:
            self._timed_out = True
            future.cancel()
            client.in_flight.pop(self._operation_id, None)
            raise self._timeout_error()
        try:
            return await asyncio.wait_for(future, timeout=remaining)
        except asyncio.TimeoutError:
            self._timed_out = True
            client.in_flight.pop(self._operation_id, None)
            raise self._timeout_error()

    async def wait(self) -> Any:
        """等待最终结果，返回值与 request() 相同。被取消时抛出 TSPException（code 为 operation/cancelled）。"""
        resp = await self._wait_response()
        if resp.type == "error":
            raise TSPException(str(resp.code or "tsp/error"), str(resp.error))
        return resp.result


class ToolOperation(Operation):
    """工具调用的句柄，wait() 返回 ToolResult，与 call_tool() 相同。"""

    def __init__(self, client: "TSPClient", operation_id: str, future: asyncio.Future, started_at: float, call: ToolCall):
        super().__init__(client, operation_id, future, started_at)
        self._call = call

    async def wait(self) -> ToolResult:
        """等待工具调用的最终结果，返回 ToolResult。被取消时抛出 TSPException（code 为 operation/cancelled）。"""
        tsp_resp = await Operation.wait(self)
        resp = TSPToolResponse.from_any(tsp_resp)
        call = self._call
        return ToolResult(call_id=call.id, name=call.name, output=resp.result)


class TSPClient:
    """TSP 客户端，只懂 TSP 协议，不涉及 LLM 格式。

    使用工厂方法创建实例：
        TSPClient.from_stdio("gtsp")
        TSPClient.from_websocket("ws://localhost:8080/tsp")
    """

    def __init__(self):
        raise TypeError("请使用工厂方法创建实例：TSPClient.from_stdio('gtsp')")

    def _init(self, command: List[str], request_timeout_sec: int = 200):
        """内部初始化方法，请使用 from_stdio 或 from_websocket。"""
        self.command = command
        self.request_timeout_sec = request_timeout_sec
        self.process: Optional[asyncio.subprocess.Process] = None
        self.in_flight: Dict[str, asyncio.Future] = {}
        self.event_handlers: List[Callable[[TSPEvent], None]] = []
        self._read_task: Optional[asyncio.Task] = None
        self._stderr_task: Optional[asyncio.Task] = None
        self._tools: List[TSPTool] = []
        self._workdir: str = ""
        self._connected: bool = False

    @classmethod
    def from_stdio(cls, command: Union[str, List[str]], request_timeout_sec: int = 200) -> "TSPClient":
        """创建 stdio 模式的 TSP 客户端。

        Args:
            command: gtsp 命令，支持字符串（如 "gtsp"）或列表（如 ["gtsp", "--mode", "stdio"]）
        """
        instance = cls.__new__(cls)
        cmd_list = [command] if isinstance(command, str) else command
        instance._init(cmd_list, request_timeout_sec)
        return instance

    @classmethod
    def from_websocket(cls, url: str, token: Optional[str] = None, request_timeout_sec: int = 200) -> "TSPClient":
        """创建 websocket 模式的 TSP 客户端（暂未实现）。"""
        raise NotImplementedError("WebSocket mode not yet implemented")

    @property
    def tools(self) -> List[TSPTool]:
        """TSP 工具定义列表。"""
        return self._tools

    @property
    def workdir(self) -> str:
        """TSP 工作目录。"""
        return self._workdir

    async def connect(self) -> "TSPClient":
        """启动 TSP 进程并建立连接。返回 self 支持链式调用。"""
        self.process = await asyncio.create_subprocess_exec(
            *self.command,
            stdin=asyncio.subprocess.PIPE,
            stdout=asyncio.subprocess.PIPE,
            stderr=asyncio.subprocess.PIPE,
            limit=_STREAM_READER_LIMIT,
        )
        self._read_task = asyncio.create_task(self._read_loop())
        self._stderr_task = asyncio.create_task(self._read_stderr_loop())
        self._connected = True
        return self

    async def start(self) -> "TSPClient":
        """connect + initialize，返回 self。"""
        await self.connect()
        await self.initialize()
        return self

    async def disconnect(self):
        """断开连接并终止 TSP 进程。"""
        self._connected = False
        self._fail_pending(TSPException(TSP_ERROR_CONNECTION_CLOSED, "TSP connection closed"))

        if self._read_task:
            self._read_task.cancel()
            await asyncio.gather(self._read_task, return_exceptions=True)
        if self._stderr_task:
            self._stderr_task.cancel()
            await asyncio.gather(self._stderr_task, return_exceptions=True)

        self._read_task = None
        self._stderr_task = None

        if self.process:
            try:
                self.process.terminate()
                await self.process.wait()
            except ProcessLookupError:
                pass
            except Exception:
                if self.process:
                    self.process.kill()
                    await self.process.wait()
        self.process = None

    def _fail_pending(self, exc: Exception):
        for future in self.in_flight.values():
            if not future.done():
                future.set_exception(exc)
        self.in_flight.clear()

    async def _read_loop(self):
        try:
            while self.process and self.process.stdout:
                line = await self.process.stdout.readline()
                if not line:
                    break

                try:
                    data = json.loads(line.decode().strip())
                    msg_type = data.get("type")

                    if msg_type == "event":
                        event = TSPEvent.from_dict(data)
                        for handler in self.event_handlers:
                            handler(event)
                    elif msg_type == "accepted":
                        # Intermediate ack: keep waiting for final result/error.
                        op_id = data.get("operation_id")
                        if op_id is None:
                            logger.error(f"Received accepted without operation_id: {data}")
                        elif str(op_id) not in self.in_flight:
                            logger.warning(f"Received accepted for unknown operation_id: {op_id}")
                    else:
                        resp = TSPResponse.from_dict(data)
                        if resp.operation_id is None:
                            logger.error(f"Received response without operation_id: {data}")
                            continue

                        resp_id = str(resp.operation_id)
                        if resp_id in self.in_flight:
                            future = self.in_flight.pop(resp_id)
                            if not future.done():
                                future.set_result(resp)
                        else:
                            logger.warning(f"Received response for unknown operation_id: {resp_id}")

                except json.JSONDecodeError:
                    logger.error(f"Failed to decode message: {line}")
        except asyncio.CancelledError:
            pass
        finally:
            self._connected = False
            self._fail_pending(TSPException(TSP_ERROR_STDOUT_CLOSED, "TSP stdout closed"))

    async def _read_stderr_loop(self) -> None:
        try:
            while self.process is not None and self.process.stderr is not None:
                line = await self.process.stderr.readline()
                if not line:
                    break
                logger.debug("TSP stderr: %s", line.decode("utf-8", errors="ignore").rstrip("\n"))
        except asyncio.CancelledError:
            pass

    async def start_request(self, method: str, input_params: Any, tool: Optional[str] = None) -> "Operation":
        """发送请求并立即返回句柄，不等待最终结果。

        operation_id 由客户端内部生成，可通过返回句柄的 operation_id 读取，
        用于在执行过程中调用 cancel()。最终结果通过 await 句柄的 wait() 获取。
        """
        if not self._connected or not self.process or not self.process.stdin:
            if not self._connected:
                raise TSPException(TSP_ERROR_STDOUT_CLOSED, "TSP connection is closed")
            raise RuntimeError("Client not connected")

        req_id = str(uuid.uuid4())
        req = TSPRequest(operation_id=req_id, method=method, input=input_params, tool=tool)

        loop = asyncio.get_running_loop()
        future = loop.create_future()
        self.in_flight[req_id] = future

        try:
            msg = json.dumps(req.to_dict(), ensure_ascii=False) + "\n"
            self.process.stdin.write(msg.encode("utf-8"))
            await self.process.stdin.drain()
        except Exception as e:
            self.in_flight.pop(req_id, None)
            raise e

        return Operation(self, req_id, future, loop.time())

    async def request(self, method: str, input_params: Any, tool: Optional[str] = None) -> Any:
        op = await self.start_request(method, input_params, tool)
        return await op.wait()

    async def initialize(
        self,
        client_info: Optional[Dict[str, str]] = None,
        include: Optional[List[str]] = None,
        exclude: Optional[List[str]] = None,
    ) -> "TSPClient":
        """初始化 TSP，返回 self 支持链式调用。"""
        params = {
            "protocolVersion": _DEFAULT_PROTOCOL_VERSION,
            "clientInfo": client_info or {"name": "pytspclient"},
        }
        tools_capability = {}
        if include:
            tools_capability["include"] = include
        if exclude:
            tools_capability["exclude"] = exclude
        if tools_capability:
            params["capabilities"] = {"tools": tools_capability}

        result_dict = await self.request("initialize", params)
        result = TSPInitializeResult.from_dict(result_dict)
        self._tools = result.capabilities.tools
        self._workdir = result.workdir
        return self

    async def sandbox(self, config: Dict[str, Any]) -> Dict[str, Any]:
        return await self.request("sandbox", config)

    async def start_tool_call(self, call: ToolCall) -> "ToolOperation":
        """发起工具调用并立即返回句柄，不等待最终结果。

        句柄的 operation_id 由客户端内部生成，可用于 client.cancel(operation_id)。
        await 句柄的 wait() 返回与 call_tool() 相同的 ToolResult。
        """
        op = await self.start_request("tool", call.input, tool=call.name)
        return ToolOperation(self, op.operation_id, op._future, op._started_at, call)

    async def call_tool(self, call: ToolCall) -> ToolResult:
        """执行工具调用。"""
        op = await self.start_tool_call(call)
        return await op.wait()

    async def shutdown(self):
        try:
            await self.request("shutdown", {})
        except Exception as e:
            logger.warning(f"TSP shutdown failed: {e}")
        finally:
            await self.disconnect()

    async def cancel(self, target_operation_id: str) -> Dict[str, Any]:
        """Cancel an in-flight tool operation by its operation_id."""
        return await self.request("cancel", {"target_operation_id": target_operation_id})

    def add_event_handler(self, handler: Callable[[TSPEvent], None]):
        self.event_handlers.append(handler)

    # ─────────────────────────────────────────────────────────────────────────
    # Adapter 工厂方法
    # ─────────────────────────────────────────────────────────────────────────

    def for_anthropic(self) -> TspAnthropicAdapter:
        """创建 Anthropic Adapter。"""
        return TspAnthropicAdapter(self)

    def for_openai(self) -> TspOpenAIAdapter:
        """创建 OpenAI Adapter。"""
        return TspOpenAIAdapter(self)