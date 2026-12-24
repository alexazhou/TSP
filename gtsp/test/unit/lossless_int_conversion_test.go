package unit_test

// improve_01 第二阶段的验收判据：验证前的无损整数转换。
//
// 文档 §6 的要求在这里逐条落地：
//   - 等值的小数/指数写法（2.0 / 2.000 / 2e0 / 1.5e1 / -0.0）被无损转换成十进制
//     整数字面量，handler 实际收到的就是转换后的值；
//   - 非整数（2.5 / 2.0000000000000001）、非数字（"2" / true）、越界值不转换，
//     仍由原有规则拒绝，handler 不执行；
//   - 未发生转换时走原始 json.RawMessage（逐字节不变），结构不被改写：
//     null、缺失字段、未知字段、普通 number 字段、未带标记的 integer 字段；
//   - 转换后的值仍要过 minimum / maximum / enum，转换不是绕过校验；
//   - 部分字段可转、其他非法 → 整个请求拒绝；
//   - 极端指数不展开、快速拒绝（阶段一实测 1e100000000 会卡死 30s 以上）；
//   - 转换幂等；转换前后数值精确相等（不经过 float64）。

import (
	"context"
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gTSP/src/api"
)

// timeLimitForBudget 是「极端指数必须被快速拒绝」的时间上限。
const timeLimitForBudget = 5 * time.Second

// receivedInput 返回最近一次 handler 实际收到的入参文本。
func (h *toolHarness) receivedInput() string {
	_, last := h.probeState()
	return last
}

// 文档 §6 验收表前半段：等值写法必须无损转换，且 handler 真的收到转换后的值。
func TestLosslessConversion_EquivalenceTable(t *testing.T) {
	h := newToolHarness(t)

	cases := []struct {
		name         string
		tool         string
		input        string
		wantReceived string
		wantSame     bool // true 表示必须逐字节原样交给 handler（未发生转换）
	}{
		{"plain-literal-untouched", "list_dir", `{"dir_path":".","depth":2}`, `{"dir_path":".","depth":2}`, true},
		{"decimal-notation", "list_dir", `{"dir_path":".","depth":2.0}`, `{"depth":2,"dir_path":"."}`, false},
		{"trailing-zeros", "list_dir", `{"dir_path":".","depth":2.000}`, `{"depth":2,"dir_path":"."}`, false},
		{"exponent-notation", "list_dir", `{"dir_path":".","depth":2e0}`, `{"depth":2,"dir_path":"."}`, false},
		{"exponent-with-fraction", "list_dir", `{"dir_path":".","depth":1.5e1}`, `{"depth":15,"dir_path":"."}`, false},
		{"negative-decimal", "list_dir", `{"dir_path":".","depth":-2.0}`, `{"depth":-2,"dir_path":"."}`, false},
		{"negative-zero", "list_dir", `{"dir_path":".","depth":-0.0}`, `{"depth":0,"dir_path":"."}`, false},
		{"upper-bound-value", "process_output", `{"process_id":"p1","tail_lines":1000.0}`, `{"process_id":"p1","tail_lines":1000}`, false},
		{"53bit-precision", "process_output", `{"process_id":"p1","stdout_offset":9007199254740993.0}`, `{"process_id":"p1","stdout_offset":9007199254740993}`, false},
		{"go-int-max-as-decimal", "process_output", `{"process_id":"p1","timeout":` + maxIntLiteral() + `.0}`, `{"process_id":"p1","timeout":` + maxIntLiteral() + `}`, false},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			respType, code, message, handlerRan := h.call(t, testCase.tool, testCase.input)
			if respType != "result" {
				t.Fatalf("want result, got type=%q code=%q message=%q", respType, code, message)
			}
			if !handlerRan {
				t.Fatal("handler did not run")
			}
			received := h.receivedInput()
			if received != testCase.wantReceived {
				t.Fatalf("handler received %q, want %q", received, testCase.wantReceived)
			}
			if testCase.wantSame && received != testCase.input {
				t.Fatalf("unconverted input must reach the handler verbatim: got %q, want %q", received, testCase.input)
			}
		})
	}
}

// 转换前后数值必须精确相等：用有理数比较，任何 float64 参与都会露馅。
func TestLosslessConversion_ValuesAreExactlyEqual(t *testing.T) {
	h := newToolHarness(t)

	cases := []struct{ input, original, converted string }{
		{`{"dir_path":".","depth":2.0}`, "2.0", "2"},
		{`{"dir_path":".","depth":1.5e1}`, "1.5e1", "15"},
		{`{"dir_path":".","depth":-0.0}`, "-0.0", "0"},
		{`{"process_id":"p1","stdout_offset":9007199254740993.0}`, "9007199254740993.0", "9007199254740993"},
	}

	for _, testCase := range cases {
		t.Run(testCase.original, func(t *testing.T) {
			tool := "list_dir"
			field := "depth"
			if strings.Contains(testCase.input, "stdout_offset") {
				tool, field = "process_output", "stdout_offset"
			}
			if respType, code, message, _ := h.call(t, tool, testCase.input); respType != "result" {
				t.Fatalf("want result, got type=%q code=%q message=%q", respType, code, message)
			}

			var received map[string]interface{}
			decoder := json.NewDecoder(strings.NewReader(h.receivedInput()))
			decoder.UseNumber()
			if err := decoder.Decode(&received); err != nil {
				t.Fatalf("handler input is not decodable: %v", err)
			}
			raw, ok := received[field]
			if !ok {
				t.Fatalf("handler input %q is missing %q", h.receivedInput(), field)
			}
			got, ok := raw.(json.Number)
			if !ok {
				t.Fatalf("handler received %v for %s, want a JSON number", raw, field)
			}

			original, ok := new(big.Rat).SetString(testCase.original)
			if !ok {
				t.Fatalf("test setup: %q is not a rational", testCase.original)
			}
			converted, ok := new(big.Rat).SetString(got.String())
			if !ok {
				t.Fatalf("handler received %q for %s, which is not a rational", got.String(), field)
			}
			if original.Cmp(converted) != 0 {
				t.Fatalf("%s: %s != %s", field, original.RatString(), converted.RatString())
			}
		})
	}
}

// 文档 §6：非整数、非数字、越界一律不转换，仍被原有规则拒绝，handler 不执行。
func TestLosslessConversion_RejectedValues(t *testing.T) {
	h := newToolHarness(t)

	cases := []struct {
		name    string
		value   string
		wantHit string
	}{
		{"non-integral", "2.5", "2.5"},
		// float64 会把它舍入成 2.0；错误文本必须原样回显用户写的文本
		{"non-integral-below-float-precision", "2.0000000000000001", "2.0000000000000001"},
		{"string-integer", `"2"`, `"2"`},
		{"string-decimal", `"2.0"`, `"2.0"`},
		{"boolean", "true", "true"},
		{"above-go-int-as-decimal", aboveRangeLiteral() + ".0", aboveRangeLiteral()},
		{"below-go-int-as-decimal", belowRangeLiteral() + ".0", belowRangeLiteral()},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			input := `{"dir_path":".","depth":` + testCase.value + `}`
			respType, code, message, handlerRan := h.call(t, "list_dir", input)
			if respType != "error" || code != api.ErrInvalidParams {
				t.Fatalf("want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
			}
			if handlerRan {
				t.Fatal("handler ran even though params were rejected")
			}
			if !strings.Contains(message, "depth") {
				t.Errorf("error message %q does not mention depth", message)
			}
			if !strings.Contains(message, testCase.wantHit) && !strings.Contains(message, testCase.value) {
				t.Errorf("error message %q does not show the original text %q", message, testCase.value)
			}
		})
	}
}

// 文档 §6：转换结果仍要过 minimum / maximum。
func TestLosslessConversion_ConvertedValueStillCheckedAgainstRange(t *testing.T) {
	h := newToolHarness(t)

	cases := []struct {
		name  string
		input string
	}{
		{"above-maximum-after-conversion", `{"process_id":"p1","tail_lines":1001.0}`},
		{"below-minimum-after-conversion", `{"process_id":"p1","stdout_offset":-1.0}`},
		{"above-maximum-exponent-form", `{"process_id":"p1","tail_lines":1001e0}`},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			respType, code, message, handlerRan := h.call(t, "process_output", testCase.input)
			if respType != "error" || code != api.ErrInvalidParams {
				t.Fatalf("want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
			}
			if handlerRan {
				t.Fatal("handler ran even though the converted value violates the range")
			}
			if !strings.Contains(message, "tail_lines") && !strings.Contains(message, "stdout_offset") {
				t.Errorf("error message %q does not locate the offending field", message)
			}
		})
	}
}

// 文档 §6：null、缺失字段、未知字段都不改写。
func TestLosslessConversion_StructuralValuesUntouched(t *testing.T) {
	h := newToolHarness(t)

	accepted := []struct{ name, tool, input string }{
		{"nullable-null", "read_file", `{"file_path":"a.txt","end_line":null}`},
		{"missing-optional", "list_dir", `{"dir_path":"."}`},
		{"no-integer-parameter", "process_list", `{}`},
	}

	for _, testCase := range accepted {
		t.Run(testCase.name, func(t *testing.T) {
			respType, code, message, handlerRan := h.call(t, testCase.tool, testCase.input)
			if respType != "result" {
				t.Fatalf("want result, got type=%q code=%q message=%q", respType, code, message)
			}
			if !handlerRan {
				t.Fatal("handler did not run")
			}
			if received := h.receivedInput(); received != testCase.input {
				t.Fatalf("handler received %q, want the original %q", received, testCase.input)
			}
		})
	}

	rejected := []struct{ name, input string }{
		{"unknown-field", `{"dir_path":".","passthrough":1}`},
		{"unknown-field-with-convertible-integer", `{"dir_path":".","depth":2.0,"passthrough":1}`},
	}

	for _, testCase := range rejected {
		t.Run(testCase.name, func(t *testing.T) {
			respType, code, message, handlerRan := h.call(t, "list_dir", testCase.input)
			if respType != "error" || code != api.ErrInvalidParams {
				t.Fatalf("want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
			}
			if handlerRan {
				t.Fatal("handler ran even though params were rejected")
			}
			if !strings.Contains(message, "passthrough") {
				t.Errorf("error message %q does not mention the unknown field", message)
			}
		})
	}
}

// 文档 §6：部分字段可转、其他非法 → 整个请求拒绝，handler 未执行。
func TestLosslessConversion_PartialConversionRejectsWholeRequest(t *testing.T) {
	h := newToolHarness(t)

	cases := []struct{ name, input string }{
		{"convertible-plus-non-integral", `{"dir_path":".","depth":2.0,"limit":2.5}`},
		{"convertible-plus-wrong-type", `{"dir_path":".","depth":2.0,"recursive":"true"}`},
		{"convertible-plus-missing-required", `{"depth":2.0}`},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			respType, code, message, handlerRan := h.call(t, "list_dir", testCase.input)
			if respType != "error" || code != api.ErrInvalidParams {
				t.Fatalf("want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
			}
			if handlerRan {
				t.Fatal("handler ran even though the request as a whole was rejected")
			}
		})
	}
}

// 文档 §6：极端指数不展开，受限处理并拒绝；不得让请求长时间挂住。
func TestLosslessConversion_ExtremeExponentRejectedFast(t *testing.T) {
	h := newToolHarness(t)

	for _, value := range []string{"1e1000000000", "1e100000000", "1e1000000"} {
		t.Run(value, func(t *testing.T) {
			start := time.Now()
			respType, code, message, handlerRan := h.call(t, "list_dir", `{"dir_path":".","depth":`+value+`}`)
			elapsed := time.Since(start)

			if respType != "error" || code != api.ErrInvalidParams {
				t.Fatalf("want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
			}
			if handlerRan {
				t.Fatal("handler ran even though params were rejected")
			}
			if !strings.Contains(message, "depth") {
				t.Errorf("error message %q does not mention depth", message)
			}
			// 必须是「预算」拒绝，而不是验证器给的 type / 严格整数错误：
			// 这证明预算检查先于标准校验生效（标准校验才会去展开指数）。
			if !strings.Contains(message, "processing budget") {
				t.Errorf("error message %q is not the budget rejection (预算必须先于标准校验生效)", message)
			}
			if elapsed > timeLimitForBudget {
				t.Fatalf("%s took %v, want under %v (极端指数必须在预算内拒绝)", value, elapsed, timeLimitForBudget)
			}
		})
	}
}

// 文档 §6：转换幂等——把转换后的输入再发一次，结果不再变化。
func TestLosslessConversion_IsIdempotent(t *testing.T) {
	h := newToolHarness(t)

	if respType, code, message, _ := h.call(t, "list_dir", `{"dir_path":".","depth":2.000}`); respType != "result" {
		t.Fatalf("first call: want result, got type=%q code=%q message=%q", respType, code, message)
	}
	first := h.receivedInput()

	if respType, code, message, _ := h.call(t, "list_dir", first); respType != "result" {
		t.Fatalf("second call: want result, got type=%q code=%q message=%q", respType, code, message)
	}
	second := h.receivedInput()

	if first != second {
		t.Fatalf("conversion is not idempotent: %q -> %q", first, second)
	}
	if !strings.Contains(second, `"depth":2`) || strings.Contains(second, `"depth":2.`) {
		t.Fatalf("second pass changed the value: %q", second)
	}
}

// 转换只改整数字段，其他字段语义必须完全一致（字节可能因重新序列化而变化）。
func TestLosslessConversion_OtherFieldsKeepSemantics(t *testing.T) {
	h := newToolHarness(t)

	// 含需要转义的字符，重新序列化后字节形态会变，但语义不能变。
	input := `{"dir_path":"a<b/ü","depth":2.0,"recursive":true}`
	if respType, code, message, _ := h.call(t, "list_dir", input); respType != "result" {
		t.Fatalf("want result, got type=%q code=%q message=%q", respType, code, message)
	}

	want := map[string]interface{}{"dir_path": "a<b/ü", "depth": float64(2), "recursive": true}
	got := map[string]interface{}{}
	if err := json.Unmarshal([]byte(h.receivedInput()), &got); err != nil {
		t.Fatalf("handler input is not decodable: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("handler received %v, want %v", got, want)
	}
}

// --------------------------------------------------------------------------- //
// 转换范围：只有「带标记 + integer/integer|null」的字段被转换
// --------------------------------------------------------------------------- //

// conversionHarness 用一个合成 schema 注册单个工具，handler 记录实收入参。
type conversionHarness struct {
	dispatcher *api.Dispatcher
	client     *api.StdioClient
	session    api.Session
	stdout     *bytes.Buffer

	mu        sync.Mutex
	lastInput string
	calls     int
}

func newConversionHarness(t *testing.T, schema map[string]interface{}) *conversionHarness {
	t.Helper()

	h := &conversionHarness{dispatcher: api.NewDispatcher(), stdout: &bytes.Buffer{}}
	h.client = api.NewStdioClient(nil, h.stdout)
	definition := api.ToolDefinition{Name: "probe", Description: "probe", InputSchema: schema}
	handler := func(_ context.Context, _ api.Session, params json.RawMessage) (interface{}, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.calls++
		h.lastInput = string(params)
		return map[string]string{"ok": "1"}, nil
	}
	if err := h.dispatcher.RegisterWithSchema("probe", handler, definition); err != nil {
		t.Fatalf("register probe: %v", err)
	}

	h.session = api.NewSession()
	h.dispatcher.HandleRequest(h.session, h.client, []byte(`{"operation_id":"init","method":"initialize","input":{"protocolVersion":"0.3"}}`))
	h.stdout.Reset()
	return h
}

func (h *conversionHarness) call(t *testing.T, inputJSON string) (respType, code, message string, handlerRan bool) {
	t.Helper()

	h.mu.Lock()
	callsBefore := h.calls
	h.mu.Unlock()
	h.stdout.Reset()

	request := fmt.Sprintf(`{"operation_id":"1","method":"tool","tool":"probe","input":%s}`, inputJSON)
	h.dispatcher.HandleRequest(h.session, h.client, []byte(request))

	raw := append([]byte(nil), h.stdout.Bytes()...)
	if len(raw) == 0 {
		t.Fatalf("%s: no response written", inputJSON)
	}
	var envelope struct {
		Type  string      `json:"type"`
		Code  string      `json:"code"`
		Error interface{} `json:"error"`
	}
	final, err := lastProtocolMessage(raw)
	if err != nil {
		t.Fatalf("bad response: %v", err)
	}
	if err := json.Unmarshal(final, &envelope); err != nil {
		t.Fatalf("%s: response is not JSON: %v (%s)", inputJSON, err, raw)
	}
	text, _ := envelope.Error.(string)

	h.mu.Lock()
	callsAfter := h.calls
	h.mu.Unlock()
	return envelope.Type, envelope.Code, text, callsAfter > callsBefore
}

func (h *conversionHarness) received() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastInput
}

func conversionScopeSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"plain_number":    map[string]interface{}{"type": "number"},
			"unmarked_int":    map[string]interface{}{"type": "integer"},
			"marked_int":      map[string]interface{}{"type": "integer", api.StrictIntegerKeyword: true},
			"marked_nullable": map[string]interface{}{"type": []interface{}{"integer", "null"}, api.StrictIntegerKeyword: true},
			"marked_enum_int": map[string]interface{}{
				"type":                   "integer",
				"enum":                   []interface{}{2, 3},
				api.StrictIntegerKeyword: true,
			},
			"marked_array": map[string]interface{}{
				"type":  "array",
				"items": map[string]interface{}{"type": "integer", api.StrictIntegerKeyword: true},
			},
			"text": map[string]interface{}{"type": "string"},
		},
	}
}

func TestLosslessConversion_ScopeIsLimitedToMarkedIntegers(t *testing.T) {
	h := newConversionHarness(t, conversionScopeSchema())

	cases := []struct {
		name     string
		input    string
		wantSame bool // 必须逐字节原样交给 handler
		want     string
	}{
		// 普通 number 字段：2.0 不转换（标准 schema 本来就接受它）
		{"plain-number", `{"plain_number":2.0}`, true, ""},
		// 未带标记的 integer 字段：2.0 不转换（标记是转换的唯一开关）
		{"unmarked-integer", `{"unmarked_int":2.0}`, true, ""},
		// 带标记的 integer 字段：转换
		{"marked-integer", `{"marked_int":2.0}`, false, `{"marked_int":2}`},
		// 可空整数字段：null 不改写，2.0 照常转换
		{"marked-nullable-null", `{"marked_nullable":null}`, true, ""},
		{"marked-nullable-converted", `{"marked_nullable":2.0}`, false, `{"marked_nullable":2}`},
		// 数组元素：逐元素转换
		{"marked-array", `{"marked_array":[1.0,2e0]}`, false, `{"marked_array":[1,2]}`},
		// 枚举字段：转换后仍受 enum 约束
		{"marked-enum-converted", `{"marked_enum_int":2.0}`, false, `{"marked_enum_int":2}`},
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

// 转换后违反 enum 仍必须拒绝。
func TestLosslessConversion_ConvertedValueStillCheckedAgainstEnum(t *testing.T) {
	h := newConversionHarness(t, conversionScopeSchema())

	respType, code, message, handlerRan := h.call(t, `{"marked_enum_int":4.0}`)
	if respType != "error" || code != api.ErrInvalidParams {
		t.Fatalf("want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
	}
	if handlerRan {
		t.Fatal("handler ran even though the converted value is outside the enum")
	}
	if !strings.Contains(message, "marked_enum_int") {
		t.Errorf("error message %q does not mention marked_enum_int", message)
	}
}

// 非整数字段上出现 2.5 之类不行，但 2.0 在未标记的 integer 字段上仍按标准 schema 判定：
// 这条防的是「转换层被误当成放宽类型检查」。
func TestLosslessConversion_UnmarkedIntegerKeepsStandardBehaviour(t *testing.T) {
	h := newConversionHarness(t, conversionScopeSchema())

	// 标准 JSON Schema 认为 2.0 是整数，未标记字段照旧接受，且不改写原始 JSON。
	if respType, code, message, _ := h.call(t, `{"unmarked_int":2.0}`); respType != "result" {
		t.Fatalf("unmarked 2.0: want result, got type=%q code=%q message=%q", respType, code, message)
	}
	if received := h.received(); received != `{"unmarked_int":2.0}` {
		t.Fatalf("handler received %q, want the original text", received)
	}

	// 2.5 不是整数，标准 schema 直接拒。
	if respType, code, message, _ := h.call(t, `{"unmarked_int":2.5}`); respType != "error" || code != api.ErrInvalidParams {
		t.Fatalf("unmarked 2.5: want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
	}
}

// 位宽提醒：32 位目标下，超出 int32 的等值写法不转换（转换层按 strconv.IntSize 判范围）。
func TestLosslessConversion_RespectsTargetIntSize(t *testing.T) {
	if strconv.IntSize != 32 {
		t.Skip("只在 32 位目标上验证位宽相关的拒绝路径")
	}

	h := newToolHarness(t)
	respType, code, message, handlerRan := h.call(t, "list_dir", `{"dir_path":".","depth":2147483648.0}`)
	if respType != "error" || code != api.ErrInvalidParams {
		t.Fatalf("want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
	}
	if handlerRan {
		t.Fatal("handler ran even though the value is out of int32 range")
	}
}

// 预算阈值两侧（RPC 层）：贴着阈值内侧的输入照常进入标准校验，外侧的被预算提前拒。
//
// 阈值不是文档给的数，是本阶段自定的止损线，所以两侧都要有用例钉住，
// 免得后来人调阈值时只看到一侧变红。
func TestLosslessConversion_BudgetThresholdsAtRPCLevel(t *testing.T) {
	h := newToolHarness(t)

	atTextLimit := strings.Repeat("9", 4096)   // 4096 个字符：内侧
	overTextLimit := strings.Repeat("9", 4097) // 4097 个字符：外侧

	cases := []struct {
		name       string
		value      string
		wantBudget bool
		wantInMsg  string
	}{
		// 内侧：进入标准校验，被严格整数规则拒（越界且写法合法）
		{"text-length-at-limit", atTextLimit, false, "decimal integer literal"},
		// 外侧：预算提前拒绝
		{"text-length-over-limit", overTextLimit, true, "processing budget"},
		// 指数绝对值 1024 内侧：进入标准校验
		{"exponent-at-limit", "1e1024", false, "decimal integer literal"},
		// 指数绝对值 1025 外侧：预算拒绝
		{"exponent-over-limit", "1e1025", true, "processing budget"},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			start := time.Now()
			respType, code, message, handlerRan := h.call(t, "list_dir", `{"dir_path":".","depth":`+testCase.value+`}`)
			elapsed := time.Since(start)

			if respType != "error" || code != api.ErrInvalidParams {
				t.Fatalf("want %q, got type=%q code=%q message=%q", api.ErrInvalidParams, respType, code, message)
			}
			if handlerRan {
				t.Fatal("handler ran even though params were rejected")
			}
			if !strings.Contains(message, testCase.wantInMsg) {
				t.Fatalf("error message %q is missing %q", truncateForTest(message), testCase.wantInMsg)
			}
			if testCase.wantBudget && strings.Contains(message, "invalid parameter \"depth\": expected") {
				t.Fatalf("error message %q looks like a validation error, want the budget rejection", truncateForTest(message))
			}
			if elapsed > timeLimitForBudget {
				t.Fatalf("took %v, want under %v", elapsed, timeLimitForBudget)
			}
		})
	}
}

// truncateForTest 让超长错误文本在失败信息里可读。
func truncateForTest(s string) string {
	if len(s) <= 160 {
		return s
	}
	return s[:160] + "...[truncated]"
}
