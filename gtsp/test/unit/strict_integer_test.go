package unit_test

// improve_01 第一阶段的验收判据。
//
// 覆盖文档 §5「实施范围与验收」表：严格整数写法、Go int 边界、标准 schema 拒绝
// （根节点类型 / 必填 / 未知字段 / 数组元素 / 枚举 / 字段类型）、可空可选字段、
// 大整数精度、schema 配置非法时注册失败、错误后恢复与并发复用。
//
// 两条硬要求来自文档原文，本文件每个反例都同时断言：
//  1. 响应错误码是 protocol/invalid_params；
//  2. handler 未执行（探针计数不增长）。
//
// 全部用真实内置 schema（tools.ListDirSchema 等），handler 换成探针以便观测。

import (
	"context"
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"testing"

	"gTSP/src/api"
	"gTSP/src/tools"
)

// schemaDeclaresInteger 判断 schema 的 type 声明是否覆盖 integer。
//
// 整数字段现在统一声明为 ["integer","null"]（可选字段保留原有 null 语义），
// 所以这里接受 "integer" 与 ["integer"] / ["integer","null"]，类型为 string /
// boolean 时仍然不通过。
func schemaDeclaresInteger(typeSpec interface{}) bool {
	switch v := typeSpec.(type) {
	case string:
		return v == "integer"
	case []interface{}:
		for _, item := range v {
			if item == "integer" {
				return true
			}
		}
	}
	return false
}

// realToolSchemas 返回全部内置工具的真实 schema。
func realToolSchemas() map[string]api.ToolDefinition {
	return map[string]api.ToolDefinition{
		"list_dir":       tools.ListDirSchema,
		"read_file":      tools.ReadFileSchema,
		"read_image":     tools.ReadImageSchema,
		"write_file":     tools.WriteFileSchema,
		"execute_bash":   tools.ExecuteBashSchema,
		"edit":           tools.EditSchema,
		"grep_search":    tools.GrepSearchSchema,
		"glob":           tools.GlobSchema,
		"process_output": tools.ProcessOutputSchema,
		"process_stop":   tools.ProcessStopSchema,
		"process_list":   tools.ProcessListSchema,
	}
}

// integerParameters 列出全部声明了严格整数标记的参数，用于「每个整数字段都受约束」的判据。
var integerParameters = [][2]string{
	{"list_dir", "depth"},
	{"list_dir", "limit"},
	{"read_file", "start_line"},
	{"read_file", "end_line"},
	{"grep_search", "context"},
	{"grep_search", "total_max_matches"},
	{"grep_search", "max_matches_per_file"},
	{"execute_bash", "task_timeout"},
	{"process_output", "stdout_offset"},
	{"process_output", "stderr_offset"},
	{"process_output", "tail_lines"},
	{"process_output", "timeout"},
}

// toolHarness 让所有内置工具都跑真实 schema，但 handler 换成一个探针，
// 这样既能断言校验结果，又能断言 handler 到底有没有被执行。
type toolHarness struct {
	dispatcher *api.Dispatcher
	client     *api.StdioClient
	session    api.Session
	stdout     *bytes.Buffer

	// 探针状态：handler 会被并发执行（HandleRequest 每个请求一个 goroutine），
	// 计数与最近入参必须加锁，否则测试自身就是 data race。
	mu        sync.Mutex
	calls     int
	lastInput string
}

func newToolHarness(t *testing.T) *toolHarness {
	t.Helper()

	h := &toolHarness{dispatcher: api.NewDispatcher(), stdout: &bytes.Buffer{}}
	h.client = api.NewStdioClient(nil, h.stdout)

	for name, definition := range realToolSchemas() {
		toolName := name
		handler := func(_ context.Context, _ api.Session, params json.RawMessage) (interface{}, error) {
			h.mu.Lock()
			h.calls++
			h.lastInput = string(params)
			h.mu.Unlock()
			return map[string]string{"tool": toolName}, nil
		}
		if err := h.dispatcher.RegisterWithSchema(toolName, handler, definition); err != nil {
			t.Fatalf("register %q: %v", toolName, err)
		}
	}

	h.session = api.NewSession()
	h.dispatcher.HandleRequest(h.session, h.client, []byte(`{"operation_id":"init","method":"initialize","input":{"protocolVersion":"0.4"}}`))
	h.stdout.Reset()
	return h
}

// probeState 在锁内读取探针状态。
func (h *toolHarness) probeState() (calls int, lastInput string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls, h.lastInput
}

// call 发一次 tool 请求，返回响应类型、错误码与错误文本，以及本次调用是否执行了 handler。
func (h *toolHarness) call(t *testing.T, tool, inputJSON string) (respType, code, message string, handlerRan bool) {
	t.Helper()

	callsBefore, _ := h.probeState()
	h.stdout.Reset()

	request := fmt.Sprintf(`{"operation_id":"1","method":"tool","tool":%q,"input":%s}`, tool, inputJSON)
	h.dispatcher.HandleRequest(h.session, h.client, []byte(request))

	raw := append([]byte(nil), h.stdout.Bytes()...)
	if len(raw) == 0 {
		t.Fatalf("%s %s: no response written", tool, inputJSON)
	}

	var envelope struct {
		Type  string      `json:"type"`
		Code  string      `json:"code"`
		Error interface{} `json:"error"`
	}
	final, err := lastProtocolMessage(raw)
	if err != nil {
		t.Fatalf("%s %s: %v", tool, inputJSON, err)
	}
	if err := json.Unmarshal(final, &envelope); err != nil {
		t.Fatalf("%s %s: response is not JSON: %v (%s)", tool, inputJSON, err, final)
	}
	text, _ := envelope.Error.(string)
	callsAfter, _ := h.probeState()
	return envelope.Type, envelope.Code, text, callsAfter > callsBefore
}

// maxIntLiteral / minIntLiteral 按目标平台 int 位宽给出上下界字面量。
func maxIntLiteral() string {
	if strconv.IntSize == 32 {
		return strconv.FormatInt(math.MaxInt32, 10)
	}
	return strconv.FormatInt(math.MaxInt64, 10)
}

func minIntLiteral() string {
	if strconv.IntSize == 32 {
		return strconv.FormatInt(math.MinInt32, 10)
	}
	return strconv.FormatInt(math.MinInt64, 10)
}

// aboveRangeLiteral 返回必然超出 Go int 上界的十进制整数字面量。
func aboveRangeLiteral() string {
	maxValue := new(big.Int).SetInt64(math.MaxInt64)
	if strconv.IntSize == 32 {
		maxValue = big.NewInt(math.MaxInt32)
	}
	return new(big.Int).Add(maxValue, big.NewInt(1)).String()
}

// belowRangeLiteral 返回必然超出 Go int 下界的十进制整数字面量。
func belowRangeLiteral() string {
	minValue := new(big.Int).SetInt64(math.MinInt64)
	if strconv.IntSize == 32 {
		minValue = big.NewInt(math.MinInt32)
	}
	return new(big.Int).Sub(minValue, big.NewInt(1)).String()
}

// inputWith 把某个字段的原始 JSON 值合并进一个最小的合法输入里。
func inputWith(t *testing.T, base map[string]string, field, rawValue string) string {
	t.Helper()

	parts := make([]string, 0, len(base)+1)
	for key, value := range base {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal %q: %v", key, err)
		}
		parts = append(parts, fmt.Sprintf("%q:%s", key, encoded))
	}
	parts = append(parts, fmt.Sprintf("%q:%s", field, rawValue))
	return "{" + strings.Join(parts, ",") + "}"
}

// minimalInput 给出每个工具的最小合法输入（只含必填字段）。
func minimalInput() map[string]map[string]string {
	return map[string]map[string]string{
		"list_dir":       {"dir_path": "."},
		"read_file":      {"file_path": "a.txt"},
		"read_image":     {"file_path": "a.png"},
		"write_file":     {"file_path": "a.txt", "content": "x"},
		"edit":           {"file_path": "a.txt", "old_string": "a", "new_string": "b"},
		"grep_search":    {"pattern": "x"},
		"glob":           {"pattern": "*.go"},
		"execute_bash":   {"command": "true"},
		"process_output": {"process_id": "p1"},
		"process_stop":   {"process_id": "p1"},
		"process_list":   {},
	}
}

// 文档 §5 第一组（第二阶段口径）：2.5 / "2" / true / 越界 仍然全部拒绝，handler 未执行。
// 2.0 / 2e0 / 1.5e1 不再属于拒绝集合——第二阶段会把它们无损转换成整数字面量，
// 相应判据见 lossless_int_conversion_test.go。
func TestStrictInteger_RejectsNonDecimalLiterals(t *testing.T) {
	h := newToolHarness(t)

	cases := []struct {
		name  string
		value string
	}{
		{"non-integral", "2.5"},
		{"non-integral-close-to-integer", "2.0000000000000001"},
		{"string", `"2"`},
		{"boolean", "true"},
		{"above-go-int", aboveRangeLiteral()},
		{"below-go-int", belowRangeLiteral()},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			input := inputWith(t, minimalInput()["list_dir"], "depth", testCase.value)
			respType, code, message, handlerRan := h.call(t, "list_dir", input)

			if respType != "error" {
				t.Fatalf("depth=%s: want error response, got %q", testCase.value, respType)
			}
			if code != api.ErrInvalidParams {
				t.Fatalf("depth=%s: code = %q, want %q", testCase.value, code, api.ErrInvalidParams)
			}
			if handlerRan {
				t.Fatalf("depth=%s: handler ran even though params were rejected", testCase.value)
			}
			if !strings.Contains(message, "depth") {
				t.Errorf("depth=%s: error message does not mention the field: %q", testCase.value, message)
			}
		})
	}
}

// 文档 §5 第一组：depth: 2 通过校验并正常执行；Go int 上下界仍在界内。
func TestStrictInteger_AcceptsDecimalLiterals(t *testing.T) {
	h := newToolHarness(t)

	for _, value := range []string{"0", "2", "-1", maxIntLiteral(), minIntLiteral()} {
		input := inputWith(t, minimalInput()["list_dir"], "depth", value)
		respType, code, message, handlerRan := h.call(t, "list_dir", input)

		if respType != "result" {
			t.Fatalf("depth=%s: want result, got %q (code=%q message=%q)", value, respType, code, message)
		}
		if !handlerRan {
			t.Fatalf("depth=%s: handler did not run for a valid input", value)
		}
	}
}

// 严格整数错误文本必须可定位：字段路径 + 期望规则 + 实际写法。
//
// 用越界字面量作为样本：它是「标准 schema 认为是整数、只有严格整数规则会拒」的那类值，
// 能确保这条判据测的是严格整数规则自己的错误文本，而不是标准 schema 的 type 错误。
func TestStrictInteger_ErrorTextIsActionable(t *testing.T) {
	h := newToolHarness(t)

	literal := aboveRangeLiteral()
	input := inputWith(t, minimalInput()["list_dir"], "depth", literal)
	_, _, message, _ := h.call(t, "list_dir", input)

	for _, want := range []string{"depth", "decimal integer literal", literal} {
		if !strings.Contains(message, want) {
			t.Errorf("error message %q is missing %q", message, want)
		}
	}
}

// 每个整数字段都必须受约束：越界一律拒绝、2 一律通过、2.0 一律转换成 2 后执行。
func TestStrictInteger_AppliesToEveryIntegerParameter(t *testing.T) {
	h := newToolHarness(t)
	base := minimalInput()

	for _, parameter := range integerParameters {
		toolName, field := parameter[0], parameter[1]
		t.Run(toolName+"."+field, func(t *testing.T) {
			rejected := inputWith(t, base[toolName], field, aboveRangeLiteral())
			respType, code, message, handlerRan := h.call(t, toolName, rejected)
			if respType != "error" || code != api.ErrInvalidParams {
				t.Fatalf("越界值: want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
			}
			if handlerRan {
				t.Fatal("越界值: handler ran even though params were rejected")
			}

			converted := inputWith(t, base[toolName], field, "2.0")
			respType, code, message, handlerRan = h.call(t, toolName, converted)
			if respType != "result" {
				t.Fatalf("2.0: want result, got type=%q code=%q message=%q", respType, code, message)
			}
			if !handlerRan {
				t.Fatal("2.0: handler did not run")
			}
			if _, received := h.probeState(); !strings.Contains(received, `"`+field+`":2`) {
				t.Fatalf("2.0: handler received %q, want %q", received, `"`+field+`":2`)
			}

			accepted := inputWith(t, base[toolName], field, "2")
			respType, code, message, handlerRan = h.call(t, toolName, accepted)
			if respType != "result" {
				t.Fatalf("2: want result, got type=%q code=%q message=%q", respType, code, message)
			}
			if !handlerRan {
				t.Fatal("2: handler did not run for a valid input")
			}
		})
	}
}

// 文档 §5：schema 里每个 integer 字段都必须带严格整数标记，且标记只能出现在整数字段上。
// 这条防的是「以后新增整数字段忘了加标记」——漏加会让该字段重新变成能收 2.0 的漏洞。
func TestStrictInteger_EveryIntegerFieldIsMarked(t *testing.T) {
	for toolName, definition := range realToolSchemas() {
		schema, ok := definition.InputSchema.(map[string]interface{})
		if !ok {
			t.Fatalf("%s: schema is not an object", toolName)
		}
		properties, ok := schema["properties"].(map[string]interface{})
		if !ok {
			continue // process_list 这类没有参数的工具有 properties 但可能为空
		}
		for name, rawSpec := range properties {
			spec, ok := rawSpec.(map[string]interface{})
			if !ok {
				t.Fatalf("%s.%s: spec is not an object", toolName, name)
			}
			marked := spec[api.StrictIntegerKeyword] == true
			isInteger := schemaDeclaresInteger(spec["type"])
			switch {
			case isInteger && !marked:
				t.Errorf("%s.%s is declared integer but has no %s marker", toolName, name, api.StrictIntegerKeyword)
			case marked && !isInteger:
				t.Errorf("%s.%s has %s marker but is not declared integer", toolName, name, api.StrictIntegerKeyword)
			}
		}
	}
}

// 文档 §5：错误数组元素要能定位到具体下标。
func TestStandardValidation_LocatesArrayElement(t *testing.T) {
	h := newToolHarness(t)

	input := `{"dir_path":".","ignore_patterns":["ok",2]}`
	respType, code, message, handlerRan := h.call(t, "list_dir", input)

	if respType != "error" || code != api.ErrInvalidParams {
		t.Fatalf("want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
	}
	if handlerRan {
		t.Fatal("handler ran even though params were rejected")
	}
	if !strings.Contains(message, "ignore_patterns[1]") {
		t.Errorf("error message %q does not locate the offending element (want ignore_patterns[1])", message)
	}
}

// 文档 §5：非法枚举由标准 schema 拒绝，且错误可定位。
func TestStandardValidation_RejectsInvalidEnum(t *testing.T) {
	h := newToolHarness(t)

	input := `{"command":"true","timeout_action":"explode"}`
	respType, code, message, handlerRan := h.call(t, "execute_bash", input)

	if respType != "error" || code != api.ErrInvalidParams {
		t.Fatalf("want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
	}
	if handlerRan {
		t.Fatal("handler ran even though params were rejected")
	}
	if !strings.Contains(message, "timeout_action") {
		t.Errorf("error message %q does not mention timeout_action", message)
	}
}

// 文档 §5：错误根节点类型、缺失必填字段、未知字段、字段类型错误都由标准 schema 拒绝。
func TestStandardValidation_RejectsStructuralErrors(t *testing.T) {
	h := newToolHarness(t)

	cases := []struct {
		name      string
		tool      string
		input     string
		wantInMsg string
	}{
		{"root-not-object", "list_dir", `["."]`, "expected object"},
		{"missing-required", "list_dir", `{}`, "dir_path"},
		{"unknown-field", "list_dir", `{"dir_path":".","passthrough":1}`, "passthrough"},
		{"required-field-null", "list_dir", `{"dir_path":null}`, "dir_path"},
		{"wrong-type-boolean", "list_dir", `{"dir_path":".","recursive":"true"}`, "recursive"},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			respType, code, message, handlerRan := h.call(t, testCase.tool, testCase.input)
			if respType != "error" || code != api.ErrInvalidParams {
				t.Fatalf("want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
			}
			if handlerRan {
				t.Fatal("handler ran even though params were rejected")
			}
			if !strings.Contains(message, testCase.wantInMsg) {
				t.Errorf("error message %q is missing %q", message, testCase.wantInMsg)
			}
		})
	}
}

// 文档 §5 + §4：已声明可空的可选字段传 null 必须通过，并保留原有处理语义。
// 逐字段覆盖：枚举出每个工具里「非必填」的参数，逐个传 null。
func TestNullableOptionalParameters_AcceptNull(t *testing.T) {
	h := newToolHarness(t)
	base := minimalInput()

	for toolName, definition := range realToolSchemas() {
		schema, ok := definition.InputSchema.(map[string]interface{})
		if !ok {
			t.Fatalf("%s: schema is not an object", toolName)
		}
		properties, _ := schema["properties"].(map[string]interface{})
		required := map[string]bool{}
		if rawRequired, ok := schema["required"].([]string); ok {
			for _, name := range rawRequired {
				required[name] = true
			}
		}

		for name := range properties {
			if required[name] {
				continue
			}
			t.Run(toolName+"."+name+"=null", func(t *testing.T) {
				input := inputWith(t, base[toolName], name, "null")
				respType, code, message, handlerRan := h.call(t, toolName, input)
				if respType != "result" {
					t.Fatalf("null for optional %s: want result, got type=%q code=%q message=%q", name, respType, code, message)
				}
				if !handlerRan {
					t.Fatalf("null for optional %s: handler did not run", name)
				}
			})
		}
	}
}

// 文档 §5：合法输入含大整数时不能因为 float64 转换丢精度。
// 9007199254740993 = 2^53 + 1，float64 会舍入成 2^53，用它当判据最能暴露问题。
func TestStrictInteger_LargeIntegerKeepsPrecision(t *testing.T) {
	if strconv.IntSize != 64 {
		t.Skip("precision case needs 64-bit int")
	}

	h := newToolHarness(t)

	const literal = "9007199254740993"
	input := inputWith(t, minimalInput()["process_output"], "stdout_offset", literal)
	respType, code, message, handlerRan := h.call(t, "process_output", input)

	if respType != "result" {
		t.Fatalf("want result, got type=%q code=%q message=%q", respType, code, message)
	}
	if !handlerRan {
		t.Fatal("handler did not run for a valid input")
	}
	_, received := h.probeState()
	if !strings.Contains(received, literal) {
		t.Errorf("handler received %q, want it to still contain the exact literal %s", received, literal)
	}
}

// 文档 §5：错误请求之后服务继续正常工作，验证对象可并发复用。
func TestValidation_ReusableAfterErrorAndConcurrent(t *testing.T) {
	h := newToolHarness(t)

	// 先制造一次失败，再发合法请求，确认服务没有进入异常状态。
	if respType, code, message, _ := h.call(t, "list_dir", `{"dir_path":".","depth":2.5}`); respType != "error" || code != api.ErrInvalidParams {
		t.Fatalf("first error request: got type=%q code=%q message=%q", respType, code, message)
	}
	if respType, code, message, _ := h.call(t, "list_dir", `{"dir_path":".","depth":2}`); respType != "result" {
		t.Fatalf("follow-up valid request: got type=%q code=%q message=%q", respType, code, message)
	}

	// 并发复用同一批编译好的验证对象：一半合法一半非法，结果必须各自稳定。
	const workers = 16
	results := make([]string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()

			input := `{"dir_path":".","depth":2}`
			wantType := "result"
			if index%2 == 0 {
				input = `{"dir_path":".","depth":2.5}`
				wantType = "error"
			}

			stdout := &bytes.Buffer{}
			client := api.NewStdioClient(nil, stdout)
			session := api.NewSession()
			session.SetInitialized(true)
			request := fmt.Sprintf(`{"operation_id":"c%d","method":"tool","tool":"list_dir","input":%s}`, index, input)
			h.dispatcher.HandleRequest(session, client, []byte(request))

			finalMsg, err := lastProtocolMessage(stdout.Bytes())
			if err != nil {
				results[index] = fmt.Sprintf("worker %d: %v (%s)", index, err, stdout.Bytes())
				return
			}
			var envelope struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(finalMsg, &envelope); err != nil {
				results[index] = fmt.Sprintf("worker %d: response is not JSON: %v (%s)", index, err, finalMsg)
				return
			}
			if envelope.Type != wantType {
				results[index] = fmt.Sprintf("worker %d: type = %q, want %q", index, envelope.Type, wantType)
			}
		}(i)
	}
	wg.Wait()

	for _, failure := range results {
		if failure != "" {
			t.Error(failure)
		}
	}
}

// 文档 §5：schema 或扩展配置非法时注册失败，不静默跳过校验。
func TestSchemaRegistration_FailsOnInvalidSchema(t *testing.T) {
	cases := []struct {
		name   string
		schema interface{}
	}{
		{
			name: "strict-integer-not-boolean",
			schema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"depth": map[string]interface{}{
						"type":                   "integer",
						api.StrictIntegerKeyword: "yes",
					},
				},
			},
		},
		{
			name: "invalid-schema-type",
			schema: map[string]interface{}{
				"type": 12345,
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			dispatcher := api.NewDispatcher()
			definition := api.ToolDefinition{
				Name:        "broken",
				Description: "broken",
				InputSchema: testCase.schema,
			}
			err := dispatcher.RegisterWithSchema("broken", func(context.Context, api.Session, json.RawMessage) (interface{}, error) {
				return nil, nil
			}, definition)
			if err == nil {
				t.Fatal("RegisterWithSchema returned nil, want a compile error")
			}
		})
	}
}

// 内置工具的 schema 必须全部能编译（否则启动就会失败）。
func TestBuiltinSchemas_Compile(t *testing.T) {
	dispatcher := api.NewDispatcher()
	if err := tools.RegisterAll(dispatcher); err != nil {
		t.Fatalf("RegisterAll failed: %v", err)
	}
}
