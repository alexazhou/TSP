package api

// 数字处理预算（improve_01 阶段二的延伸，B321）。
//
// 背景：标准校验（jsonschema/v5）在判断 `type:"integer"` 时会把 json.Number 交给
// big.Rat 解析，指数会被展开成十进制数字串。`1e1000000000` 这种输入会让它在库内
// 因 SetString 失败返回 nil、随后 IsInt() 未判空而 panic；panic 被请求 goroutine 的
// recoverPanic 挡下 ⇒ 进程存活、其他请求正常，但**该请求永远不返回**。
// 更小的指数（如 1e100000000）不 panic，而是长时间占用 CPU 展开。
//
// 预算原来只挂在「带 x-gtsp-strict-integer 标记且进入转换计划的字段」上，所以未带
// 标记的 integer 字段与 anyOf/oneOf 分支仍会踩到。本文件把预算提到**解码层**：
// 请求里每一个被解码成 json.Number 的文本都先过预算，与字段类型、标记、分支全都无关，
// 并且发生在任何 schema 校验之前。
//
// 判断只看两件事，都是 O(长度) 且不做任何展开：
//  1. 数字文本本身是否过长；
//  2. 指数绝对值是否过大（超预算的数在 Go 数值类型里一定没有意义）。
//
// 正常写法（1e3、2.5e-3、2.0、2e0）不受影响。

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

const (
	// maxNumberTextLength 是单个数字文本的处理预算（字符数）。
	// Go int 最多 20 个字符，任何超过这个规模的字面量都不可能无损转换成 int；
	// float64 也只能表示到约 17 位有效数字。设上限同时给标准校验的 big.Rat
	// 展开设了一个上界，使单请求成本保持在微秒级。
	maxNumberTextLength = 4096

	// maxExponentMagnitude 是指数绝对值的预算。int64 上界约 9.2e18，
	// 因此 |指数| ≥ 19 必然越界——1024 是「不值得再算」的止损线，不是合法/非法
	// 分界线（越界判定仍由预算内的精确解析完成）。它把「需要展开的位数」钉在
	// 1024 + 20 位以内。
	maxExponentMagnitude = 1024
)

// checkNumberBudget 遍历已解码的 JSON 值，对每个 json.Number 的原始文本做预算检查。
//
// 与 schema 无关：不看字段类型、不看 x-gtsp-strict-integer 标记、也不管字段是否落在
// anyOf/oneOf 分支里——这是本层存在的意义。发现的第一个超预算数字即返回错误，
// 错误文本可直接作为 protocol/invalid_params 的 detail。
func checkNumberBudget(value interface{}) error {
	return walkNumberBudget(value, "")
}

func walkNumberBudget(value interface{}, path string) error {
	switch node := value.(type) {
	case json.Number:
		text := node.String()
		if numberBudgetExceeded(text) {
			return budgetExceeded(path, text)
		}
	case map[string]interface{}:
		// map 遍历顺序不稳定，排序保证同一输入每次报同一个字段。
		keys := make([]string, 0, len(node))
		for key := range node {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			childPath := key
			if path != "" {
				childPath = path + "." + key
			}
			if err := walkNumberBudget(node[key], childPath); err != nil {
				return err
			}
		}
	case []interface{}:
		for index := range node {
			if err := walkNumberBudget(node[index], fmt.Sprintf("%s[%d]", path, index)); err != nil {
				return err
			}
		}
	}
	return nil
}

// numberBudgetExceeded 判断数字文本是否超预算。只做长度与指数幅度的文本判断，
// 不解析数值、不展开指数——所以对 `1e1000000000` 这类输入的成本是常数级。
func numberBudgetExceeded(text string) bool {
	if len(text) > maxNumberTextLength {
		return true
	}

	index := strings.IndexAny(text, "eE")
	if index < 0 {
		return false
	}

	exponent := text[index+1:]
	if strings.HasPrefix(exponent, "+") || strings.HasPrefix(exponent, "-") {
		// 正负指数的幅度判据相同（1e-1000 展开后同样是 1000 位小数），符号只需剥掉。
		exponent = exponent[1:]
	}
	// JSON 允许指数有前导零（1e007），先去掉再按位数判，避免 "000001025" 这种方式绕过。
	exponent = strings.TrimLeft(exponent, "0")
	if exponent == "" {
		return false // 指数为 0
	}
	if len(exponent) > 4 {
		// 5 位以上的十进制指数必然超过 1024，不必解析。
		return true
	}

	magnitude, err := strconv.Atoi(exponent)
	if err != nil {
		// 理论上不会发生（解码后的 json.Number 一定合法）；保守按超预算处理。
		return true
	}
	return magnitude > maxExponentMagnitude
}

// budgetExceeded 报告「该数字超出处理预算」。这是给调用方的拒绝理由：
// 不再往下算，也就不可能挂住请求或让库内 panic。
func budgetExceeded(path, text string) error {
	if path == "" {
		path = "(root)"
	}
	return fmt.Errorf("invalid parameter %q: number %s exceeds the processing budget",
		path, truncateRenderedValue(text))
}
