package tools

// 「schema 与 Go 类型一致」的实测判据（improve_01 第一阶段，文档 §5 原文要求
// 「通过实际解码验证 schema 与 Go 类型一致」）。
//
// 判据不是读代码比对，而是真的走一遍 json.Unmarshal：
//   - 规则放行的字面量，解码进对应整数字段必须成功且数值相等；
//   - 规则最终拒绝的字面量（2.5 / "2" / true / 越界），encoding/json 解码也必须失败。
//
// 后半条证明没有少拒：凡是规则拒绝的写法，Go 确实解不出来。
// 前半条证明没有多拒：凡是规则接受的写法，Go 确实解得出来。
//
// 2.0 / 2e0 / 1.5e1 属于第三类：Go 解不出来，但第二阶段的无损转换层会先把它们改写成
// 等值十进制整数字面量再交给 handler，所以规则不拒它们（见
// TestConvertedLiteralsDecodeIntoIntegerFields）。
//
// 位宽说明：process_output 的 stdout_offset / stderr_offset 在 Go 侧是 *int64（不是
// 文档假设的 int/*int），所以每个用例显式声明目标字段的位宽，越界值按该位宽计算。
// 当前发布的构建目标为 linux/darwin/windows × amd64/arm64（均 64 位），平台 int 与
// int64 同宽，扩展插件的 strconv.IntSize 检查与实际字段类型一致。

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"testing"
)

// integerDecodeCase 把一个整数字段绑定到真实的 Go 参数结构上。
type integerDecodeCase struct {
	tool   string
	field  string
	width  int                     // 目标字段位宽：0 = 跟随平台 int，32 / 64 = 显式
	target func() interface{}      // 返回指向参数结构的指针
	value  func(interface{}) int64 // 从解码结果里读出该字段
}

func integerDecodeCases() []integerDecodeCase {
	return []integerDecodeCase{
		{"list_dir", "depth", 0,
			func() interface{} { return &ListDirParams{} },
			func(v interface{}) int64 { return int64(v.(*ListDirParams).Depth) }},
		{"list_dir", "limit", 0,
			func() interface{} { return &ListDirParams{} },
			func(v interface{}) int64 { return int64(v.(*ListDirParams).Limit) }},
		{"read_file", "start_line", 0,
			func() interface{} { return &ReadFileParams{} },
			func(v interface{}) int64 { return int64(v.(*ReadFileParams).StartLine) }},
		{"read_file", "end_line", 0,
			func() interface{} { return &ReadFileParams{} },
			func(v interface{}) int64 { return int64(v.(*ReadFileParams).EndLine) }},
		{"grep_search", "context", 0,
			func() interface{} { return &GrepSearchParams{} },
			func(v interface{}) int64 { return int64(v.(*GrepSearchParams).Context) }},
		{"grep_search", "total_max_matches", 0,
			func() interface{} { return &GrepSearchParams{} },
			func(v interface{}) int64 { return int64(v.(*GrepSearchParams).TotalMaxMatches) }},
		{"grep_search", "max_matches_per_file", 0,
			func() interface{} { return &GrepSearchParams{} },
			func(v interface{}) int64 { return int64(v.(*GrepSearchParams).MaxMatchesPerFile) }},
		{"execute_bash", "task_timeout", 0,
			func() interface{} { return &ExecuteBashParams{} },
			func(v interface{}) int64 { return int64(v.(*ExecuteBashParams).TaskTimeout) }},
		{"process_output", "timeout", 0,
			func() interface{} { return &processOutputParams{} },
			func(v interface{}) int64 { return int64(*v.(*processOutputParams).Timeout) }},
		{"process_output", "stdout_offset", 64,
			func() interface{} { return &processOutputParams{} },
			func(v interface{}) int64 { return *v.(*processOutputParams).StdoutOffset }},
		{"process_output", "stderr_offset", 64,
			func() interface{} { return &processOutputParams{} },
			func(v interface{}) int64 { return *v.(*processOutputParams).StderrOffset }},
		{"process_output", "tail_lines", 0,
			func() interface{} { return &processOutputParams{} },
			func(v interface{}) int64 { return int64(*v.(*processOutputParams).TailLines) }},
	}
}

// widthLimits 按用例声明的位宽给出 int 上下界。
func widthLimits(width int) (minValue int64, maxValue int64) {
	switch {
	case width == 32:
		return math.MinInt32, math.MaxInt32
	case width == 64:
		return math.MinInt64, math.MaxInt64
	case strconv.IntSize == 32:
		return math.MinInt32, math.MaxInt32
	default:
		return math.MinInt64, math.MaxInt64
	}
}

// 规则放行的字面量，必须能被目标整数字段真正解出来，且数值一致。
func TestIntegerFieldsDecodeForAcceptedLiterals(t *testing.T) {
	for _, decodeCase := range integerDecodeCases() {
		minValue, maxValue := widthLimits(decodeCase.width)

		accepted := []struct {
			literal string
			want    int64
		}{
			{"0", 0},
			{"2", 2},
			{"-1", -1},
			{strconv.FormatInt(maxValue, 10), maxValue},
			{strconv.FormatInt(minValue, 10), minValue},
		}

		for _, candidate := range accepted {
			t.Run(fmt.Sprintf("%s.%s=%s", decodeCase.tool, decodeCase.field, candidate.literal), func(t *testing.T) {
				payload := fmt.Sprintf(`{%q:%s}`, decodeCase.field, candidate.literal)
				target := decodeCase.target()
				if err := json.Unmarshal([]byte(payload), target); err != nil {
					t.Fatalf("decoding %s failed: %v (规则接受该字面量，Go 必须也能解出来)", payload, err)
				}
				if got := decodeCase.value(target); got != candidate.want {
					t.Fatalf("%s decoded to %d, want %d", decodeCase.field, got, candidate.want)
				}
			})
		}
	}
}

// 规则拒绝的字面量，encoding/json 解码进该整数字段也必须失败。
func TestIntegerFieldsFailDecodingForRejectedLiterals(t *testing.T) {
	for _, decodeCase := range integerDecodeCases() {
		minValue, maxValue := widthLimits(decodeCase.width)
		aboveRange := new(big.Int).Add(new(big.Int).SetInt64(maxValue), big.NewInt(1)).String()
		belowRange := new(big.Int).Sub(new(big.Int).SetInt64(minValue), big.NewInt(1)).String()

		rejected := []struct {
			name    string
			literal string
		}{
			{"non-integral", "2.5"},
			{"string", `"2"`},
			{"boolean", "true"},
			{"above-range", aboveRange},
			{"below-range", belowRange},
		}

		for _, candidate := range rejected {
			t.Run(fmt.Sprintf("%s.%s=%s", decodeCase.tool, decodeCase.field, candidate.name), func(t *testing.T) {
				payload := fmt.Sprintf(`{%q:%s}`, decodeCase.field, candidate.literal)
				target := decodeCase.target()
				if err := json.Unmarshal([]byte(payload), target); err == nil {
					t.Fatalf("%s decoded successfully, but the strict-integer rule rejects it; "+
						"schema 与 Go 类型的口径不一致（校验比 Go 更严，会拒掉本来能用的输入）", payload)
				}
			})
		}
	}
}

// 转换层改写的字面量必须能被目标整数字段解出来，且数值精确相等。
//
// 这条同时说明转换层是必需的：原始写法（2.0 / 2e0 / 1.5e1）Go 解不出来，
// 只有先改写成十进制整数字面量才能进 int。
func TestConvertedLiteralsDecodeIntoIntegerFields(t *testing.T) {
	conversions := []struct {
		name      string
		original  string
		converted string
		want      int64
	}{
		{"decimal-notation", "2.0", "2", 2},
		{"exponent-notation", "2e0", "2", 2},
		{"exponent-with-fraction", "1.5e1", "15", 15},
		{"negative-decimal", "-2.0", "-2", -2},
		{"negative-zero", "-0.0", "0", 0},
		{"large-precision", "9007199254740993.0", "9007199254740993", 9007199254740993},
	}

	for _, decodeCase := range integerDecodeCases() {
		for _, candidate := range conversions {
			if decodeCase.width == 32 && candidate.want > math.MaxInt32 {
				continue // 32 位目标放不下该值，转换层会因越界保留原值
			}
			t.Run(fmt.Sprintf("%s.%s=%s", decodeCase.tool, decodeCase.field, candidate.name), func(t *testing.T) {
				originalPayload := fmt.Sprintf(`{%q:%s}`, decodeCase.field, candidate.original)
				if err := json.Unmarshal([]byte(originalPayload), decodeCase.target()); err == nil {
					t.Fatalf("%s 居然被 encoding/json 直接解出来了：转换层的必要性论证需要更新", originalPayload)
				}

				convertedPayload := fmt.Sprintf(`{%q:%s}`, decodeCase.field, candidate.converted)
				target := decodeCase.target()
				if err := json.Unmarshal([]byte(convertedPayload), target); err != nil {
					t.Fatalf("decoding %s failed: %v (转换层给的等值字面量，Go 必须能解出来)", convertedPayload, err)
				}
				if got := decodeCase.value(target); got != candidate.want {
					t.Fatalf("%s decoded to %d, want %d", decodeCase.field, got, candidate.want)
				}
			})
		}
	}
}

// 每个工具的最小合法输入必须能解码进对应的参数结构：
// 这条防的是「schema 说必填 string，Go 结构其实是别的类型」这类漂移。
func TestMinimalToolInputsDecode(t *testing.T) {
	cases := []struct {
		tool    string
		payload string
		target  interface{}
	}{
		{"list_dir", `{"dir_path":"."}`, &ListDirParams{}},
		{"read_file", `{"file_path":"a.txt"}`, &ReadFileParams{}},
		{"read_image", `{"file_path":"a.png"}`, &ReadImageParams{}},
		{"write_file", `{"file_path":"a.txt","content":"x"}`, &WriteFileParams{}},
		{"edit", `{"file_path":"a.txt","old_string":"a","new_string":"b"}`, &EditParams{}},
		{"grep_search", `{"pattern":"x"}`, &GrepSearchParams{}},
		{"glob", `{"pattern":"*.go"}`, &GlobParams{}},
		{"execute_bash", `{"command":"true"}`, &ExecuteBashParams{}},
		{"process_output", `{"process_id":"p1"}`, &processOutputParams{}},
	}

	for _, testCase := range cases {
		t.Run(testCase.tool, func(t *testing.T) {
			if err := json.Unmarshal([]byte(testCase.payload), testCase.target); err != nil {
				t.Fatalf("%s minimal input does not decode into its Go params struct: %v", testCase.tool, err)
			}
		})
	}
}
