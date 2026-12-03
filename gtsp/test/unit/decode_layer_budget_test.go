package unit_test

// #460 / B321 的 RPC 层判据：数字预算提到解码层。
//
// 背景：预算原先只挂在「带 x-gtsp-strict-integer 标记且进入转换计划的字段」上，
// 所以 `1e1000000000` 打在未带标记的 `integer` 字段或 `anyOf` 分支里仍会走进标准
// 校验的 big.Rat 展开 → 库内 nil 解引用 panic → 被 recoverPanic 恢复 →
// **该请求永久无响应**（不是进程退出）。
//
// 本文件钉住三件事：
//  1. 正常写法（1e3 / 2.5e-3 / 2.0）继续可用——「不禁用科学计数法」的前提；
//  2. 极端指数在**任何**字段形态下都返回 protocol/invalid_params 且 handler 不执行，
//     与字段类型、是否有标记、是否在 anyOf 分支里无关；
//  3. 拒绝之后服务继续正常处理后续请求（进程未被牵连）。

import (
	"strings"
	"testing"
	"time"

	"gTSP/src/api"
)

// decodeLayerBudgetSchema 覆盖「预算必须与 schema 无关」这一点所需的全部字段形态：
// 未带标记的 integer、普通 number、anyOf 分支、嵌套对象、数组元素，以及带标记的 integer。
func decodeLayerBudgetSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"unmarked_int": map[string]interface{}{"type": "integer"},
			"plain_number": map[string]interface{}{"type": "number"},
			"branch_int": map[string]interface{}{
				"anyOf": []interface{}{
					map[string]interface{}{"type": "integer"},
					map[string]interface{}{"type": "string"},
				},
			},
			"nested": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"deep_int": map[string]interface{}{"type": "integer"},
				},
			},
			"ints": map[string]interface{}{
				"type":  "array",
				"items": map[string]interface{}{"type": "integer"},
			},
			"marked_int": map[string]interface{}{"type": "integer", api.StrictIntegerKeyword: true},
		},
	}
}

// 正常写法必须继续可用（这是「不禁用科学计数法」这条口径的前提）。
func TestDecodeLayerBudget_NormalNotationStillWorks(t *testing.T) {
	h := newConversionHarness(t, decodeLayerBudgetSchema())

	cases := []struct {
		name     string
		input    string
		wantSame bool   // 未发生转换时必须逐字节透传
		want     string // 发生转换后的期望入参
	}{
		// 未带标记的 integer：标准 schema 认为 1e3 是整数，不转换、原样交给 handler
		{"unmarked-int-exponent", `{"unmarked_int":1e3}`, true, ""},
		{"unmarked-int-decimal", `{"unmarked_int":2.0}`, true, ""},
		// 普通 number：1e3 / 2.5e-3 / 2.0 都必须放行且不改写
		{"number-exponent", `{"plain_number":1e3}`, true, ""},
		{"number-negative-exponent", `{"plain_number":2.5e-3}`, true, ""},
		{"number-decimal", `{"plain_number":2.0}`, true, ""},
		// anyOf 分支里的 integer：同样放行
		{"anyof-integer-exponent", `{"branch_int":1e3}`, true, ""},
		// 带标记的 integer：仍然按阶段二口径无损转换
		{"marked-int-exponent", `{"marked_int":1e3}`, false, `{"marked_int":1000}`},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			respType, code, message, handlerRan := h.call(t, testCase.input)
			if respType != "result" {
				t.Fatalf("want result, got type=%q code=%q message=%q", respType, code, message)
			}
			if !handlerRan {
				t.Fatal("handler did not run")
			}
			received := h.received()
			if testCase.wantSame {
				if received != testCase.input {
					t.Fatalf("handler received %q, want the original %q", received, testCase.input)
				}
				return
			}
			if received != testCase.want {
				t.Fatalf("handler received %q, want %q", received, testCase.want)
			}
		})
	}
}

// 真实内置工具上的同类输入：list_dir.depth 带标记，1e3 应转成 1000。
func TestDecodeLayerBudget_NormalNotationOnRealTool(t *testing.T) {
	h := newToolHarness(t)

	if respType, code, message, _ := h.call(t, "list_dir", `{"dir_path":".","depth":1e3}`); respType != "result" {
		t.Fatalf("want result, got type=%q code=%q message=%q", respType, code, message)
	}
	if received := h.receivedInput(); !strings.Contains(received, `"depth":1000`) {
		t.Fatalf("handler received %q, want depth converted to 1000", received)
	}

	// 2.5e-3 是合法数字写法，但用在整数字段上不是整数 ⇒ 由严格规则拒绝（不是预算拒绝）。
	respType, code, message, handlerRan := h.call(t, "list_dir", `{"dir_path":".","depth":2.5e-3}`)
	if respType != "error" || code != api.ErrInvalidParams {
		t.Fatalf("want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
	}
	if handlerRan {
		t.Fatal("handler ran for a non-integral value on an integer field")
	}
	if strings.Contains(message, "processing budget") {
		t.Fatalf("error = %q, want a validation error, not a budget error（2.5e-3 在预算内）", message)
	}
}

// B321 关闭：极端指数在未带标记的 integer、anyOf 分支、普通 number、嵌套对象与数组元素
// 上都必须返回 invalid_params，且 handler 不执行。
func TestDecodeLayerBudget_ClosesB321(t *testing.T) {
	h := newConversionHarness(t, decodeLayerBudgetSchema())

	cases := []struct {
		name  string
		input string
	}{
		{"unmarked-integer", `{"unmarked_int":1e1000000000}`},
		{"unmarked-integer-panic-threshold", `{"unmarked_int":1e100000000}`},
		{"plain-number", `{"plain_number":1e1000000000}`},
		{"anyof-branch", `{"branch_int":1e1000000000}`},
		{"nested-object", `{"nested":{"deep_int":1e1000000000}}`},
		{"array-element", `{"ints":[0,1e1000000000]}`},
		{"negative-exponent", `{"plain_number":1e-1000000000}`},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			start := time.Now()
			respType, code, message, handlerRan := h.call(t, testCase.input)
			elapsed := time.Since(start)

			if respType != "error" || code != api.ErrInvalidParams {
				t.Fatalf("want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
			}
			if handlerRan {
				t.Fatal("handler ran even though the number exceeds the budget")
			}
			// 错误文本只含预算消息、不含验证器措辞 ⇒ 预算确实先于标准校验。
			if !strings.Contains(message, "processing budget") {
				t.Fatalf("error = %q, want the budget message", message)
			}
			if strings.Contains(message, "expected") {
				t.Fatalf("error = %q, want no validator wording", message)
			}
			if elapsed > timeLimitForBudget {
				t.Fatalf("took %v, want under %v", elapsed, timeLimitForBudget)
			}
		})
	}
}

// 拒绝极端指数之后，服务继续正常处理后续请求（不是「崩了/卡死整条连接」）。
func TestDecodeLayerBudget_KeepsServingAfterRejection(t *testing.T) {
	h := newConversionHarness(t, decodeLayerBudgetSchema())

	for _, field := range []string{"unmarked_int", "plain_number", "branch_int"} {
		input := `{"` + field + `":1e1000000000}`
		if respType, code, _, handlerRan := h.call(t, input); respType != "error" || code != api.ErrInvalidParams || handlerRan {
			t.Fatalf("%s: want a rejected-before-handler budget error, got type=%q code=%q handlerRan=%v", field, respType, code, handlerRan)
		}

		// 紧接着发一个合法请求：必须照常执行。
		valid := `{"` + field + `":1}`
		if respType, code, message, handlerRan := h.call(t, valid); respType != "result" || !handlerRan {
			t.Fatalf("%s: follow-up request after a budget rejection failed: type=%q code=%q message=%q handlerRan=%v",
				field, respType, code, message, handlerRan)
		}
	}
}

// 阈值两侧在未带标记的字段上同样成立（预算与字段标记无关）。
func TestDecodeLayerBudget_ThresholdsOnUnmarkedField(t *testing.T) {
	h := newConversionHarness(t, decodeLayerBudgetSchema())

	atLimit := strings.Repeat("9", 4096)   // 4096 字符：内侧，照常进入标准校验
	overLimit := strings.Repeat("9", 4097) // 4097 字符：外侧，预算拒绝

	// 内侧：一个 4096 位的整数字面量，标准 schema 认为它是整数 ⇒ 通过并执行。
	respType, code, message, handlerRan := h.call(t, `{"unmarked_int":`+atLimit+`}`)
	if respType != "result" {
		t.Fatalf("at-limit: want result, got type=%q code=%q message=%q", respType, code, truncateForTest(message))
	}
	if !handlerRan {
		t.Fatal("at-limit: handler did not run")
	}

	// 外侧：预算拒绝。
	respType, code, message, handlerRan = h.call(t, `{"unmarked_int":`+overLimit+`}`)
	if respType != "error" || code != api.ErrInvalidParams {
		t.Fatalf("over-limit: want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, truncateForTest(message))
	}
	if handlerRan {
		t.Fatal("over-limit: handler ran even though the number exceeds the budget")
	}
	if !strings.Contains(message, "processing budget") {
		t.Fatalf("over-limit: error = %q, want the budget message", truncateForTest(message))
	}
}
