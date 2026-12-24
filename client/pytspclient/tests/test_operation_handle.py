"""测试可取消的两段式调用：start_tool_call / start_request + Operation 句柄"""

import asyncio
import time

import pytest
import pytest_asyncio

from pytspclient import TSPClient, TSPException, ToolCall, ToolResult
from pytspclient.types import TSP_ERROR_OPERATION_CANCELLED, TSP_ERROR_CONNECTION_CLOSED

from .test_base import GTSP_PATH

SLOW = ToolCall(name="execute_bash", input={"command": "sleep 20"}, id="slow-call")


@pytest_asyncio.fixture(scope="module", loop_scope="module")
async def client():
    c = await TSPClient.from_stdio(GTSP_PATH).start()
    yield c
    await c.disconnect()


async def _wait_accepted(client, op_id, timeout=5.0):
    """等待服务端把该操作登记为在途（accepted 之后才能被 cancel）。"""
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if op_id in client.in_flight:
            # accepted 在服务端登记之后发出，稍等一下确保已登记
            await asyncio.sleep(0.3)
            return
        await asyncio.sleep(0.01)
    raise AssertionError("operation finished before it could be cancelled")


@pytest.mark.asyncio(loop_scope="module")
async def test_start_returns_before_result(client):
    t0 = time.monotonic()
    op = await client.start_tool_call(ToolCall(name="execute_bash", input={"command": "sleep 1"}))
    assert time.monotonic() - t0 < 0.8
    assert isinstance(op.operation_id, str) and op.operation_id
    result = await op.wait()
    assert isinstance(result, ToolResult)
    assert time.monotonic() - t0 >= 0.9


@pytest.mark.asyncio(loop_scope="module")
async def test_cancel_via_handle_operation_id(client):
    op = await client.start_tool_call(SLOW)
    waiter = asyncio.create_task(op.wait())
    await _wait_accepted(client, op.operation_id)

    t0 = time.monotonic()
    await client.cancel(op.operation_id)
    with pytest.raises(TSPException) as exc_info:
        await asyncio.wait_for(waiter, timeout=5)
    assert exc_info.value.code == TSP_ERROR_OPERATION_CANCELLED
    assert time.monotonic() - t0 < 5
    assert op.operation_id not in client.in_flight


@pytest.mark.asyncio(loop_scope="module")
async def test_accepted_does_not_finish_wait(client):
    op = await client.start_tool_call(ToolCall(name="execute_bash", input={"command": "sleep 1; echo done"}))
    await asyncio.sleep(0.5)
    assert not op._future.done(), "accepted 不应让 wait() 提前完成"
    result = await op.wait()
    assert "done" in str(result.output)


@pytest.mark.asyncio(loop_scope="module")
async def test_operation_id_is_read_only(client):
    op = await client.start_tool_call(ToolCall(name="execute_bash", input={"command": "echo hi"}))
    with pytest.raises(AttributeError):
        op.operation_id = "other"
    await op.wait()


@pytest.mark.asyncio(loop_scope="module")
async def test_start_tool_call_matches_call_tool(client):
    call = ToolCall(name="execute_bash", input={"command": "echo same"}, id="cid-1")
    a = await client.call_tool(call)
    op = await client.start_tool_call(call)
    b = await op.wait()
    assert isinstance(a, ToolResult) and isinstance(b, ToolResult)
    assert a.call_id == b.call_id == "cid-1"
    assert a.name == b.name
    assert a.output == b.output


@pytest.mark.asyncio(loop_scope="module")
async def test_call_tool_error_unchanged(client):
    with pytest.raises(TSPException) as e1:
        await client.call_tool(ToolCall(name="no_such_tool", input={}))
    op = await client.start_tool_call(ToolCall(name="no_such_tool", input={}))
    with pytest.raises(TSPException) as e2:
        await op.wait()
    assert e1.value.code == e2.value.code


@pytest.mark.asyncio(loop_scope="module")
async def test_cancel_via_start_request_handle(client):
    op = await client.start_request("tool", {"command": "sleep 20"}, tool="execute_bash")
    waiter = asyncio.create_task(op.wait())
    await _wait_accepted(client, op.operation_id)
    await client.cancel(op.operation_id)
    with pytest.raises(TSPException) as exc_info:
        await asyncio.wait_for(waiter, timeout=5)
    assert exc_info.value.code == TSP_ERROR_OPERATION_CANCELLED


@pytest.mark.asyncio(loop_scope="module")
async def test_start_request_matches_request(client):
    a = await client.request("tool", {"command": "echo req"}, tool="execute_bash")
    op = await client.start_request("tool", {"command": "echo req"}, tool="execute_bash")
    b = await op.wait()
    assert a == b


@pytest.mark.asyncio(loop_scope="module")
async def test_disconnect_fails_handle_wait(client):
    c = await TSPClient.from_stdio(GTSP_PATH).start()
    op = await c.start_tool_call(SLOW)
    await asyncio.sleep(0.3)
    await c.disconnect()
    with pytest.raises(TSPException) as exc_info:
        await op.wait()
    assert exc_info.value.code == TSP_ERROR_CONNECTION_CLOSED


@pytest.mark.asyncio(loop_scope="module")
async def test_timeout_counted_from_send():
    c = await TSPClient.from_stdio(GTSP_PATH, request_timeout_sec=1).start()
    try:
        op = await c.start_tool_call(SLOW)
        await asyncio.sleep(1.2)  # 超过超时后再 wait
        t0 = time.monotonic()
        with pytest.raises(TimeoutError) as exc_info:
            await op.wait()
        assert "TSP request timeout after 1s" in str(exc_info.value)
        assert time.monotonic() - t0 < 0.5
        assert op.operation_id not in c.in_flight
        with pytest.raises(TimeoutError):
            await op.wait()
    finally:
        await c.disconnect()


@pytest.mark.asyncio(loop_scope="module")
async def test_timeout_while_waiting():
    c = await TSPClient.from_stdio(GTSP_PATH, request_timeout_sec=1).start()
    try:
        op = await c.start_tool_call(SLOW)
        t0 = time.monotonic()
        with pytest.raises(TimeoutError):
            await op.wait()
        assert 0.8 < time.monotonic() - t0 < 2
    finally:
        await c.disconnect()


@pytest.mark.asyncio(loop_scope="module")
async def test_start_after_closed_raises():
    c = await TSPClient.from_stdio(GTSP_PATH).start()
    await c.disconnect()
    with pytest.raises(TSPException):
        await c.start_tool_call(SLOW)
