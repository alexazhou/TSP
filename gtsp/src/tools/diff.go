package tools

// 文件编辑的 unified diff 生成。
//
// 定位：`edit` / `write_file` 成功后，把「改了什么」以标准 unified diff 形式
// 放进结果的 `__extend` 扩展载体里（见 shared/gtsp-edit-diff/design.md §13）。
//
// 三条硬约束（违反任何一条都算缺陷）：
//  1. 输出必须是**标准 unified diff**：能被 `git apply` / `patch` 应用，
//     应用后与 after 逐字节相同。
//  2. diff 是**附加信息**：生成失败/超限只能退化为「不给 diff」或「给截断的 diff」，
//     绝不能让编辑本身返回错误。
//  3. 不引入第三方依赖：公共前后缀快路径 + 中段 Myers，都是本文件内的纯函数。

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	// maxDiffBytes / maxDiffLines：一次编辑 diff 的输出预算，先到先截。
	maxDiffBytes = 16 * 1024
	maxDiffLines = 400
	// diffContextLines：hunk 上下文行数（等价 git diff -U3）。
	diffContextLines = 3
	// diffMergeGap：两个变更区的上下文区间「相接或重叠」时合并成一个 hunk
	// （lo <= prevHi）。等价于「两个变更之间夹着的未变更行数 ≤ 2*context」，
	// 与 git diff -U3 的分块行为一致。
	diffMergeGap = 0
	// maxDiffFileBytes：任一侧超过该大小直接放弃生成 diff（diff_omitted=too_large）。
	maxDiffFileBytes = 1024 * 1024
	// maxDiffEditDist：中段 Myers 的编辑距离上限，超过则退化为单 hunk。
	maxDiffEditDist = 4000
	// binarySniffBytes：二进制嗅探窗口。
	binarySniffBytes = 8 * 1024
)

// DiffStats 是 diff 摘要，**按截断前的全量统计**，前端可直接用于 +N/−N 徽标。
type DiffStats struct {
	Added        int `json:"added"`
	Removed      int `json:"removed"`
	Hunks        int `json:"hunks"`
	ContextLines int `json:"context_lines"`
}

// ExtendPayload 是结果里 `__extend` 的内容。
//
// 只放「扩展信息」：核心结果字段（file_path/status/message/written）不受影响，
// 老客户端忽略 __extend 即可。客户端（pytspclient）会把它从 core output 里摘出，
// 使模型默认看不到 diff，需要时由调用方手动取。
type ExtendPayload struct {
	Diff      string     `json:"diff,omitempty"`
	Stats     *DiffStats `json:"diff_stats,omitempty"`
	Truncated bool       `json:"diff_truncated,omitempty"`
	Omitted   string     `json:"diff_omitted,omitempty"`
}

// diff 放弃生成的原因（写入 ExtendPayload.Omitted）。
const (
	diffOmitBinary   = "binary"
	diffOmitNonUTF8  = "non_utf8"
	diffOmitTooLarge = "too_large"
)

// diffOp 是一次行级编辑动作。
type diffOp struct {
	kind   byte // ' ' 上下文 / '-' 删除 / '+' 新增
	text   string
	oldIdx int // kind=='+' 时为 -1
	newIdx int // kind=='-' 时为 -1
}

// BuildFileExtend 计算 before→after 的扩展信息。
//
//	isNew=true  文件原本不存在（新建文件 → `--- /dev/null`），before 可为 nil
//	isNew=false 覆盖已有文件，此时 before 必须非 nil；为 nil 表示「旧内容读不到」，
//	            宁可不给 diff 也不猜（返回 nil）。
//
// 返回 nil 表示**没有扩展信息可给**（内容未变化 / 旧内容未知），此时结果里不出现 __extend。
func BuildFileExtend(path string, before *string, after string, isNew bool) *ExtendPayload {
	if !isNew {
		if before == nil {
			return nil
		}
		if *before == after {
			return nil
		}
	}

	// 可表示性检查：二进制 / 非 UTF-8 / 过大。任一命中都只报原因，不给 diff。
	if before != nil && isProbablyBinary(*before) || isProbablyBinary(after) {
		return &ExtendPayload{Omitted: diffOmitBinary}
	}
	if before != nil && !utf8.ValidString(*before) || !utf8.ValidString(after) {
		return &ExtendPayload{Omitted: diffOmitNonUTF8}
	}
	if len(after) > maxDiffFileBytes || (before != nil && len(*before) > maxDiffFileBytes) {
		return &ExtendPayload{Omitted: diffOmitTooLarge}
	}

	oldText := ""
	if before != nil {
		oldText = *before
	}
	text, stats, truncated := unifiedDiff(path, oldText, after, !isNew)
	return &ExtendPayload{Diff: text, Stats: &stats, Truncated: truncated}
}

func isProbablyBinary(s string) bool {
	n := len(s)
	if n > binarySniffBytes {
		n = binarySniffBytes
	}
	return strings.IndexByte(s[:n], 0) >= 0
}

// splitDiffLines 把文本按行切开，同时返回「末行是否带换行」。
//
// 行尾的 CRLF 在这里统一剥成 LF（diff 文本统一 LF，落盘内容不受影响）。
func splitDiffLines(s string) (lines []string, finalNewline bool) {
	if s == "" {
		return nil, true
	}
	finalNewline = strings.HasSuffix(s, "\n")
	body := s
	if finalNewline {
		body = s[:len(s)-1]
	}
	lines = strings.Split(body, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	return lines, finalNewline
}

// 行身份标记（见 cmpLines）：同一行文本「后面有 \n」与「是文件末尾且无 \n」
// 是**两个不同的行**——unified diff 的 context 行要求两侧字节完全相同，
// 若把这两种形态当成同一行，就会产出「context 行 + \ No newline 标记」这种
// git 不接受的组合（`git apply` rc=1），或纯换行态变化产出空 diff。
const (
	lineTagTerminated   = "\x00" // 该行以 \n 结束
	lineTagUnterminated = "\x01" // 该侧末行且无结尾换行
)

// cmpLines 给每行加上「换行态」标记，作为 diff 算法的比较键。
//
// 映射 (text, terminated) -> tag+text 是单射（首字节区分换行态，其余就是原文），
// 所以既不会误判相等，也不会与含这些字节的原文混淆。输出 diff 前用
// stripLineTag 去掉这一字节。
func cmpLines(lines []string, finalNewline bool) []string {
	if len(lines) == 0 {
		return nil
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		if !finalNewline && i == len(lines)-1 {
			out[i] = lineTagUnterminated + l
		} else {
			out[i] = lineTagTerminated + l
		}
	}
	return out
}

// stripLineTag 去掉 cmpLines 加的首字节标记。
func stripLineTag(s string) string {
	if len(s) == 0 {
		return s
	}
	return s[1:]
}

// unifiedDiff 生成 unified diff 文本 + 全量摘要 + 是否被截断。
//
// isExisting=false 表示新建文件（oldText 必为空）→ `--- /dev/null`。
func unifiedDiff(path, oldText, newText string, isExisting bool) (string, DiffStats, bool) {
	oldLines, oldFinalNL := splitDiffLines(oldText)
	newLines, newFinalNL := splitDiffLines(newText)

	// 比较键带上「末行是否带换行」：否则 "a\nb\n" → "a\nb" 这类纯换行态变化
	// 会被判成「无变化」。
	ops := diffLines(cmpLines(oldLines, oldFinalNL), cmpLines(newLines, newFinalNL))
	for i := range ops {
		ops[i].text = stripLineTag(ops[i].text)
	}

	stats := DiffStats{ContextLines: diffContextLines}
	for _, op := range ops {
		switch op.kind {
		case '+':
			stats.Added++
		case '-':
			stats.Removed++
		}
	}

	hunks := groupHunks(ops, diffContextLines, diffMergeGap)
	stats.Hunks = len(hunks)

	var sb strings.Builder
	oldName, newName := diffPaths(path)
	if !isExisting {
		oldName = "/dev/null"
	}
	sb.WriteString("--- " + oldName + "\n")
	sb.WriteString("+++ " + newName + "\n")

	totalOld := len(oldLines)
	totalNew := len(newLines)
	for _, h := range hunks {
		oldStart, newStart := hunkStart(h)
		if oldStart == 0 {
			oldStart = 0 // 空区间用 0（git 对空侧输出 `-0,0`）
		}
		sb.WriteString(fmt.Sprintf("@@ -%d,%d +%d,%d @@\n", oldStart, h.oldLines, newStart, h.newLines))
		for _, op := range h.lines {
			sb.WriteString(string(op.kind))
			sb.WriteString(op.text)
			sb.WriteString("\n")
			// 末行无换行：git 用 `\ No newline at end of file` 标注，
			// 少这一行会让渲染结果「多一行/少一行」。
			emitOld := op.kind != '+' && op.oldIdx == totalOld-1 && !oldFinalNL
			emitNew := op.kind != '-' && op.newIdx == totalNew-1 && !newFinalNL
			if emitOld || emitNew {
				sb.WriteString("\\ No newline at end of file\n")
			}
		}
	}

	full := sb.String()
	truncated := false
	if len(full) > maxDiffBytes || countLines(full) > maxDiffLines {
		full = truncateDiff(full)
		truncated = true
	}
	return full, stats, truncated
}

// diffPaths 按「与调用方向一致」的 D5 口径给出两侧文件名。
//
// 相对路径走标准 `a/<path>` / `b/<path>`（可被 `git apply -p1` 吃掉）；
// **绝对路径不加前缀**（`a/` + `/abs` 会拼出 `a//abs` 这种非法路径），
// 直接原样输出，前端展示即调用方传入的路径。
func diffPaths(path string) (string, string) {
	if strings.HasPrefix(path, "/") || filepath.IsAbs(path) {
		return path, path
	}
	return "a/" + path, "b/" + path
}

// countLines 统计行数（以 '\n' 为准）。
func countLines(s string) int {
	return strings.Count(s, "\n")
}

// truncateDiff 按预算截断，**截在行边界**，并追加与 #383 同款的省略标记。
func truncateDiff(full string) string {
	cut := len(full)
	if cut > maxDiffBytes {
		cut = maxDiffBytes
	}
	// 行数上限
	if n := countLines(full); n > maxDiffLines {
		seen := 0
		for i := 0; i < len(full); i++ {
			if full[i] == '\n' {
				seen++
				if seen == maxDiffLines {
					if i+1 < cut {
						cut = i + 1
					}
					break
				}
			}
		}
	}
	if cut < len(full) {
		if idx := strings.LastIndexByte(full[:cut], '\n'); idx >= 0 {
			cut = idx + 1
		}
	}
	cut = alignRuneBoundary(full, cut)
	omitted := len(full) - cut
	return strings.TrimSuffix(full[:cut], "\n") + "\n" +
		fmt.Sprintf("... (%d bytes omitted) ...\n", omitted)
}

// alignRuneBoundary 把切点退到 UTF-8 字符边界，绝不切开多字节字符。
func alignRuneBoundary(s string, cut int) int {
	if cut >= len(s) {
		return len(s)
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return cut
}

// hunk 是一个 @@ 块（不含头）。
type hunk struct {
	lines                []diffOp
	oldLines, newLines   int
	oldBefore, newBefore int // 本 hunk 之前已消费的行数（用于算 @@ 起点）
}

func hunkStart(h hunk) (int, int) {
	oldStart := h.oldBefore + 1
	if h.oldLines == 0 {
		oldStart = h.oldBefore
	}
	newStart := h.newBefore + 1
	if h.newLines == 0 {
		newStart = h.newBefore
	}
	return oldStart, newStart
}

// groupHunks 把编辑动作按「变更行 ± context」切成 hunk，间隔 ≤ mergeGap 时合并。
func groupHunks(ops []diffOp, context, mergeGap int) []hunk {
	var changeIdx []int
	for i, op := range ops {
		if op.kind != ' ' {
			changeIdx = append(changeIdx, i)
		}
	}
	if len(changeIdx) == 0 {
		return nil
	}

	// 先按 context 扩展成若干区间，再按 mergeGap 合并。
	type span struct{ lo, hi int } // [lo, hi)
	spans := make([]span, 0, len(changeIdx))
	for _, i := range changeIdx {
		lo, hi := i-context, i+1+context
		if lo < 0 {
			lo = 0
		}
		if hi > len(ops) {
			hi = len(ops)
		}
		if n := len(spans); n > 0 && lo-spans[n-1].hi <= mergeGap {
			if hi > spans[n-1].hi {
				spans[n-1].hi = hi
			}
			continue
		}
		spans = append(spans, span{lo, hi})
	}

	hunks := make([]hunk, 0, len(spans))
	for _, sp := range spans {
		h := hunk{lines: ops[sp.lo:sp.hi]}
		for _, op := range h.lines {
			if op.kind != '+' {
				h.oldLines++
			}
			if op.kind != '-' {
				h.newLines++
			}
		}
		for i := 0; i < sp.lo; i++ {
			if ops[i].kind != '+' {
				h.oldBefore++
			}
			if ops[i].kind != '-' {
				h.newBefore++
			}
		}
		hunks = append(hunks, h)
	}
	return hunks
}

// diffLines 产生 old→new 的行级编辑动作序列。
//
// 入参是**行身份**（见 cmpLines：文本 + 换行态标记），比较与相等判断都在身份上做，
// 所以「同一文本在旧侧有结尾换行、在新侧是 EOF」会被正确判为变更（`-`/`+` 对）。
// 调用方负责用 stripLineTag 去掉标记；本函数不关心标记的存在。
//
// 快路径：先剥掉公共前/后缀（`edit` 的单次替换在中段只剩寥寥几行），
// 中段再走 Myers；中段编辑距离超 maxDiffEditDist 时退化为「中段整块替换」。
func diffLines(a, b []string) []diffOp {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}

	midA := a[pre : len(a)-suf]
	midB := b[pre : len(b)-suf]

	ops := make([]diffOp, 0, len(a)+len(b))
	for i := 0; i < pre; i++ {
		ops = append(ops, diffOp{kind: ' ', text: a[i], oldIdx: i, newIdx: i})
	}
	ops = append(ops, middleOps(midA, midB, len(a), pre)...)
	for i := 0; i < suf; i++ {
		ops = append(ops, diffOp{kind: ' ', text: a[len(a)-suf+i], oldIdx: len(a) - suf + i, newIdx: len(b) - suf + i})
	}
	return ops
}

// middleOps 处理被前后缀夹住的中段，返回动作里 oldIdx/newIdx 需偏移回全局。
func middleOps(a, b []string, totalOld, offset int) []diffOp {
	shift := func(ops []diffOp) []diffOp {
		for i := range ops {
			if ops[i].oldIdx >= 0 {
				ops[i].oldIdx += offset
			}
			if ops[i].newIdx >= 0 {
				ops[i].newIdx += offset
			}
		}
		return ops
	}
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	if len(a) == 0 {
		return shift(addOps(b))
	}
	if len(b) == 0 {
		return shift(removeOps(a))
	}
	if ops, ok := myersOps(a, b, maxDiffEditDist); ok {
		return shift(ops)
	}
	// 熔断：中段整块替换（仍合法、仍是标准 diff，只是 hunk 变大）。
	ops := removeOps(a)
	ops = append(ops, addOps(b)...)
	return shift(ops)
}

func removeOps(a []string) []diffOp {
	ops := make([]diffOp, 0, len(a))
	for i, l := range a {
		ops = append(ops, diffOp{kind: '-', text: l, oldIdx: i, newIdx: -1})
	}
	return ops
}

func addOps(b []string) []diffOp {
	ops := make([]diffOp, 0, len(b))
	for i, l := range b {
		ops = append(ops, diffOp{kind: '+', text: l, oldIdx: -1, newIdx: i})
	}
	return ops
}

// myersOps 是 Myers O(ND) 差分；编辑距离超过 maxD 时返回 ok=false。
func myersOps(a, b []string, maxD int) ([]diffOp, bool) {
	n, m := len(a), len(b)
	limit := maxD
	if limit > n+m {
		limit = n + m
	}
	off := limit + 1
	size := 2*limit + 3

	v := make([]int, size)
	trace := make([][]int, 0, limit+1)

	for d := 0; d <= limit; d++ {
		snapshot := make([]int, size)
		copy(snapshot, v)
		trace = append(trace, snapshot)

		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[k-1+off] < v[k+1+off]) {
				x = v[k+1+off]
			} else {
				x = v[k-1+off] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[k+off] = x
			if x >= n && y >= m {
				return backtrack(trace, a, b, off), true
			}
		}
	}
	return nil, false
}

// backtrack 用 trace 反向重建动作序列。
//
// 关键：trace[d] 是「进入第 d 轮之前的 V 快照」，所以第 d 步的决策必须用**绝对 d**
// （而不是倒序迭代的下标）做 `k == -d` 判断——用下标会让 d 从 0 起算，判断分支错位，
// 轻则输出「+ 在 - 之前」的非法顺序，重则索引越界 panic（实测踩过）。
func backtrack(trace [][]int, a, b []string, off int) []diffOp {
	x, y := len(a), len(b)
	ops := make([]diffOp, 0, len(a)+len(b))

	for d := len(trace) - 1; d >= 0; d-- {
		v := trace[d]
		k := x - y

		var prevK int
		if k == -d || (k != d && v[k-1+off] < v[k+1+off]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := v[prevK+off]
		prevY := prevX - prevK

		// 对角线（相等行）
		for x > prevX && y > prevY {
			x--
			y--
			ops = append(ops, diffOp{kind: ' ', text: a[x], oldIdx: x, newIdx: y})
		}
		if d > 0 {
			if x == prevX {
				y--
				ops = append(ops, diffOp{kind: '+', text: b[y], oldIdx: -1, newIdx: y})
			} else {
				x--
				ops = append(ops, diffOp{kind: '-', text: a[x], oldIdx: x, newIdx: -1})
			}
		}
		x, y = prevX, prevY
	}

	for i, j := 0, len(ops)-1; i < j; i, j = i+1, j-1 {
		ops[i], ops[j] = ops[j], ops[i]
	}
	return ops
}
