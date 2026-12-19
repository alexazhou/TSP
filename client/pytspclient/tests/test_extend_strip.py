"""Tests for stripping __extend from LLM-facing tool messages in pytspclient."""

import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from pytspclient.adapters.anthropic import TspAnthropicAdapter
from pytspclient.adapters.openai import TspOpenAIAdapter
from pytspclient.types import ToolResult


class _DummyTSP:
    tools = []


def test_tool_result_extend_property():
    r = ToolResult(
        call_id="1",
        name="edit",
        output={
            "file_path": "a.py",
            "status": "success",
            "message": "Successfully replaced 1 occurrence(s)",
            "__extend": {"diff": "--- a/a.py\n+++ b/a.py\n"},
        },
    )
    assert r.extend == {"diff": "--- a/a.py\n+++ b/a.py\n"}

    r_no_ext = ToolResult(call_id="2", name="edit", output={"status": "success"})
    assert r_no_ext.extend is None

    r_str = ToolResult(call_id="3", name="echo", output="hello")
    assert r_str.extend is None


def test_anthropic_adapter_strips_extend_without_mutating_result():
    adapter = TspAnthropicAdapter(_DummyTSP())
    original_output = {
        "file_path": "src/main.go",
        "status": "success",
        "message": "Successfully replaced 1 occurrence(s)",
        "__extend": {"diff": "--- a/src/main.go\n+++ b/src/main.go\n"},
    }
    res = ToolResult(call_id="call_1", name="edit", output=original_output)

    msg = adapter.to_tool_messages([res])
    block = msg["content"][0]
    assert "__extend" not in block["content"]
    assert block["content"] == {
        "file_path": "src/main.go",
        "status": "success",
        "message": "Successfully replaced 1 occurrence(s)",
    }
    # Original ToolResult remains intact for host/UI display
    assert "__extend" in res.output
    assert res.extend == {"diff": "--- a/src/main.go\n+++ b/src/main.go\n"}


def test_openai_adapter_strips_extend_without_mutating_result():
    adapter = TspOpenAIAdapter(_DummyTSP())
    original_output = {
        "file_path": "src/main.go",
        "status": "success",
        "message": "Successfully replaced 1 occurrence(s)",
        "__extend": {"diff": "--- a/src/main.go\n+++ b/src/main.go\n"},
    }
    res = ToolResult(call_id="call_2", name="edit", output=original_output)

    msgs = adapter.to_tool_messages([res])
    payload = json.loads(msgs[0]["content"])
    assert "__extend" not in payload
    assert payload == {
        "file_path": "src/main.go",
        "status": "success",
        "message": "Successfully replaced 1 occurrence(s)",
    }
    assert "__extend" in res.output


def test_adapters_handle_non_dict_output():
    res_str = ToolResult(call_id="c1", name="t", output="plain text")
    res_list = ToolResult(call_id="c2", name="t", output=[1, 2, 3])

    anth = TspAnthropicAdapter(_DummyTSP()).to_tool_messages([res_str, res_list])
    assert anth["content"][0]["content"] == "plain text"
    assert anth["content"][1]["content"] == [1, 2, 3]

    oai = TspOpenAIAdapter(_DummyTSP()).to_tool_messages([res_str, res_list])
    assert oai[0]["content"] == "plain text"
    assert json.loads(oai[1]["content"]) == [1, 2, 3]
