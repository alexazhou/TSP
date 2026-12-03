package api

// 解码层数字预算的内部判据（#460 / B321）。
//
// 预算的判断函数必须只看文本（长度、指数幅度），不做任何数值解析或指数展开；
// 这两条决定了它对 `1e1000000000` 这种输入的成本是常数级，也决定了它不会误伤
// `1e3` / `2.5e-3` / `2.0` 这些正常写法。

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestNumberBudgetExceeded_NormalFormsAreAllowed(t *testing.T) {
	// 「不禁用科学计数法」的前提：这些写法必须一律放行。
	allowed := []string{
		"2",
		"2.0",
		"2e0",
		"1e3",
		"1.5e1",
		"2.5e-3",
		"1e1024",
		"1e-1024",
		"1E+1024",
		"1E-1024",
		"0",
		"-0.0",
		"1.7976931348623157e308", // float64 的最大值写法：指数 308 在预算内
		"5e-324",                 // float64 最小次正规数
		"1e001024",               // 指数前导零，实际仍是 1024
		"1e00000000001024",
		strings.Repeat("9", maxNumberTextLength), // 恰好等于长度上限
	}

	for _, text := range allowed {
		t.Run(text, func(t *testing.T) {
			if numberBudgetExceeded(text) {
				t.Fatalf("numberBudgetExceeded(%q) = true, want false（正常写法必须继续可用）", truncateRenderedValue(text))
			}
		})
	}
}

func TestNumberBudgetExceeded_ExtremeFormsAreRejected(t *testing.T) {
	rejected := []string{
		"1e1025",
		"1e-1025",
		"1e1000000",
		"1e100000000",
		"1e1000000000",
		"-1e999999999999999999999",
		"1e+100000000000000000000",
		"1e001025", // 前导零不能绕过
		"1e0000001025",
		strings.Repeat("9", maxNumberTextLength+1), // 长度上限 +1
	}

	for _, text := range rejected {
		t.Run(text, func(t *testing.T) {
			if !numberBudgetExceeded(text) {
				t.Fatalf("numberBudgetExceeded(%q) = false, want true", truncateRenderedValue(text))
			}
		})
	}
}

// 极端指数的判定必须是常数级：一旦有人改成「先展开再判断」，这里会超时。
func TestNumberBudgetExceeded_ExtremeExponentIsConstantTime(t *testing.T) {
	const limit = 2 * time.Second

	for _, text := range []string{"1e1000000000", "1e100000000", "-1e999999999999999999999"} {
		start := time.Now()
		if !numberBudgetExceeded(text) {
			t.Fatalf("numberBudgetExceeded(%q) = false, want true", text)
		}
		if elapsed := time.Since(start); elapsed > limit {
			t.Fatalf("numberBudgetExceeded(%q) took %v, want under %v", text, elapsed, limit)
		}
	}
}

// 预算与 schema 无关：遍历的是已解码的值，因此对象/数组/任意深度都能覆盖，
// 不需要（也不应该）依赖字段类型或 anyOf/oneOf 分支信息。
func TestCheckNumberBudget_WalksEveryNumber(t *testing.T) {
	big := json.Number("1e1000000000")

	cases := []struct {
		name     string
		input    interface{}
		wantPath string // 期望错误里出现的字段路径；空表示不应报错
	}{
		{"flat", map[string]interface{}{"depth": big}, "depth"},
		{"nested-object", map[string]interface{}{"outer": map[string]interface{}{"inner": big}}, "outer.inner"},
		{"array", map[string]interface{}{"items": []interface{}{json.Number("1"), big}}, "items[1]"},
		{"array-of-objects", map[string]interface{}{"items": []interface{}{map[string]interface{}{"n": big}}}, "items[0].n"},
		{"root-number", big, "(root)"},
		{"deep-mix", map[string]interface{}{"a": []interface{}{map[string]interface{}{"b": []interface{}{big}}}}, "a[0].b[0]"},
		{"no-numbers", map[string]interface{}{"s": "1e1000000000", "b": true, "n": nil}, ""},
		{"normal-numbers", map[string]interface{}{"i": json.Number("2.0"), "e": json.Number("1e3"), "f": json.Number("2.5e-3")}, ""},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := checkNumberBudget(testCase.input)
			if testCase.wantPath == "" {
				if err != nil {
					t.Fatalf("checkNumberBudget returned %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("checkNumberBudget returned nil, want a budget error for %q", testCase.wantPath)
			}
			message := err.Error()
			if !strings.Contains(message, "processing budget") {
				t.Fatalf("error = %q, want the budget message", message)
			}
			if !strings.Contains(message, `"`+testCase.wantPath+`"`) {
				t.Fatalf("error = %q, want it to point at %q", message, testCase.wantPath)
			}
			if strings.Contains(message, "expected") {
				t.Fatalf("error = %q, want no validator wording（预算必须先于校验）", message)
			}
		})
	}
}

// 同一输入里有多个超预算数字时，报错必须是确定的（map 遍历顺序不稳定，需排序）。
func TestCheckNumberBudget_ReportsDeterministically(t *testing.T) {
	input := map[string]interface{}{
		"zeta":  json.Number("1e1000000000"),
		"alpha": json.Number("1e1000000000"),
		"mid":   json.Number("1e1000000000"),
	}

	for attempt := 0; attempt < 20; attempt++ {
		err := checkNumberBudget(input)
		if err == nil {
			t.Fatal("checkNumberBudget returned nil, want a budget error")
		}
		if !strings.Contains(err.Error(), `"alpha"`) {
			t.Fatalf("attempt %d: error = %q, want it to always report the first field alphabetically", attempt, err.Error())
		}
	}
}
