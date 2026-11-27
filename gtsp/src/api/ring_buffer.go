package api

// Layer 1：RingBuffer —— 一维逻辑字节数组 A[0 .. Len()) 的滑动窗口容器。
//
// 设计约定（见 gtsp/doc/design/process-output-buffer-redesign.md §3.1）：
//   - 对外**只**暴露一维下标接口：WriteAt / Append / Slice / Start / Len / Cap；
//   - 物理容量上限、物理起点 head、取模回绕时机与受控扩容**全部隐藏**在内部，
//     上层（Layer 2/3）无需感知何时跨过 ringMax；
//   - 保留区间恒为 A[Start(), Len())：更老的字节已被覆盖，只能通过 Start() 观测。
//
// 并发：本结构**无锁**。调用方（Layer 3 的 ProcBuffer）负责持锁，这样
// “写透 head + 写尾环”能落在同一个临界区里，不会出现 Head 与 Ring 不一致的中间态。

// RingBuffer 是无锁、纯字节的一维滑动窗口数组。
type RingBuffer struct {
	maxBytes int    // 物理窗口容量上限（默认 DefaultProcRingBytes = 512 KB）
	buf      []byte // 物理环形存储（受控扩容：cap(buf) <= maxBytes 恒成立）
	head     int    // 最老保留字节的物理下标（未满环时恒为 0）
	length   int64  // 一维数组的逻辑总长度 Len()
}

// NewRingBuffer 构造一个容量上限为 maxBytes 的空 RingBuffer。
// maxBytes <= 0 时使用 DefaultProcRingBytes（512 KB）。
func NewRingBuffer(maxBytes int) RingBuffer {
	if maxBytes <= 0 {
		maxBytes = DefaultProcRingBytes
	}
	return RingBuffer{maxBytes: maxBytes}
}

// MaxBytes 返回物理窗口容量上限（供 Layer 3 同步自身配置用）。
func (r *RingBuffer) MaxBytes() int {
	return r.maxBytes
}

// SetMaxBytes 覆盖容量上限（测试用它配微环；生产由 NewRingBuffer 固定）。
//
// 只允许在累计写入量未超过新上限时改小，否则已有的 head 映射会失效——
// 与其默默算错，不如直接 panic 暴露误用。
func (r *RingBuffer) SetMaxBytes(maxBytes int) {
	if maxBytes <= 0 {
		maxBytes = DefaultProcRingBytes
	}
	if int64(len(r.buf)) > int64(maxBytes) {
		panic("RingBuffer.SetMaxBytes: shrink below retained bytes")
	}
	r.maxBytes = maxBytes
}

// Len 返回一维数组的当前逻辑总长度。
func (r *RingBuffer) Len() int64 {
	return r.length
}

// Start 返回当前仍保留在窗口内的最小有效下标：max(0, length - len(buf))。
func (r *RingBuffer) Start() int64 {
	start := r.length - int64(len(r.buf))
	if start < 0 {
		return 0
	}
	return start
}

// Cap 返回底层物理切片容量（单测断言 cap(buf) <= maxBytes 用）。
func (r *RingBuffer) Cap() int {
	return cap(r.buf)
}

// physOf 把一维逻辑下标映射为物理下标。
//
// **必须对当前有效长度 len(buf) 取模**，而不是对 maxBytes 取模：未满环时
// head == 0 且 len(buf) < maxBytes，按 maxBytes 取模会算出流域外的下标。
func (r *RingBuffer) physOf(offset int64) int {
	size := len(r.buf)
	idx := (int64(r.head) + (offset - r.Start())) % int64(size)
	if idx < 0 {
		idx += int64(size)
	}
	return int(idx)
}

// copyIn 把 p 写到一维下标的 offset 处（调用方保证 offset >= Start() 且
// offset+len(p) <= length，即纯环内覆写），必要时跨越物理回绕点分两段拷贝。
func (r *RingBuffer) copyIn(offset int64, p []byte) {
	size := len(r.buf)
	idx := r.physOf(offset)
	written := 0
	for written < len(p) {
		chunk := size - idx
		if chunk > len(p)-written {
			chunk = len(p) - written
		}
		copy(r.buf[idx:idx+chunk], p[written:written+chunk])
		written += chunk
		idx = 0
	}
}

// WriteAt 在一维数组逻辑下标 offset 处写入 p。
//
// 前置契约：0 <= offset <= r.Len()。越界直接 panic，避免产生未定义空洞。
//
// 铁律（§3.1）：写入区间可能同时跨越「已淘汰区」「环内覆写区」「末尾追加区」，
// 必须**先覆写、后追加**——追加会推进 head 与 Start()，顺序颠倒会把刚覆写的
// 区间判成过期。
func (r *RingBuffer) WriteAt(offset int64, p []byte) {
	if offset < 0 || offset > r.length {
		panic("RingBuffer.WriteAt: offset out of range")
	}
	if len(p) == 0 {
		return
	}

	// 1) 跳过已滑出窗口的前缀（纯过期位置覆写不改变 length）。
	if start := r.Start(); offset < start {
		skip := start - offset
		if skip > int64(len(p)) {
			skip = int64(len(p))
		}
		offset += skip
		p = p[skip:]
		if len(p) == 0 {
			return
		}
	}

	// 2) 阶段 A：环内原地覆写 [offset, min(offset+len(p), length))。
	if offset < r.length {
		ov := r.length - offset
		if ov > int64(len(p)) {
			ov = int64(len(p))
		}
		r.copyIn(offset, p[:ov])
		p = p[ov:]
	}

	// 3) 阶段 B：剩余部分从 length 起追加（可能触发扩容与回绕）。
	if len(p) > 0 {
		r.appendTail(p)
	}
}

// Append 等价于 WriteAt(Len(), p)。
func (r *RingBuffer) Append(p []byte) {
	r.WriteAt(r.length, p)
}

// appendTail 在末尾追加 p，并维护 length / head / buf。
//
// 扩容**永远夹到 maxBytes**：可以按需几何增长（避免小段追加的 O(n²) 拷贝），
// 但 cap(buf) 绝不允许超过 maxBytes，512 KB 的内存上界恒成立。
func (r *RingBuffer) appendTail(p []byte) {
	maxBytes := r.maxBytes
	n := len(p)
	r.length += int64(n)

	// 单次追加就超过整个窗口：只保留最后 maxBytes 字节，不额外分配。
	if n >= maxBytes {
		if cap(r.buf) < maxBytes {
			r.buf = make([]byte, maxBytes)
		} else {
			r.buf = r.buf[:maxBytes]
		}
		copy(r.buf, p[n-maxBytes:])
		r.head = 0
		return
	}

	space := maxBytes - len(r.buf)
	if n <= space {
		if cap(r.buf)-len(r.buf) < n {
			// 扩容夹到 maxBytes 的几何增长：`cap(buf) <= maxBytes` 的内存上界
			// 仍然成立，同时避免「每次小段追加都整块 copy」的 O(n²)。
			// Layer 2 会按行把一段流拆成多个小 WriteAt（每行 2 次），精确
			// 分配在这种粒度下会把 160 KB 的写入放大成 GB 级拷贝。
			want := len(r.buf) * 2
			if want < len(r.buf)+n {
				want = len(r.buf) + n
			}
			if want > maxBytes {
				want = maxBytes
			}
			grown := make([]byte, len(r.buf), want)
			copy(grown, r.buf)
			r.buf = grown
		}
		base := len(r.buf)
		r.buf = r.buf[:base+n]
		copy(r.buf[base:], p)
		return
	}

	// 本次追加填满并回绕：先把容量精确扩到 maxBytes，再填满尾部、从 head 起环形覆写。
	if cap(r.buf) < maxBytes {
		exact := make([]byte, len(r.buf), maxBytes)
		copy(exact, r.buf)
		r.buf = exact
	}
	r.buf = append(r.buf, p[:space]...)
	rest := p[space:]
	for len(rest) > 0 {
		w := copy(r.buf[r.head:], rest)
		r.head = (r.head + w) % maxBytes
		rest = rest[w:]
	}
}

// Slice 返回一维数组 [from, to) 与有效窗口 [Start(), Len()) 的交集拷贝。
// 交集为空返回 nil。
func (r *RingBuffer) Slice(from, to int64) []byte {
	start := r.Start()
	if from < start {
		from = start
	}
	if to > r.length {
		to = r.length
	}
	if from >= to {
		return nil
	}
	n := int(to - from)
	out := make([]byte, n)
	size := len(r.buf)
	idx := r.physOf(from)
	written := 0
	for written < n {
		chunk := size - idx
		if chunk > n-written {
			chunk = n - written
		}
		copy(out[written:written+chunk], r.buf[idx:idx+chunk])
		written += chunk
		idx = 0
	}
	return out
}

// String 物化整个保留区间（仅测试/调试用，生产路径请用 Slice）。
func (r *RingBuffer) String() string {
	return string(r.Slice(r.Start(), r.length))
}
