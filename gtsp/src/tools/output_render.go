package tools

import (
	"fmt"
	"gTSP/src/api"
	"strings"
	"unicode/utf8"
)

// Layer 4：OutputRenderer —— 纯文本渲染与预算。
//
// 设计约定（见 gtsp/doc/design/process-output-buffer-redesign.md §3.4）：
//   - 本层只做"把字节渲染成给模型看的文本"，不推进任何游标、不持有状态；
//   - 三种模式共用同一套预算常量与 marker 文案：
//     Head+Tail（execute_bash 同步完成 / 超时转后台 / handover）、
//     Tail（process_output 默认与 tail_lines）、Prefix（process_output 显式 offset）；
//   - 所有截断点都落在完整 UTF-8 rune 边界上：Layer 3 是纯字节容器，
//     对齐是本层的唯一职责。
const (
	// maxOutputBytes is the per-stream text budget (both streams <= 40 KB).
	maxOutputBytes = 20 * 1024

	// defaultOutputLines is the line cap for execute_bash and for the default
	// process_output mode.
	defaultOutputLines = 300

	// maxTailLines is the hard cap when the caller passes tail_lines explicitly.
	maxTailLines = 1000

	// headMaxBytes / headMaxLines bound the true-head slice.
	headMaxBytes = 4 * 1024
	headMaxLines = 80

	// tailMaxLines bounds the tail slice of Head+Tail mode.
	tailMaxLines = 220

	// markerBudget is reserved per stream so that "cut once" already guarantees
	// total length <= maxOutputBytes; every marker format below is far below it.
	markerBudget = 256

	// tailWindowBytes is the ReadTail window: >= maxOutputBytes + markerBudget,
	// so tail mode never under-delivers because the window was too small.
	tailWindowBytes = 32 * 1024
)

// utf8FloorByteLen returns the largest length <= limit that does not split a rune.
//
// 语义前提：b[limit] 之后仍有字节，可以据此判断 limit 处是否落在字符中间。
// limit >= len(b) 时直接返回 len(b)（"整段都在 limit 内"）。
func utf8FloorByteLen(b []byte, limit int) int {
	if limit >= len(b) {
		return len(b)
	}
	if limit <= 0 {
		return 0
	}
	for limit > 0 && b[limit]&0xC0 == 0x80 {
		limit--
	}
	return limit
}

// utf8CeilStart returns the first index >= start that is not a continuation byte.
func utf8CeilStart(b []byte, start int) int {
	if start <= 0 {
		return 0
	}
	if start >= len(b) {
		return len(b)
	}
	for start < len(b) && b[start]&0xC0 == 0x80 {
		start++
	}
	return start
}

// utf8CompletePrefixLen returns the largest n <= limit such that b[:n] does not
// end in the middle of a multi-byte UTF-8 sequence.
//
// 与 utf8FloorByteLen 的区别：后者在 limit >= len(b) 时短路返回 len(b)，那是
// "limit 之后还有字节"的语义。当 limit == len(b)（整段就是页的终点）时必须
// 检查末尾那个 rune 是否完整，否则下一页会从一个 continuation 字节开始。
func utf8CompletePrefixLen(b []byte, limit int) int {
	if limit > len(b) {
		limit = len(b)
	}
	if limit <= 0 {
		return 0
	}
	for i := limit - 1; i >= 0 && i >= limit-utf8.UTFMax; i-- {
		if b[i]&0xC0 == 0x80 {
			continue // continuation byte: keep walking back to the lead byte
		}
		want := 1
		switch {
		case b[i] < 0x80:
			want = 1
		case b[i]&0xE0 == 0xC0:
			want = 2
		case b[i]&0xF0 == 0xE0:
			want = 3
		case b[i]&0xF8 == 0xF0:
			want = 4
		}
		if limit-i < want {
			return i
		}
		return limit
	}
	return limit
}

// trimIncompleteRuneSuffix drops a trailing partial UTF-8 sequence from s.
//
// 真头是 4 KB 的字节镜像，其末尾完全可能落在多字节字符中间。
func trimIncompleteRuneSuffix(s string) string {
	b := []byte(s)
	return string(b[:utf8CompletePrefixLen(b, len(b))])
}

// splitLines splits s into lines; a trailing newline does not create a phantom line.
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	return lines
}

// firstNLines keeps at most the first n lines (including their newlines).
func firstNLines(s string, n int) string {
	if n <= 0 {
		return ""
	}
	seen := 0
	for i := 0; i < len(s); i++ {
		if s[i] != '\n' {
			continue
		}
		seen++
		if seen >= n {
			return s[:i+1]
		}
	}
	return s
}

// tailFromLastLines returns the suffix covering at most the last n lines,
// starting on a line boundary. A trailing newline does not create a phantom line.
func tailFromLastLines(b []byte, n int) []byte {
	if n <= 0 || len(b) == 0 {
		return nil
	}
	i := len(b) - 1
	if b[i] == '\n' {
		i--
	}
	seen := 0
	for ; i >= 0; i-- {
		if b[i] != '\n' {
			continue
		}
		seen++
		if seen >= n {
			return b[i+1:]
		}
	}
	return b
}

// RenderHeadTail renders the Head+Tail mode used by execute_bash (sync
// completion, timeout promotion, descendant handover).
//
// 快路径：整条流装得下且行数/字节都在预算内 → 原样返回（clipped=false）。
// 截断路径：真头 [0, head) + 真尾 (tail, TotalBytes] + 中间一个 marker，
// omitted（中间省略）与 evicted（尾环淘汰、且不在真头里）严格分离。
func renderHeadTail(b *api.ProcBuffer) (text string, clipped bool, overflow bool) {
	snap := b.ReadHeadTail(headMaxBytes, tailWindowBytes)
	overflow = snap.Overflow

	if !snap.Split && len(splitLines(string(snap.Full))) <= defaultOutputLines && len(snap.Full) <= maxOutputBytes {
		return string(snap.Full), false, overflow
	}

	avail := maxOutputBytes - markerBudget
	headSrc, tailSrc := snap.Head, snap.Tail
	if !snap.Split {
		headSrc, tailSrc = snap.Full, snap.Full
	}

	// 真头：至多 headMaxLines 行、至多 headMaxBytes 字节，且必须落在 rune 边界。
	head := firstNLines(string(headSrc), headMaxLines)
	if len(head) > headMaxBytes {
		head = head[:headMaxBytes]
	}
	head = trimIncompleteRuneSuffix(head)

	// 真尾：至多 tailMaxLines 行、至多剩余预算；head 未用满的预算让给 tail。
	tailBudget := avail - len(head)
	if tailBudget < 0 {
		tailBudget = 0
	}
	tail := tailFromLastLines(tailSrc, tailMaxLines)
	if len(tail) > tailBudget {
		tail = tail[utf8CeilStart(tail, len(tail)-tailBudget):]
	}
	tail = []byte(trimIncompleteRuneSuffix(string(tail)))

	// 区间防重叠：刚溢出时 StartOffset < len(head)，真尾可能与真头重叠
	// （微环单测 MaxBytes < HeadMaxBytes 时尤其明显）。
	headEnd := int64(len(head))
	tailStart := snap.TotalBytes - int64(len(tail))
	if tailStart < headEnd {
		drop := headEnd - tailStart
		if drop > int64(len(tail)) {
			drop = int64(len(tail))
		}
		tail = tail[drop:]
		tailStart = headEnd
	}
	omitted := tailStart - headEnd
	if omitted < 0 {
		omitted = 0
	}
	var evicted int64
	if snap.StartOffset > headEnd {
		evicted = snap.StartOffset - headEnd
	}

	marker := fmt.Sprintf("... (%d bytes omitted) ...", omitted)
	if evicted > 0 {
		marker = fmt.Sprintf("... (%d bytes omitted; %d bytes evicted by buffer) ...", omitted, evicted)
	}

	var sb strings.Builder
	sb.Grow(len(head) + len(tail) + markerBudget)
	sb.WriteString(head)
	if head != "" && !strings.HasSuffix(head, "\n") {
		sb.WriteString("\n")
	}
	sb.WriteString(marker)
	sb.WriteString("\n")
	sb.Write(tail)
	return clampToOutputLimit(sb.String()), true, overflow
}

// RenderTail renders the tail-only mode (process_output default & tail_lines).
func renderTail(b *api.ProcBuffer, targetLines int) (text string, clipped bool, overflow bool) {
	if targetLines <= 0 {
		targetLines = defaultOutputLines
	}
	if targetLines > maxTailLines {
		targetLines = maxTailLines
	}
	snap := b.ReadTail(tailWindowBytes)
	overflow = snap.Overflow

	sel := snap.Data
	before := snap.BeforeBytes
	if trimmed := tailFromLastLines(sel, targetLines); len(trimmed) < len(sel) {
		before += int64(len(sel) - len(trimmed))
		sel = trimmed
	}

	budget := maxOutputBytes
	if before > 0 {
		budget = maxOutputBytes - markerBudget
	}

	hasByteTrunc := false
	if len(sel) > budget {
		start := utf8CeilStart(sel, len(sel)-budget)
		before += int64(start)
		sel = sel[start:]
		hasByteTrunc = true
	}
	sel = []byte(trimIncompleteRuneSuffix(string(sel)))

	out := string(sel)
	if before > 0 {
		out = fmt.Sprintf("... (%d bytes earlier output omitted/evicted) ...\n", before) + out
	}
	return clampToOutputLimit(out), hasByteTrunc, overflow
}

// prefixPage is one incremental page rendered by the Prefix mode.
type prefixPage struct {
	Text         string
	Next         int64 // cursor to pass back; equals the requested offset when there is nothing to read
	Clipped      bool  // bytes were lost: only the buffer eviction case
	HasMore      bool  // more finalized bytes remain beyond Next
	Overflow     bool
	Expired      bool
	EvictedBytes int64
	PendingBytes int64
}

// RenderPrefix renders the explicit-offset sequential pagination mode.
//
// 纯字节读取 + 只读已定稿区间：页边界可以落在行中间（无损，传回 Next 即可
// 字节精确拼接），但不落在 rune 中间；未换行的尾巴由 PendingBytes 告知。
func renderPrefix(b *api.ProcBuffer, offset int64) prefixPage {
	avail := maxOutputBytes - markerBudget
	res := b.ReadFrom(offset, avail)

	pg := prefixPage{
		Next:         offset,
		Overflow:     res.Overflow,
		Expired:      res.OffsetExpired,
		EvictedBytes: res.EvictedBytes,
		PendingBytes: res.PendingBytes,
	}
	if offset >= res.CommittedBytes {
		// Nothing finalized to deliver. The cursor must not move backwards, and
		// PendingBytes tells the caller there may be an unterminated tail.
		return pg
	}

	data := res.Data
	delivered := len(data)
	seen := 0
	for i := 0; i < len(data); i++ {
		if data[i] != '\n' {
			continue
		}
		seen++
		if seen >= defaultOutputLines {
			delivered = i + 1
			break
		}
	}
	if delivered == len(data) && res.NextBaseOffset+int64(delivered) < res.CommittedBytes {
		// 页被预算截断且后面还有定稿字节：页尾可能切在多字节字符中间，
		// 回退到 rune 边界；回退为 0（整页只有一个不完整 rune）时保持 len(data)
		// 以确保游标严格前进。
		if n := utf8CompletePrefixLen(data, delivered); n > 0 {
			delivered = n
		}
	}

	pg.Next = res.NextBaseOffset + int64(delivered)
	pg.HasMore = pg.Next < res.CommittedBytes
	pg.Clipped = res.OffsetExpired

	var sb strings.Builder
	sb.Grow(delivered + markerBudget)
	if res.OffsetExpired {
		sb.WriteString(fmt.Sprintf("... (%d bytes evicted by buffer before this point) ...\n", res.EvictedBytes))
	}
	sb.Write(data[:delivered])
	if pg.HasMore {
		sb.WriteString(fmt.Sprintf("\n... (%d bytes remaining in buffer) ...", res.CommittedBytes-pg.Next))
	}
	pg.Text = clampToOutputLimit(sb.String())
	return pg
}

// clampToOutputLimit is a structural safety net: every mode above already
// budgets its output, so this only fires if a future marker format grows.
func clampToOutputLimit(s string) string {
	if len(s) <= maxOutputBytes {
		return s
	}
	b := []byte(s)
	cut := utf8CompletePrefixLen(b, maxOutputBytes)
	return string(b[:cut])
}
