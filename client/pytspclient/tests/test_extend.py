"""`__extend` 扩展载荷测试：摘出、手动获取、对模型不可见。

背景：gTSP 的 `edit` / `write_file` 结果带 `__extend`（内含 unified diff）。
客户端必须在 `call_tool` 里把它摘出，使 agent（模型）默认看不到 diff，
而调用方可以手动获取；低层 `request()` 保持裸通道可见。
"""

import json
import os

import pytest

from pytspclient import ToolCall, ToolResult
from pytspclient.adapters.anthropic import TspAnthropicAdapter
from pytspclient.adapters.openai import TspOpenAIAdapter
from pytspclient.client import EXTEND_KEY, _split_extend
from tests.test_base import TSPTestCase

# 唯一标记串放在新内容里：它只可能出现在 diff 正文（`+` 行）中。
# 用它做「模型消息里搜不到 diff 正文」的判据，避免拿恒不出现的字符串自欺。
MARKER = "EXTEND_LEAK_PROBE_402"

DIFF_TEXT = (
    "--- a/f.txt\n"
    "+++ b/f.txt\n"
    "@@ -1,3 +1,3 @@\n"
    " line1\n"
    "-old\n"
    f"+{MARKER}\n"
    " line3\n"
)

EDIT_PARAMS = {"file_path": "/tmp/test_extend_402.txt", "old_string": "old", "new_string": MARKER}


# ─────────────────────────────────────────────────────────────────────────────
# 纯单元：摘出逻辑
# ─────────────────────────────────────────────────────────────────────────────

def test_split_extend_extracts_payload():
    """含 __extend 时：output 无该键，extend 拿到完整 dict，且不改动入参。"""
    raw = {"file_path": "f.txt", "status": "success", EXTEND_KEY: {"diff": DIFF_TEXT}}
    output, extend = _split_extend(raw)
    assert EXTEND_KEY not in output
    assert "diff" not in output  # 不平铺到 output
    assert output == {"file_path": "f.txt", "status": "success"}
    assert extend == {"diff": DIFF_TEXT}
    assert EXTEND_KEY in raw, "不得就地修改入参"

def test_split_extend_absent():
    """无 __extend 时：extend 为 None，output 原样返回。"""
    raw = {"file_path": "f.txt", "success": True}
    output, extend = _split_extend(raw)
    assert extend is None
    assert output is raw

def test_split_extend_non_dict_payload():
    """__extend 值不是 dict：仍从 output 剔除，extend 归一为 None。"""
    output, extend = _split_extend({"status": "success", EXTEND_KEY: "not-a-dict"})
    assert output == {"status": "success"}
    assert extend is None

def test_split_extend_non_dict_result():
    """结果是字符串/列表：不做任何处理。"""
    for raw in ("plain text", ["a", "b"], None, 42):
        output, extend = _split_extend(raw)
        assert output == raw
        assert extend is None

def test_tool_result_get_extend():
    """get_extend：有键取值，无键/无扩展返回 default。"""
    r = ToolResult(call_id="c1", name="edit", output={"status": "success"}, extend={"diff": DIFF_TEXT})
    assert r.get_extend("diff") == DIFF_TEXT
    assert r.get_extend("missing", "fallback") == "fallback"
    assert r.get_extend("missing") is None

    r_no_extend = ToolResult(call_id="c2", name="read_file", output={"content": "x"})
    assert r_no_extend.extend is None
    assert r_no_extend.get_extend("diff", "fallback") == "fallback"


# ─────────────────────────────────────────────────────────────────────────────
# 反向对照：若扩展被平铺进 output，adapter 消息里就能搜到
# 说明下面的「搜不到」判据不是恒真的
# ─────────────────────────────────────────────────────────────────────────────

def test_adapter_leaks_when_extend_merged_into_output():
    """反向对照：把 __extend 塞进 output（= 修复前的行为），消息里必然出现标记串。"""
    leaky = ToolResult(
        call_id="c1",
        name="edit",
        output={"file_path": "f.txt", "status": "success", EXTEND_KEY: {"diff": DIFF_TEXT}},
    )
    openai_content = TspOpenAIAdapter(None).to_tool_messages([leaky])[0]["content"]
    anthropic_blob = json.dumps(
        TspAnthropicAdapter(None).to_tool_messages([leaky]), ensure_ascii=False
    )
    for blob in (openai_content, anthropic_blob):
        assert EXTEND_KEY in blob
        assert MARKER in blob


# ─────────────────────────────────────────────────────────────────────────────
# 集成：真实 gtsp（edit 会返回 __extend）
# ─────────────────────────────────────────────────────────────────────────────

@pytest.mark.asyncio(loop_scope="class")
class TestExtendAgainstRealServer(TSPTestCase):
    """对真实 gTSP 验证：模型不可见、调用方可取、裸通道可见。"""

    async def _prepare_edit(self):
        path = EDIT_PARAMS["file_path"]
        await self.client.call_tool(
            ToolCall(name="write_file", input={"file_path": path, "content": "line1\nold\nline3\n"})
        )
        return path

    async def test_call_tool_strips_extend(self):
        """call_tool：output 无 __extend、无平铺 diff；extend 里有完整 diff。"""
        path = await self._prepare_edit()
        try:
            result = await self.client.call_tool(ToolCall(id="call-ext", name="edit", input=EDIT_PARAMS))

            assert isinstance(result.output, dict)
            assert EXTEND_KEY not in result.output
            assert "diff" not in result.output, "扩展字段不得平铺到 output"
            assert result.output["status"] == "success"
            assert result.output["file_path"] == path

            assert isinstance(result.extend, dict), "extend 应为 dict"
            diff = result.get_extend("diff")
            assert isinstance(diff, str) and diff
            assert f"--- {path}" in diff and f"+++ {path}" in diff  # 绝对路径不加 a/ b/ 前缀
            assert "-old" in diff
            assert f"+{MARKER}" in diff
            assert result.get_extend("diff_stats", {}).get("added", 0) >= 1
        finally:
            if os.path.exists(path):
                os.remove(path)

    async def test_adapter_messages_have_no_diff(self):
        """两个 adapter 生成的模型消息里，既搜不到 `__extend` 也搜不到 diff 正文。"""
        path = await self._prepare_edit()
        try:
            result = await self.client.call_tool(ToolCall(id="call-1", name="edit", input=EDIT_PARAMS))

            openai_msgs = self.client.for_openai().to_tool_messages([result])
            assert len(openai_msgs) == 1
            content = openai_msgs[0]["content"]
            assert isinstance(content, str)
            assert EXTEND_KEY not in content
            assert MARKER not in content
            assert "-old" not in content
            assert "file_path" in content  # 核心结果仍在（正向对照）

            anthropic_msg = self.client.for_anthropic().to_tool_messages([result])
            block = anthropic_msg["content"][0]
            assert block["type"] == "tool_result"
            blob = json.dumps(block, ensure_ascii=False)
            assert EXTEND_KEY not in blob
            assert MARKER not in blob
            assert "-old" not in blob
            assert "file_path" in blob

            # 完整消息（含 tool_calls 侧）序列化后同样不得出现
            whole = json.dumps(
                {"messages": openai_msgs + [anthropic_msg]}, ensure_ascii=False, default=str
            )
            assert EXTEND_KEY not in whole
            assert MARKER not in whole
        finally:
            if os.path.exists(path):
                os.remove(path)

    async def test_no_extend_yields_none(self):
        """结果无 __extend（如 read_file）：extend is None，get_extend 返回 default。"""
        path = await self._prepare_edit()
        try:
            result = await self.client.call_tool(ToolCall(name="read_file", input={"file_path": path}))
            assert isinstance(result.output, dict)
            assert EXTEND_KEY not in result.output
            assert result.extend is None
            assert result.get_extend("diff", "fallback") == "fallback"
        finally:
            if os.path.exists(path):
                os.remove(path)

    async def test_request_raw_keeps_extend(self):
        """低层 request() 是裸通道：仍能直接看到 __extend（手动获取路径）。"""
        path = await self._prepare_edit()
        try:
            raw = await self.client.request("tool", EDIT_PARAMS, tool="edit")
            assert isinstance(raw, dict)
            assert EXTEND_KEY in raw, "request() 不应摘出扩展载荷"
            assert f"+{MARKER}" in raw[EXTEND_KEY]["diff"]
            # 同一次真实调用，两种通道看到的 diff 必须一致
            result = await self.client.call_tool(ToolCall(name="read_file", input={"file_path": path}))
            assert MARKER in result.output["content"]
        finally:
            if os.path.exists(path):
                os.remove(path)
