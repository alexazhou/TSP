package api

// 无损整数转换层的内部判据（improve_01 第二阶段，文档 §6）。
//
// 这里直接测转换函数本身：小数位、指数、正负零、上下界、极端指数这些边界，
// 通过 RPC 观察成本太高且失败信息不明确；RPC 层面的端到端判据在
// test/unit/lossless_int_conversion_test.go。
//
// 关键要求（文档原文）：
//   - 全程不得经 float32/float64，不能用误差容忍或近似相等；
//   - 2.0 → 2、2e0 → 2、1.5e1 → 15；
//   - 有非零小数部分 / 越界 / 无法确定 → 保留原值不修正；
//   - 极端指数先按位数与目标范围判定，不生成展开后的巨大数字。

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"testing"
	"time"
)

// budgetTimeLimit 是单个数字文本的处理时间上限。带预算的实现耗时在微秒级；
// 一旦有人把「先判预算」改成「先展开再判断」，这里会立刻超时。
const budgetTimeLimit = 2 * time.Second

func TestExactIntegerLiteral_ConvertsLosslessly(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		// 文档 §6 验收表的取值
		{"2.0", "2"},
		{"2.000", "2"},
		{"2e0", "2"},
		{"1.5e1", "15"},
		{"-2.0", "-2"},
		{"-0.0", "0"},

		// 零的各种写法都等于 0，且不留负号
		{"0.0", "0"},
		{"0.000", "0"},
		{"0e10", "0"},
		{"-0.000e5", "0"},
		{"0.0e-5", "0"},

		// 指数与小数位互相抵消（含大小写 E）
		{"1e1", "10"},
		{"1E1", "10"},
		{"-1e1", "-10"},
		{"2.0e1", "20"},
		{"1.5e2", "150"},
		{"150e-1", "15"},
		{"10e-1", "1"},
		{"0.0001e4", "1"},
		{"1.0e0", "1"},
		{"123.456e3", "123456"},
		{"123.4560e3", "123456"},

		// 前导零：JSON 不允许，文本层面的处理仍然要正确
		{"007.0", "7"},
	}

	for _, testCase := range cases {
		t.Run(testCase.text, func(t *testing.T) {
			literal, exact, err := exactIntegerLiteral(testCase.text)
			if err != nil {
				t.Fatalf("exactIntegerLiteral(%q) returned error: %v", testCase.text, err)
			}
			if !exact {
				t.Fatalf("exactIntegerLiteral(%q): want exact, got not-exact", testCase.text)
			}
			if literal != testCase.want {
				t.Fatalf("exactIntegerLiteral(%q) = %q, want %q", testCase.text, literal, testCase.want)
			}

			// 精确相等：用有理数比较数学值，绝不经过 float64。
			original := mustRat(t, testCase.text)
			converted := mustRat(t, literal)
			if original.Cmp(converted) != 0 {
				t.Fatalf("%q (=%s) != %q (=%s)", testCase.text, original.RatString(), literal, converted.RatString())
			}

			// 幂等：转换结果再走一遍转换函数必须不再变化。
			again, exactAgain, err := exactIntegerLiteral(literal)
			if err != nil || !exactAgain || again != literal {
				t.Fatalf("conversion is not idempotent: %q -> %q -> %q (exact=%v err=%v)", testCase.text, literal, again, exactAgain, err)
			}
		})
	}
}

func TestExactIntegerLiteral_RefusesNonIntegralValues(t *testing.T) {
	cases := []string{
		"2.5",
		"2.0000000000000001", // float64 会舍入成 2.0，必须按文本判定为非整数
		"0.0000000000000001",
		"15e-1",
		"0.0001e3",
		"-2.5",
		"1e-1",
		"-1e-1000",
	}

	for _, text := range cases {
		t.Run(text, func(t *testing.T) {
			literal, exact, err := exactIntegerLiteral(text)
			if err != nil {
				t.Fatalf("exactIntegerLiteral(%q) returned unexpected error: %v", text, err)
			}
			if exact {
				t.Fatalf("exactIntegerLiteral(%q) = %q, want not-exact", text, literal)
			}
		})
	}
}

func TestExactIntegerLiteral_RefusesOutOfRange(t *testing.T) {
	maxValue := strconv.FormatInt(math.MaxInt64, 10)
	minValue := strconv.FormatInt(math.MinInt64, 10)
	if strconv.IntSize == 32 {
		maxValue = strconv.FormatInt(math.MaxInt32, 10)
		minValue = strconv.FormatInt(math.MinInt32, 10)
	}

	// 边界本身的等值小数写法：必须精确转换成功。
	for _, text := range []string{maxValue + ".0", minValue + ".0"} {
		t.Run("in-range-"+text, func(t *testing.T) {
			literal, exact, err := exactIntegerLiteral(text)
			if err != nil {
				t.Fatalf("exactIntegerLiteral(%q) returned error: %v", text, err)
			}
			if !exact {
				t.Fatalf("exactIntegerLiteral(%q): want exact", text)
			}
			if want := strings.TrimSuffix(text, ".0"); literal != want {
				t.Fatalf("exactIntegerLiteral(%q) = %q, want %q", text, literal, want)
			}
		})
	}

	// 边界外：不转换（交给严格规则拒绝，而不是悄悄截断或回绕）。
	for _, text := range []string{
		"9223372036854775808.0",  // 2^63
		"-9223372036854775809.0", // -2^63-1
		"1e19",
	} {
		t.Run("out-of-range-"+text, func(t *testing.T) {
			literal, exact, err := exactIntegerLiteral(text)
			if err != nil {
				// 指数类越界允许直接报预算错误，但绝不能返回一个转换结果。
				return
			}
			if exact {
				t.Fatalf("exactIntegerLiteral(%q) = %q, want not-exact", text, literal)
			}
		})
	}
}

// 极端指数必须在预算内提前失败，不允许展开成巨大数字：阶段一实测
// depth:1e100000000 会让标准校验的 integer 判定卡死 30s 以上仍未返回。
func TestExactIntegerLiteral_ExtremeExponentStaysWithinBudget(t *testing.T) {
	cases := []string{
		"1e1000000000",
		"1e100000000",
		"-1e999999999999999999999",
		"1e100000",
		"1e1025",
	}

	for _, text := range cases {
		t.Run(text, func(t *testing.T) {
			start := time.Now()
			_, exact, err := exactIntegerLiteral(text)
			elapsed := time.Since(start)

			if err == nil {
				t.Fatalf("exactIntegerLiteral(%q): want a budget error, got exact=%v", text, exact)
			}
			if elapsed > budgetTimeLimit {
				t.Fatalf("exactIntegerLiteral(%q) took %v, want under %v", text, elapsed, budgetTimeLimit)
			}
		})
	}
}

// 转换计划只能覆盖「带标记 + integer/integer|null」的字段，且必须走 properties / items。
func TestBuildConversionPlan_Scope(t *testing.T) {
	schema := map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"plain_number":    map[string]interface{}{"type": "number"},
			"unmarked_int":    map[string]interface{}{"type": "integer"},
			"marked_int":      map[string]interface{}{"type": "integer", StrictIntegerKeyword: true},
			"marked_nullable": map[string]interface{}{"type": []interface{}{"integer", "null"}, StrictIntegerKeyword: true},
			"marked_string":   map[string]interface{}{"type": "string", StrictIntegerKeyword: true},
			"marked_multi":    map[string]interface{}{"type": []interface{}{"integer", "string"}, StrictIntegerKeyword: true},
			"marked_array": map[string]interface{}{
				"type":  "array",
				"items": map[string]interface{}{"type": "integer", StrictIntegerKeyword: true},
			},
			"nested": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"deep_int": map[string]interface{}{"type": "integer", StrictIntegerKeyword: true},
				},
			},
			"ambiguous": map[string]interface{}{
				"anyOf": []interface{}{
					map[string]interface{}{"type": "integer", StrictIntegerKeyword: true},
					map[string]interface{}{"type": "string"},
				},
			},
		},
	}

	got := map[string]bool{}
	for _, target := range buildConversionPlan(schema) {
		got[renderPlanPath(target)] = true
	}

	want := []string{"marked_int", "marked_nullable", "marked_array[*]", "nested.deep_int"}
	for _, path := range want {
		if !got[path] {
			t.Errorf("conversion plan is missing %q (got %v)", path, got)
		}
	}
	for _, path := range []string{"plain_number", "unmarked_int", "marked_string", "marked_multi", "ambiguous"} {
		if got[path] {
			t.Errorf("conversion plan must not include %q (got %v)", path, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("conversion plan = %v, want exactly %v", got, want)
	}
}

// 候选构造只改目标字段，其余字段保持原值。
func TestApplyConversionPlan_OnlyTouchesTargets(t *testing.T) {
	plan := []conversionTarget{
		{segments: []pathSegment{{key: "depth"}}},
		{segments: []pathSegment{{key: "patterns"}, {anyIndex: true}}},
	}

	input := map[string]interface{}{
		"depth":    json.Number("2.0"),
		"limit":    json.Number("7.5"), // 不在计划里：必须原样保留
		"patterns": []interface{}{json.Number("1.0"), "x", json.Number("2.5")},
	}
	originalInput := input
	before, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal original input: %v", err)
	}

	// 与 prepareInput 的做法一致：转换作用在深拷贝上，收到的原文保持不变。
	candidate, ok := deepCopyJSON(input).(map[string]interface{})
	if !ok {
		t.Fatal("deepCopyJSON did not return an object")
	}
	applied, err := applyConversionPlan(candidate, plan)
	if err != nil {
		t.Fatalf("applyConversionPlan: %v", err)
	}
	input = candidate

	if got := numberText(input["depth"]); got != "2" {
		t.Errorf("depth = %s, want 2", got)
	}
	if got := numberText(input["limit"]); got != "7.5" {
		t.Errorf("limit = %s, want it untouched (7.5)", got)
	}
	patterns := input["patterns"].([]interface{})
	if got := numberText(patterns[0]); got != "1" {
		t.Errorf("patterns[0] = %s, want 1", got)
	}
	if patterns[1] != "x" {
		t.Errorf("patterns[1] = %v, want the string untouched", patterns[1])
	}
	if got := numberText(patterns[2]); got != "2.5" {
		t.Errorf("patterns[2] = %s, want it untouched (non-integral)", got)
	}

	if len(applied) != 2 {
		t.Fatalf("applied = %v, want 2 conversions", applied)
	}
	if applied[0].path != "depth" || applied[0].before != "2.0" || applied[0].after != "2" {
		t.Errorf("applied[0] = %+v", applied[0])
	}
	if applied[1].path != "patterns[0]" || applied[1].before != "1.0" || applied[1].after != "1" {
		t.Errorf("applied[1] = %+v", applied[1])
	}

	// 原始值不能被改写：转换只在副本上生效，原文逐字节不变。
	afterCopy, err := json.Marshal(originalInput)
	if err != nil {
		t.Fatalf("marshal original input: %v", err)
	}
	if string(before) != string(afterCopy) {
		t.Errorf("original input changed: %s -> %s", before, afterCopy)
	}
	if !strings.Contains(string(afterCopy), `"depth":2.0`) {
		t.Errorf("original input lost the original number text: %s", afterCopy)
	}
}

func renderPlanPath(target conversionTarget) string {
	var builder strings.Builder
	for index, segment := range target.segments {
		if segment.anyIndex {
			builder.WriteString("[*]")
			continue
		}
		if index > 0 {
			builder.WriteString(".")
		}
		builder.WriteString(segment.key)
	}
	return builder.String()
}

// numberText 把候选里的值还原成文本，便于断言「原样保留」。
func numberText(value interface{}) string {
	if number, ok := value.(json.Number); ok {
		return number.String()
	}
	return fmt.Sprint(value)
}

func mustRat(t *testing.T, text string) *big.Rat {
	t.Helper()
	rat, ok := new(big.Rat).SetString(text)
	if !ok {
		t.Fatalf("test setup: %q is not a rational literal", text)
	}
	return rat
}

// 预算阈值两侧各取一点：阈值内必须继续精确判断（不误伤合法输入），阈值外必须提前拒绝。
//
// 阈值不是文档给的数，是本阶段自定的止损线，所以两侧都要有判据钉住：
//   - 文本长度 4096 / 4097（单个数十年文本的字符数）
//   - 指数绝对值 1024 / 1025
func TestBudgetThresholds_BothSides(t *testing.T) {
	literalAtLimit := strings.Repeat("9", maxNumberTextLength)     // 4096 位十进制整数字面量
	literalOverLimit := strings.Repeat("9", maxNumberTextLength+1) // 4097 位

	cases := []struct {
		name    string
		text    string
		wantErr bool
	}{
		{"text-length-at-limit", literalAtLimit, false},
		{"text-length-over-limit", literalOverLimit, true},
		{"exponent-positive-at-limit", "1e1024", false},
		{"exponent-positive-over-limit", "1e1025", true},
		{"exponent-negative-at-limit", "1e-1024", false},
		{"exponent-negative-over-limit", "1e-1025", true},
		{"negative-sign-at-limit", "-1e1024", false},
		{"negative-sign-over-limit", "-1e1025", true},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			// convertElement 是请求期的真正入口：文本长度预算在这里判。
			start := time.Now()
			result, converted, err := convertElement(json.Number(testCase.text), "depth")
			elapsed := time.Since(start)

			switch {
			case testCase.wantErr && err == nil:
				t.Fatalf("convertElement(<%d chars>): want a budget error, got converted=%v literal=%q",
					len(testCase.text), converted, truncateRenderedValue(result.conversion.after))
			case !testCase.wantErr && err != nil:
				t.Fatalf("convertElement(<%d chars>): want no error, got %v", len(testCase.text), err)
			}
			if elapsed > budgetTimeLimit {
				t.Fatalf("convertElement(<%d chars>) took %v, want under %v", len(testCase.text), elapsed, budgetTimeLimit)
			}
			// 阈值内但越界：不转换，交给严格规则拒（预算判定与范围判定是两件事）。
			if !testCase.wantErr && converted {
				t.Fatalf("convertElement(<%d chars>) converted to %q: 超过 Go int 范围的值不应被转换",
					len(testCase.text), truncateRenderedValue(result.conversion.after))
			}
		})
	}
}

// 预算检查必须先于标准校验：超预算的输入返回的是预算错误，而不是验证器给出的
// type / 严格整数错误——这证明请求根本没进入可能展开指数的标准校验运算。
func TestPrepareInput_BudgetRunsBeforeSchemaValidation(t *testing.T) {
	compiled, err := compileToolValidator("budget_probe", map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"depth": map[string]interface{}{"type": "integer", StrictIntegerKeyword: true},
		},
	})
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	if compiled == nil {
		t.Fatal("compileToolValidator returned nil for a valid schema")
	}

	_, _, err = compiled.prepareInput(json.RawMessage(`{"depth":1e1000000000}`))
	if err == nil {
		t.Fatal("want an error for an out-of-budget exponent")
	}
	message := err.Error()
	if !strings.Contains(message, "processing budget") {
		t.Fatalf("error = %q, want the budget message (预算必须先于标准校验生效)", message)
	}
	if strings.Contains(message, "expected") {
		t.Fatalf("error = %q, want the budget message, not a validation error", message)
	}
}
