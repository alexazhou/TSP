package api

// 验证前的无损整数转换层（improve_01 第二阶段）。
//
// 第一阶段只接受十进制整数字面量，2.0 / 2e0 这类「数学上是整数、写法不是」的输入
// 一律被拒。本层在验证之前按工具 schema 构造候选：只把标注了
// x-gtsp-strict-integer 且类型为 integer / integer|null 的字段做**无损**转换
// （2.0 → 2、2e0 → 2、1.5e1 → 15），其余一律保持原样交给第一阶段验证。
//
// 三个硬约束：
//  1. 精确：全程十进制文本运算 + strconv.ParseInt，绝不经过 float32/float64，
//     也不用误差容忍或近似相等判断；
//  2. 不改写原始 input：候选是深拷贝，原始 JSON 仍用于日志与诊断；
//  3. 验证与执行一致：验证的就是候选，handler 收到的是同一个候选序列化后的 JSON。
//
// 转换层不是验证器插件：它只负责准备候选，判断合法性仍是第一阶段那一套规则。

import (
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
)

const (
	// maxNumberTextLength 是单个数字文本的处理预算（字符数）。
	// Go int 最多 20 个字符，任何超过这个规模的字面量都不可能无损转换；设上限是为了
	// 不把巨量数字送进标准验证器——实测阶段一收到 depth:1e100000000 时，标准校验的
	// integer 判定会用 big.Rat 展开指数，请求 goroutine 卡死 30s 以上仍未返回。
	maxNumberTextLength = 4096

	// maxExponentMagnitude 是指数绝对值的预算。int64 的可表示范围只到 1e19，
	// 指数绝对值超过该预算的数一定无法无损转换。
	maxExponentMagnitude = 1024

	// maxConvertedDigits 是转换结果允许的最大位数（同样远超 int 的 20 位）。
	maxConvertedDigits = 1024
)

// logConversions 记录无损转换明细。
//
// 原始请求已由 HandleRequest 完整记过（→ 行），这里只补「改了什么」，便于事后核对
// 「handler 实际收到的为什么是 2 而不是 2.0」。每段都限长，避免大数字原文刷日志。
func logConversions(sessionLogger *SessionLogger, toolName string, conversions []conversion) {
	var builder strings.Builder
	builder.WriteString("↔ lossless integer conversion ")
	builder.WriteString(toolName)
	for _, item := range conversions {
		fmt.Fprintf(&builder, " | %s: %s -> %s",
			item.path,
			truncateRenderedValue(item.before),
			truncateRenderedValue(item.after))
	}
	line := truncateForLog(builder.String())
	if sessionLogger != nil {
		sessionLogger.Printf("%s", line)
	} else {
		log.Printf("%s", line)
	}
}

// conversion 记录一次实际发生的无损转换，用于日志与判据。
type conversion struct {
	path   string // 可读字段路径，如 depth / ignore_patterns[1]
	before string // 原始数字文本
	after  string // 转换后的十进制整数字面量
}

// internalPreparationError 表示「入参预处理自身出错」（例如候选序列化失败），
// 属于服务端问题，调用方应把它映射为 server/internal_error 而不是参数错误。
type internalPreparationError struct {
	err error
}

func (e internalPreparationError) Error() string { return e.err.Error() }
func (e internalPreparationError) Unwrap() error { return e.err }

// pathSegment 是转换计划里的一步：对象键，或数组的任意下标。
type pathSegment struct {
	key      string
	anyIndex bool
}

// conversionTarget 描述一个需要无损整数转换的字段位置。
type conversionTarget struct {
	segments []pathSegment
}

// buildConversionPlan 从工具 schema 构建转换计划。
//
// 只走 properties 与明确的 items 路径；anyOf / oneOf 之类无法唯一确定目标类型的分支
// 不猜测，直接不生成转换入口（保留原值交给验证器）。
func buildConversionPlan(schema map[string]interface{}) []conversionTarget {
	var targets []conversionTarget

	var walk func(node map[string]interface{}, path []pathSegment)
	walk = func(node map[string]interface{}, path []pathSegment) {
		if isStrictIntegerTarget(node) {
			targets = append(targets, conversionTarget{segments: append([]pathSegment(nil), path...)})
		}

		if properties, ok := node["properties"].(map[string]interface{}); ok {
			// map 遍历顺序不稳定，排序保证计划与日志顺序固定。
			keys := make([]string, 0, len(properties))
			for key := range properties {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				child, ok := properties[key].(map[string]interface{})
				if !ok {
					continue
				}
				walk(child, append(path, pathSegment{key: key}))
			}
		}

		if items, ok := node["items"].(map[string]interface{}); ok {
			walk(items, append(path, pathSegment{anyIndex: true}))
		}
	}

	walk(schema, nil)
	return targets
}

// isStrictIntegerTarget 判断该 schema 节点是否是需要无损转换的整数字段：
// 带严格整数标记，且类型为 integer 或 integer|null（多类型/其他类型不猜）。
func isStrictIntegerTarget(node map[string]interface{}) bool {
	if node[StrictIntegerKeyword] != true {
		return false
	}

	switch typeSpec := node["type"].(type) {
	case string:
		return typeSpec == "integer"
	case []interface{}:
		hasInteger := false
		for _, item := range typeSpec {
			switch item {
			case "integer":
				hasInteger = true
			case "null":
				// null 只是可空声明，不影响目标类型
			default:
				return false
			}
		}
		return hasInteger
	}
	return false
}

// applyConversionPlan 在候选上就地应用转换计划，返回实际发生的转换。
func applyConversionPlan(candidate interface{}, plan []conversionTarget) ([]conversion, error) {
	var applied []conversion
	for _, target := range plan {
		changes, err := applyConversionTarget(candidate, target.segments, "")
		if err != nil {
			return nil, err
		}
		applied = append(applied, changes...)
	}
	return applied, nil
}

// applyConversionTarget 沿路径走到目标字段并就地替换（candidate 是可安全修改的副本）。
func applyConversionTarget(node interface{}, segments []pathSegment, prefix string) ([]conversion, error) {
	if len(segments) == 0 {
		return nil, nil
	}

	segment := segments[0]
	isLast := len(segments) == 1

	if segment.anyIndex {
		array, ok := node.([]interface{})
		if !ok {
			return nil, nil
		}
		var applied []conversion
		for index := range array {
			elementPath := fmt.Sprintf("%s[%d]", prefix, index)
			if isLast {
				change, ok, err := convertElement(array[index], elementPath)
				if err != nil {
					return nil, err
				}
				if ok {
					array[index] = change.replacement
					applied = append(applied, change.conversion)
				}
				continue
			}
			sub, err := applyConversionTarget(array[index], segments[1:], elementPath)
			if err != nil {
				return nil, err
			}
			applied = append(applied, sub...)
		}
		return applied, nil
	}

	object, ok := node.(map[string]interface{})
	if !ok {
		return nil, nil
	}
	child, exists := object[segment.key]
	if !exists {
		return nil, nil
	}

	fieldPath := segment.key
	if prefix != "" {
		fieldPath = prefix + "." + segment.key
	}

	if isLast {
		change, ok, err := convertElement(child, fieldPath)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
		object[segment.key] = change.replacement
		return []conversion{change.conversion}, nil
	}

	return applyConversionTarget(child, segments[1:], fieldPath)
}

// conversionResult 是 convertElement 的返回值。用结构体而不是多返回值，
// 是为了区分「没有转换」与「转换成了原值」这两种情况。
type conversionResult struct {
	replacement interface{}
	conversion  conversion
}

// convertElement 尝试把单个值无损转换成十进制整数字面量。
// 返回 ok=false 表示保持原值（非数字、非无损、越界都会走到这里）。
// 返回 error 表示超出处理预算，调用方应尽早返回 protocol/invalid_params。
func convertElement(value interface{}, path string) (conversionResult, bool, error) {
	number, ok := value.(json.Number)
	if !ok {
		return conversionResult{}, false, nil
	}

	text := number.String()

	// 预算检查先于一切运算：超长文本连 isDecimalIntegerLiteral 都不必跑。
	if len(text) > maxNumberTextLength {
		return conversionResult{}, false, budgetExceeded(path, text)
	}

	// 已经是十进制整数字面量：不重写（保留 -0 之类的原始写法），交给严格校验。
	if isDecimalIntegerLiteral(text) {
		return conversionResult{}, false, nil
	}

	literal, exact, err := exactIntegerLiteral(text)
	if err != nil {
		return conversionResult{}, false, budgetExceeded(path, text)
	}
	if !exact {
		// 有非零小数位或越界：保留原值，第一阶段规则会拒绝它。
		return conversionResult{}, false, nil
	}

	return conversionResult{
		replacement: json.Number(literal),
		conversion:  conversion{path: path, before: text, after: literal},
	}, true, nil
}

// budgetExceeded 报告「该数字超出无损转换的处理预算」。
// 这是给调用方的拒绝理由，而不是内部细节：不再往下算，也就不可能挂住或崩掉请求。
func budgetExceeded(path, text string) error {
	return fmt.Errorf("invalid parameter %q: number %s exceeds the processing budget for lossless integer conversion",
		path, truncateRenderedValue(text))
}

// exactIntegerLiteral 判断一个 JSON 数字文本的数学值是否为整数，并给出等值的十进制
// 整数字面量。全程十进制文本运算，不经过 float32/float64。
//
// 返回值：
//   - literal：等值整数字面量（exact 为 true 时有效）
//   - exact：是否为「可无损转换的整数」
//   - err：超出处理预算（指数过大、格式异常等），调用方应尽早拒绝
func exactIntegerLiteral(text string) (string, bool, error) {
	index := 0
	sign := ""
	if index < len(text) && (text[index] == '-' || text[index] == '+') {
		if text[index] == '-' {
			sign = "-"
		}
		index++
	}

	integerStart := index
	for index < len(text) && isDigit(text[index]) {
		index++
	}
	integerPart := text[integerStart:index]

	fractionPart := ""
	if index < len(text) && text[index] == '.' {
		index++
		fractionStart := index
		for index < len(text) && isDigit(text[index]) {
			index++
		}
		fractionPart = text[fractionStart:index]
	}

	exponent := int64(0)
	if index < len(text) && (text[index] == 'e' || text[index] == 'E') {
		index++
		exponentSign := int64(1)
		if index < len(text) && (text[index] == '-' || text[index] == '+') {
			if text[index] == '-' {
				exponentSign = -1
			}
			index++
		}
		exponentStart := index
		for index < len(text) && isDigit(text[index]) {
			index++
		}
		if index == exponentStart {
			return "", false, fmt.Errorf("malformed exponent")
		}
		exponentDigits := text[exponentStart:index]
		// 先按位数判预算，再 ParseInt，避免在超长指数上做整数解析。
		if len(exponentDigits) > 18 {
			return "", false, fmt.Errorf("exponent out of budget")
		}
		parsed, err := strconv.ParseInt(exponentDigits, 10, 64)
		if err != nil {
			return "", false, fmt.Errorf("exponent out of budget")
		}
		exponent = exponentSign * parsed
		if exponent > maxExponentMagnitude || exponent < -maxExponentMagnitude {
			return "", false, fmt.Errorf("exponent out of budget")
		}
	}

	if index != len(text) || (integerPart == "" && fractionPart == "") {
		return "", false, fmt.Errorf("malformed number")
	}

	// 值 = digits × 10^scale，其中 digits = integerPart+fractionPart。
	digits := strings.TrimLeft(integerPart+fractionPart, "0")
	if digits == "" {
		// 全零：0.0 / -0.0 / 0e10 都等于 0。
		return "0", true, nil
	}

	scale := exponent - int64(len(fractionPart))
	if scale < 0 {
		needed := -scale
		if int64(len(digits)) <= needed {
			// 非零数字全部落在小数位之后，值不是整数。
			return "", false, nil
		}
		tail := digits[len(digits)-int(needed):]
		if strings.Trim(tail, "0") != "" {
			// 小数部分有非零位，不是整数。
			return "", false, nil
		}
		digits = digits[:len(digits)-int(needed)]
		scale = 0
	}

	if int64(len(digits))+scale > maxConvertedDigits {
		return "", false, nil
	}
	literal := digits + strings.Repeat("0", int(scale))

	// 范围检查：越界不算「可无损转换」，保留原值让第一阶段规则拒绝。
	if _, err := strconv.ParseInt(sign+literal, 10, strconv.IntSize); err != nil {
		return "", false, nil
	}
	if strings.Trim(literal, "0") == "" {
		// 结果为 0 时不保留负号（-0.0 → 0）。
		return "0", true, nil
	}
	return sign + literal, true, nil
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

// deepCopyJSON 复制 map/slice 结构，标量（含 json.Number）按值共享。
// 用于保证转换只改候选，原始 input 仍可原样用于日志与诊断。
func deepCopyJSON(value interface{}) interface{} {
	switch node := value.(type) {
	case map[string]interface{}:
		copied := make(map[string]interface{}, len(node))
		for key, child := range node {
			copied[key] = deepCopyJSON(child)
		}
		return copied
	case []interface{}:
		copied := make([]interface{}, len(node))
		for index, child := range node {
			copied[index] = deepCopyJSON(child)
		}
		return copied
	default:
		return value
	}
}
