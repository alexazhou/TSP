package unit_test

// #597：execute_bash 的 `stderr` 空值此前未省略（`ExecuteBashResult.Stderr` 与
// `BashBackgroundResult.Stderr` 都没有 omitempty），返回 JSON 里总带 `"stderr": ""`。
//
// 判据钉在 **dispatcher 返回的原始 JSON** 上：空 stderr 时不出现该键、有 stderr 时
// 照常出现；同改确保 `stdout` / `success` / `exit_code` 等既有键不受影响。

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"gTSP/src/tools"
)

func TestDispatcher_ExecuteBashStderrOmittedWhenEmpty(t *testing.T) {
	h := newErrorCodeHarness(t)

	// callRaw 发一次 tool 请求，返回原始响应串与解析出的 result 对象（用于断言 JSON 键的有无）。
	callRaw := func(tool, input string) (string, map[string]interface{}) {
		t.Helper()
		h.stdout.Reset()
		request := fmt.Sprintf(`{"operation_id":"1","method":"tool","tool":%q,"input":%s}`, tool, input)
		h.dispatcher.HandleRequest(h.session, h.client, []byte(request))
		if len(h.stdout.Bytes()) == 0 {
			t.Fatalf("%s %s: no response written", tool, input)
		}
		finalMsg, err := lastProtocolMessage(h.stdout.Bytes())
		if err != nil {
			t.Fatalf("%s %s: %v", tool, input, err)
		}
		raw := string(finalMsg)
		var envelope map[string]interface{}
		if err := json.Unmarshal(finalMsg, &envelope); err != nil {
			t.Fatalf("%s %s: response is not JSON: %v (%s)", tool, input, err, raw)
		}
		result, _ := envelope["result"].(map[string]interface{})
		return raw, result
	}

	// 1) 同步结果、stderr 为空 → 结果里不出现 "stderr" 键；stdout/success/exit_code 照常。
	raw, res := callRaw("execute_bash", mustJSON(t, map[string]interface{}{"command": "echo STDOUT_OK_597"}))
	if res == nil {
		t.Fatalf("expected result envelope for sync execute_bash, got %s", raw)
	}
	if _, has := res["stderr"]; has {
		t.Errorf("empty stderr must be omitted from sync result JSON, got %s", raw)
	}
	if stdout, _ := res["stdout"].(string); !strings.Contains(stdout, "STDOUT_OK_597") {
		t.Errorf("stdout lost from sync result: %q (raw %s)", stdout, raw)
	}
	if success, _ := res["success"].(bool); !success {
		t.Errorf("success should be true for exit 0, got %v (raw %s)", res["success"], raw)
	}
	if ec, ok := res["exit_code"].(float64); !ok || ec != 0 {
		t.Errorf("exit_code should be 0, got %v (raw %s)", res["exit_code"], raw)
	}

	// 2) 同步结果、stderr 非空 → 该键照常出现并带内容。
	raw, res = callRaw("execute_bash", mustJSON(t, map[string]interface{}{"command": "echo STDERR_OK_597 >&2"}))
	if res == nil {
		t.Fatalf("expected result envelope for stderr execute_bash, got %s", raw)
	}
	if got, ok := res["stderr"].(string); !ok || !strings.Contains(got, "STDERR_OK_597") {
		t.Errorf("non-empty stderr must be present, got %v (raw %s)", res["stderr"], raw)
	}

	// 3) 后台结果（BashBackgroundResult）、stderr 为空 → 不出现 "stderr" 键；游标照常在。
	raw, res = callRaw("execute_bash", mustJSON(t, map[string]interface{}{"command": "sleep 30", "run_in_background": true}))
	if res == nil {
		t.Fatalf("expected result envelope for background execute_bash, got %s", raw)
	}
	if status, _ := res["status"].(string); status != "running" {
		t.Fatalf("expected background status=running, got %v (raw %s)", res["status"], raw)
	}
	if _, has := res["stderr"]; has {
		t.Errorf("empty stderr must be omitted from background result JSON, got %s", raw)
	}
	for _, key := range []string{"process_id", "stdout", "stdout_offset", "stderr_offset"} {
		if _, has := res[key]; !has {
			t.Errorf("background result lost key %q: %s", key, raw)
		}
	}
	if pid, _ := res["process_id"].(string); pid != "" {
		t.Cleanup(func() {
			_, _ = callRaw("process_stop", mustJSON(t, map[string]interface{}{"process_id": pid}))
		})
	}

	// 4) 结构体级（不依赖上面的运行时路径）：两个结果类型的 Stderr 都带 omitempty，
	//    空时不出现 "stderr" 键、非空时出现；同结构体的 stdout 是主字段，空也照常输出。
	marshal := func(v interface{}) map[string]interface{} {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal %T: %v", v, err)
		}
		var m map[string]interface{}
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatalf("unmarshal %T: %v (%s)", v, err, data)
		}
		return m
	}

	for _, tc := range []struct {
		name  string
		empty interface{}
		with  interface{}
	}{
		{"ExecuteBashResult", tools.ExecuteBashResult{}, tools.ExecuteBashResult{Stderr: "E"}},
		{"BashBackgroundResult", tools.BashBackgroundResult{}, tools.BashBackgroundResult{Stderr: "E"}},
	} {
		empty := marshal(tc.empty)
		if _, has := empty["stderr"]; has {
			t.Errorf("%s: empty Stderr marshaled to a \"stderr\" key: %v", tc.name, empty)
		}
		if _, has := empty["stdout"]; !has {
			t.Errorf("%s: stdout must stay a required key (no omitempty): %v", tc.name, empty)
		}
		with := marshal(tc.with)
		if got, ok := with["stderr"].(string); !ok || got != "E" {
			t.Errorf("%s: non-empty Stderr missing from JSON: %v", tc.name, with)
		}
	}
}
