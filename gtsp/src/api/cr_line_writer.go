package api

// Layer 2：CRLineWriter —— 终端 \r / \n 行内光标状态机。
//
// 设计约定（见 gtsp/doc/design/process-output-buffer-redesign.md §3.2）：
//   - 只维护两个一维绝对下标：lineStart（当前未换行行的起点 = 已定稿字节数）
//     与 cursor（当前写光标）；
//   - 零 pendingCR 状态、零相对长度换算、零满环计数特判；
//   - 对 \r 的处理是“把光标退回行首、原地覆写”，不删字节、不缩减 sink.Len()，
//     与真实终端一致（短行覆写长行会留下长行的尾巴，例如 hello\rHI\n → HIllo\n）。
//
// 本层不理解行内容、不做 UTF-8 对齐、也不做任何裁剪：它只把字节流翻译成
// 对一维数组接口的 WriteAt 调用。

// ByteArraySink 是 CRLineWriter 需要的一维数组接口（Layer 1 的 RingBuffer
// 与 Layer 3 内部把 head 分片一起纳入的写透镜像都实现它）。
type ByteArraySink interface {
	// WriteAt 在逻辑下标 offset 处写入 p（offset < Len() 时原地覆写，== Len() 时追加）。
	WriteAt(offset int64, p []byte)
	// Start 返回仍然保留的最小逻辑下标。
	Start() int64
	// Len 返回逻辑总长度。
	Len() int64
}

var newlineByte = []byte{'\n'}

// CRLineWriter 把含 \r / \n 的终端字节流翻译成一维数组写入。
type CRLineWriter struct {
	lineStart int64 // 当前未换行行的逻辑起始偏移（已定稿字节数）
	cursor    int64 // 当前写光标逻辑偏移
}

// Committed 返回“已定稿”上界：max(lineStart, sink.Start())。
//
// 单行超长导致 lineStart 滑出环外时，滑出部分视同已定稿/已淘汰，
// \r 最远只能退回 sink.Start()——否则会把光标指到已经不存在的字节上。
func (w *CRLineWriter) Committed(sink ByteArraySink) int64 {
	if start := sink.Start(); w.lineStart < start {
		return start
	}
	return w.lineStart
}

// Write 按段批量消费 p：
//
//	普通字节段 → sink.WriteAt(cursor, seg)，cursor += len(seg)
//	\r        → cursor = max(lineStart, sink.Start())（回到行首，不删字节）
//	\n        → 在 sink.Len() 处追加 '\n'，并令 lineStart = cursor = sink.Len()
//
// 逐字节函数调用是被刻意避免的：一段普通字节只调一次 WriteAt。
func (w *CRLineWriter) Write(p []byte, sink ByteArraySink) {
	for i := 0; i < len(p); {
		switch p[i] {
		case '\r':
			w.cursor = w.lineStart
			if start := sink.Start(); w.cursor < start {
				w.cursor = start
			}
			i++
		case '\n':
			// 行尾定稿：无论光标此刻在行内哪个位置，换行都追加在流末尾，
			// 这样“短行覆写长行”留下的尾巴仍然在同一行内（与终端一致）。
			sink.WriteAt(sink.Len(), newlineByte)
			w.lineStart = sink.Len()
			w.cursor = w.lineStart
			i++
		default:
			j := i
			for j < len(p) && p[j] != '\r' && p[j] != '\n' {
				j++
			}
			seg := p[i:j]
			sink.WriteAt(w.cursor, seg)
			w.cursor += int64(len(seg))
			i = j
		}
	}
}

// Flush 把当前未换行的尾巴视为已定稿（管道 EOF / 进程结束后调用）。
//
// 纯赋值操作，天然 100% 幂等：重复调用不会双计任何字节。
func (w *CRLineWriter) Flush(sink ByteArraySink) {
	w.lineStart = sink.Len()
	w.cursor = w.lineStart
}
