package api

// 工具输入参数的标准 JSON Schema 校验（improve_01 第一阶段）。
//
// 背景：工具 schema 把 depth 之类的字段声明为 integer，Go 参数结构用的是 int。
// 标准 JSON Schema 认为 2.0 / 2e0 是整数（数学意义上），但 json.Unmarshal 无法把它们
// 解码到 int，于是错误发生在 handler 里并被归类为 server/internal_error。
//
// 本文件做两件事：
//  1. 用 jsonschema/v5 做标准校验（类型、必填、未知字段、数组元素、枚举、数值范围）；
//  2. 注册扩展关键字 x-gtsp-strict-integer，要求该整数字段最终是十进制整数字面量
//     且在目标平台 int 范围内（"2" / 布尔 / 越界 / 非整数一律拒），全程不经过 float64。
//
// 第二阶段的无损转换层（2.0 → 2）在 int_conversion.go：它构造候选，本文件的验证器
// 验证的正是候选，handler 收到的也是同一个候选——不会出现「验证 A、执行 B」。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v5"
)

const (
	// StrictIntegerKeyword 是 gtsp 的扩展关键字：要求该整数字段写成十进制整数字面量。
	// 普通 JSON Schema 验证器会忽略它，gtsp 注册插件后生效。
	StrictIntegerKeyword = "x-gtsp-strict-integer"

	// strictIntegerExtensionName 只用于在 Compiler 里区分扩展，避免命名冲突。
	strictIntegerExtensionName = "gtsp-strict-integer"

	// strictIntegerExpectation 是严格整数规则对被拒值的统一说明。
	// 具体收尾（分号 + 实际值）由 formatValidationError 拼装，保证错误文本只有一个来源。
	strictIntegerExpectation = "expected a decimal integer literal within Go int range"

	// maxRenderedValueLength 限制错误文本里实际值的展示长度（按字节，切在 UTF-8 边界）。
	maxRenderedValueLength = 120
)

// strictIntegerMeta 是扩展关键字的元 schema：只声明该关键字必须是布尔值。
// 配置错误（例如写成字符串）在 Compile 阶段就会被拒绝，不会静默跳过校验。
var strictIntegerMeta = jsonschema.MustCompileString(
	"gtsp-strict-integer-meta.json",
	`{"properties":{"x-gtsp-strict-integer":{"type":"boolean"}}}`,
)

// strictIntegerExtension 实现 jsonschema.ExtCompiler。
type strictIntegerExtension struct{}

func (strictIntegerExtension) Compile(_ jsonschema.CompilerContext, m map[string]interface{}) (jsonschema.ExtSchema, error) {
	raw, ok := m[StrictIntegerKeyword]
	if !ok {
		return nil, nil
	}
	enabled, ok := raw.(bool)
	if !ok {
		return nil, fmt.Errorf("%s must be a boolean, got %T", StrictIntegerKeyword, raw)
	}
	if !enabled {
		return nil, nil
	}
	return strictIntegerSchema{}, nil
}

// strictIntegerSchema 实现 jsonschema.ExtSchema。
type strictIntegerSchema struct{}

func (strictIntegerSchema) Validate(ctx jsonschema.ValidationContext, v interface{}) error {
	// null 交给标准 schema 的 type 决定（可空字段声明 ["integer","null"] 后此处放行）。
	if v == nil {
		return nil
	}

	num, ok := v.(json.Number)
	if !ok {
		// 非 JSON 数字（字符串 "2"、布尔、对象…）。原始写法已不可知或本就不是数字。
		return ctx.Error(StrictIntegerKeyword, "%s", strictIntegerExpectation)
	}

	text := num.String()
	if !isDecimalIntegerLiteral(text) {
		return ctx.Error(StrictIntegerKeyword, "%s", strictIntegerExpectation)
	}
	// 用目标平台的 int 位宽做有符号解析：越界即拒，不经过 float64。
	if _, err := strconv.ParseInt(text, 10, strconv.IntSize); err != nil {
		return ctx.Error(StrictIntegerKeyword, "%s", strictIntegerExpectation)
	}
	return nil
}

// isDecimalIntegerLiteral 判断文本是否为 JSON 十进制整数字面量（可带前导负号）。
// 小数（2.0）、指数（2e0）、正号、空串都不是。
func isDecimalIntegerLiteral(s string) bool {
	if s == "" {
		return false
	}
	if s[0] == '-' {
		s = s[1:]
		if s == "" {
			return false
		}
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// compiledTool 是一个工具的注册产物：编译后的验证对象 + 无损整数转换计划。
// 两者从同一份 schema 生成并在注册时固定下来，避免请求期重复解析 schema。
type compiledTool struct {
	validator *jsonschema.Schema
	plan      []conversionTarget
}

// compileToolValidator 把一个工具的输入 schema 编译成可复用的验证对象。
// schema 不是 map（没有 schema）时返回 (nil, nil)，沿用旧行为：不校验。
// schema 非法或扩展配置非法时返回错误，由调用方在注册/启动阶段失败，不静默跳过校验。
func compileToolValidator(toolName string, schema interface{}) (*compiledTool, error) {
	schemaMap, ok := schema.(map[string]interface{})
	if !ok {
		return nil, nil
	}

	data, err := json.Marshal(schemaMap)
	if err != nil {
		return nil, fmt.Errorf("tool %q: failed to encode input schema: %v", toolName, err)
	}

	compiler := jsonschema.NewCompiler()
	compiler.RegisterExtension(strictIntegerExtensionName, strictIntegerMeta, strictIntegerExtension{})

	resourceURL := "gtsp://tools/" + toolName + ".json"
	if err := compiler.AddResource(resourceURL, bytes.NewReader(data)); err != nil {
		return nil, fmt.Errorf("tool %q: invalid input schema: %v", toolName, err)
	}
	compiled, err := compiler.Compile(resourceURL)
	if err != nil {
		return nil, fmt.Errorf("tool %q: invalid input schema: %v", toolName, err)
	}
	return &compiledTool{validator: compiled, plan: buildConversionPlan(schemaMap)}, nil
}

// prepareInput 把原始入参变成「校验通过、且与 handler 实际收到内容一致」的 JSON。
//
//   - 没有发生转换时返回原始 json.RawMessage（逐字节保留，行为与第一阶段一致）；
//   - 发生转换时返回通过验证的候选序列化结果，并把转换明细一并返回供日志使用。
//
// 候选序列化失败属于服务端问题（internalPreparationError），handler 不会执行。
func (t *compiledTool) prepareInput(raw json.RawMessage) (json.RawMessage, []conversion, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil, errors.New("invalid params: missing input")
	}

	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()

	var input interface{}
	if err := decoder.Decode(&input); err != nil {
		return nil, nil, fmt.Errorf("invalid params: %v", err)
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("invalid params: unexpected trailing data after JSON value")
	}

	// 数字处理预算：在**任何** schema 校验与转换之前，先把每个 json.Number 的原始文本
	// 过一遍（number_budget.go）。这里不看字段类型/标记/分支，也不展开指数——标准校验
	// 遇到极端指数会展开成巨大数字（甚至 panic），必须在进入校验前拦掉。
	if err := checkNumberBudget(input); err != nil {
		return nil, nil, err
	}

	// 转换在副本上进行：原始 input 仍保持收到的样子，供错误文本展示实际值。
	candidate := input
	var conversions []conversion
	if len(t.plan) > 0 {
		copied := deepCopyJSON(input)
		applied, err := applyConversionPlan(copied, t.plan)
		if err != nil {
			return nil, nil, err
		}
		if len(applied) > 0 {
			candidate = copied
			conversions = applied
		}
	}

	if err := t.validator.Validate(candidate); err != nil {
		// 错误文本里的实际值取原始 input：用户看到的是自己发的内容，不是转换后的形式。
		return nil, nil, formatValidationError(err, input)
	}

	if len(conversions) == 0 {
		return raw, nil, nil
	}

	encoded, err := json.Marshal(candidate)
	if err != nil {
		return nil, nil, internalPreparationError{err: fmt.Errorf("failed to serialize converted params: %v", err)}
	}
	return encoded, conversions, nil
}

// formatValidationError 把库返回的错误树压成一条可定位的文本。
//
// 多个错误时按 (实例位置, 关键字位置) 排序取第一条：库内部按 schema 字段顺序遍历，
// 对象属性来自 map，遍历顺序本身不稳定，排序保证同一输入每次得到同一条错误。
func formatValidationError(err error, input interface{}) error {
	validationErr, ok := err.(*jsonschema.ValidationError)
	if !ok {
		return fmt.Errorf("invalid params: %v", err)
	}

	leaves := collectLeafErrors(validationErr)
	if len(leaves) == 0 {
		return fmt.Errorf("invalid params: %v", validationErr)
	}
	sort.SliceStable(leaves, func(i, j int) bool {
		if leaves[i].InstanceLocation != leaves[j].InstanceLocation {
			return leaves[i].InstanceLocation < leaves[j].InstanceLocation
		}
		return leaves[i].KeywordLocation < leaves[j].KeywordLocation
	})

	leaf := leaves[0]
	switch {
	case strings.HasSuffix(leaf.KeywordLocation, "/required"):
		names := quotedNames(leaf.Message)
		if len(names) > 0 {
			if len(names) == 1 {
				return fmt.Errorf("missing required parameter %q", names[0])
			}
			return fmt.Errorf("missing required parameters %q", names)
		}
	case strings.HasSuffix(leaf.KeywordLocation, "/additionalProperties"):
		names := quotedNames(leaf.Message)
		if len(names) == 1 {
			return fmt.Errorf("unknown parameter %q", names[0])
		}
	}

	path := renderInstancePath(leaf.InstanceLocation)
	value := renderValue(valueAt(input, leaf.InstanceLocation))
	if path == "" {
		return fmt.Errorf("invalid parameters: %s; received %s", leaf.Message, value)
	}
	return fmt.Errorf("invalid parameter %q: %s; received %s", path, leaf.Message, value)
}

// collectLeafErrors 深度优先收集所有叶子错误（真正带判断的关键字）。
func collectLeafErrors(e *jsonschema.ValidationError) []*jsonschema.ValidationError {
	if len(e.Causes) == 0 {
		return []*jsonschema.ValidationError{e}
	}
	var leaves []*jsonschema.ValidationError
	for _, cause := range e.Causes {
		leaves = append(leaves, collectLeafErrors(cause)...)
	}
	return leaves
}

// quotedNames 取出消息里所有单引号包裹的名字，例如
// "missing properties: 'a', 'b'" → ["a", "b"]，"additionalProperties 'x' not allowed" → ["x"]。
func quotedNames(message string) []string {
	var names []string
	for {
		start := strings.IndexByte(message, '\'')
		if start < 0 {
			return names
		}
		rest := message[start+1:]
		end := strings.IndexByte(rest, '\'')
		if end < 0 {
			return names
		}
		names = append(names, rest[:end])
		message = rest[end+1:]
	}
}

// renderInstancePath 把 JSON Pointer 渲染成更易读的路径：
// "/depth" → depth，"/ignore_patterns/1" → ignore_patterns[1]，根为 ""。
func renderInstancePath(pointer string) string {
	if pointer == "" || pointer == "/" {
		return ""
	}
	var b strings.Builder
	for _, raw := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		segment := strings.ReplaceAll(strings.ReplaceAll(raw, "~1", "/"), "~0", "~")
		if isArrayIndex(segment) {
			b.WriteString("[" + segment + "]")
			continue
		}
		if b.Len() > 0 {
			b.WriteString(".")
		}
		b.WriteString(segment)
	}
	return b.String()
}

func isArrayIndex(segment string) bool {
	if segment == "" {
		return false
	}
	for i := 0; i < len(segment); i++ {
		if segment[i] < '0' || segment[i] > '9' {
			return false
		}
	}
	return true
}

// valueAt 按 JSON Pointer 从已解码的 input 里取出实际值，取不到返回 nil。
func valueAt(input interface{}, pointer string) interface{} {
	if pointer == "" || pointer == "/" {
		return input
	}
	current := input
	for _, raw := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		segment := strings.ReplaceAll(strings.ReplaceAll(raw, "~1", "/"), "~0", "~")
		switch node := current.(type) {
		case map[string]interface{}:
			next, ok := node[segment]
			if !ok {
				return nil
			}
			current = next
		case []interface{}:
			index, err := strconv.Atoi(segment)
			if err != nil || index < 0 || index >= len(node) {
				return nil
			}
			current = node[index]
		default:
			return nil
		}
	}
	return current
}

// renderValue 把实际值渲染成短文本：json.Number 保留原始写法（2.0 不会显示成 2），
// 字符串带引号，其余走 JSON 序列化；超长截断并标注省略字节数。
func renderValue(v interface{}) string {
	var rendered string
	switch value := v.(type) {
	case nil:
		return "null"
	case json.Number:
		rendered = value.String()
	case string:
		rendered = strconv.Quote(value)
	case bool:
		rendered = strconv.FormatBool(value)
	default:
		data, err := json.Marshal(value)
		if err != nil {
			rendered = fmt.Sprintf("%v", value)
		} else {
			rendered = string(data)
		}
	}
	return truncateRenderedValue(rendered)
}

func truncateRenderedValue(s string) string {
	if len(s) <= maxRenderedValueLength {
		return s
	}
	cut := maxRenderedValueLength
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("...[truncated %d bytes]", len(s)-cut)
}
