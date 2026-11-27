package api

import (
	"bytes"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"
)

// 本文件覆盖 Layer 3（ProcBuffer）的三件事：
//
//  1. 真头写透镜像的生命周期：前 headMax 字节内实时写透，越过 headMax 后永久冻结；
//  2. 未换行尾巴（pending）与 Flush 幂等：offset 模式只读已定稿区间；
//  3. 与「完整历史 + 终端语义」参考模型的差分：ring 内容、ReadTail、ReadHeadTail、
//     ReadFrom、Stats 全部按模型逐字节比对（含被淘汰区覆写、微环回绕、UTF-8 截断）。

// procTerminalModel 是 ProcBuffer 的独立参考模型：
//   - buf 保留**完整历史** A[0..Len())（真实实现只留尾部 maxBytes）；
//   - lineStart/cursor 逐字节推演终端语义（\r 回行首覆写、\n 追加定稿）；
//   - head 是 [0, headMax) 的写透镜像，按与实现相同的归一化顺序更新。
//
// 它与实现走完全不同的数据结构（完整切片 vs 环形下标），所以逐字节相等是有效判据。
type procTerminalModel struct {
	buf       []byte
	maxBytes  int
	headMax   int
	lineStart int64
	cursor    int64
	head      []byte
}

func (m *procTerminalModel) start() int64 {
	if s := int64(len(m.buf)) - int64(m.maxBytes); s > 0 {
		return s
	}
	return 0
}

func (m *procTerminalModel) committed() int64 {
	if start := m.start(); m.lineStart < start {
		return start
	}
	return m.lineStart
}

func (m *procTerminalModel) writeAt(offset int64, p []byte) {
	if len(p) == 0 {
		return
	}
	if start := m.start(); offset < start {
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
	if offset < int64(m.headMax) {
		n := len(p)
		if rem := m.headMax - int(offset); n > rem {
			n = rem
		}
		end := int(offset) + n
		if len(m.head) < end {
			m.head = append(m.head, make([]byte, end-len(m.head))...)
		}
		copy(m.head[int(offset):end], p[:n])
	}
	if int64(len(m.buf)) < offset+int64(len(p)) {
		m.buf = append(m.buf, make([]byte, int(offset)+len(p)-len(m.buf))...)
	}
	copy(m.buf[int(offset):], p)
}

func (m *procTerminalModel) write(p []byte) {
	for i := 0; i < len(p); {
		switch p[i] {
		case '\r':
			// 与 CRLineWriter 同规则：行首若已滑出窗口，光标只能退到窗口起点，
			// 否则整段覆写都会落在已淘汰区而被丢弃。
			m.cursor = m.lineStart
			if start := m.start(); m.cursor < start {
				m.cursor = start
			}
			i++
		case '\n':
			m.writeAt(int64(len(m.buf)), []byte{'\n'})
			m.lineStart = int64(len(m.buf))
			m.cursor = m.lineStart
			i++
		default:
			j := i
			for j < len(p) && p[j] != '\r' && p[j] != '\n' {
				j++
			}
			m.writeAt(m.cursor, p[i:j])
			m.cursor += int64(j - i)
			i = j
		}
	}
}

func (m *procTerminalModel) flush() {
	m.lineStart = int64(len(m.buf))
	m.cursor = m.lineStart
}

// check 把实现的所有读接口与模型逐字节比对。
func (m *procTerminalModel) check(t *testing.T, step int, b *ProcBuffer, tailMax int) {
	t.Helper()
	total := int64(len(m.buf))
	start := m.start()
	committed := m.committed()
	ctx := fmt.Sprintf("step %d (total=%d start=%d committed=%d)", step, total, start, committed)

	st := b.Stats()
	if st.TotalBytes != total || st.StartOffset != start || st.CommittedBytes != committed ||
		st.PendingBytes != total-committed || st.Overflow != (start > 0) {
		t.Fatalf("%s: Stats = %+v, want {Committed:%d Total:%d Start:%d Pending:%d Overflow:%v}",
			ctx, st, committed, total, start, total-committed, start > 0)
	}

	if got, want := b.String(), string(m.buf[start:]); got != want {
		t.Fatalf("%s: String = %q, want %q", ctx, got, want)
	}

	// ReadTail
	tail := b.ReadTail(tailMax)
	wantFrom := total - int64(tailMax)
	if wantFrom < start {
		wantFrom = start
	}
	if tailMax <= 0 || total == 0 {
		wantFrom = total
	}
	if got, want := string(tail.Data), string(m.buf[wantFrom:]); got != want {
		t.Fatalf("%s: ReadTail(%d) = %q, want %q", ctx, tailMax, got, want)
	}
	if tail.BeforeBytes != wantFrom || tail.TotalBytes != total || tail.Overflow != (start > 0) {
		t.Fatalf("%s: ReadTail(%d) meta = {before:%d total:%d overflow:%v}, want {before:%d total:%d overflow:%v}",
			ctx, tailMax, tail.BeforeBytes, tail.TotalBytes, tail.Overflow, wantFrom, total, start > 0)
	}

	// ReadHeadTail
	headCap := m.headMax
	ht := b.ReadHeadTail(m.headMax, tailMax)
	if !ht.Overflow && total <= int64(headCap+tailMax) {
		if ht.Split {
			t.Fatalf("%s: ReadHeadTail must not split when the whole stream fits", ctx)
		}
		if got, want := string(ht.Full), string(m.buf[:total]); got != want {
			t.Fatalf("%s: ReadHeadTail full = %q, want %q", ctx, got, want)
		}
	} else {
		if !ht.Split {
			t.Fatalf("%s: ReadHeadTail must split (overflow=%v total=%d headCap=%d tailMax=%d)",
				ctx, ht.Overflow, total, headCap, tailMax)
		}
		hn := len(m.head)
		if hn > headCap {
			hn = headCap
		}
		if got, want := string(ht.Head), string(m.head[:hn]); got != want {
			t.Fatalf("%s: ReadHeadTail head = %q, want %q", ctx, got, want)
		}
		if got, want := string(ht.Tail), string(m.buf[wantFrom:]); got != want {
			t.Fatalf("%s: ReadHeadTail tail = %q, want %q", ctx, got, want)
		}
	}
	if ht.TotalBytes != total || ht.StartOffset != start || ht.Overflow != (start > 0) {
		t.Fatalf("%s: ReadHeadTail meta = {total:%d start:%d overflow:%v}, want {total:%d start:%d overflow:%v}",
			ctx, ht.TotalBytes, ht.StartOffset, ht.Overflow, total, start, start > 0)
	}

	// ReadFrom 在若干偏移与窗口下都必须与模型一致。
	for _, off := range []int64{-3, 0, total / 3, total - 1, total, total + 7} {
		for _, window := range []int{0, 1, 5, 37} {
			res := b.ReadFrom(off, window)
			wantOff := off
			if wantOff < 0 {
				wantOff = 0
			}
			expired := wantOff < start && wantOff < committed
			wantNext := wantOff
			var wantData []byte
			var evicted int64
			if expired {
				evicted = start - wantOff
				wantNext = start
				to := start + int64(window)
				if to > committed {
					to = committed
				}
				if window > 0 && to > start {
					wantData = m.buf[start:to]
				}
			} else if wantOff < committed {
				to := wantOff + int64(window)
				if to > committed {
					to = committed
				}
				if window > 0 && to > wantOff {
					wantData = m.buf[wantOff:to]
				}
			}
			if got, want := string(res.Data), string(wantData); got != want {
				t.Fatalf("%s: ReadFrom(%d,%d).Data = %q, want %q", ctx, off, window, got, want)
			}
			if res.NextBaseOffset != wantNext || res.OffsetExpired != expired || res.EvictedBytes != evicted ||
				res.TotalBytes != total || res.CommittedBytes != committed || res.PendingBytes != total-committed {
				t.Fatalf("%s: ReadFrom(%d,%d) = {next:%d expired:%v evicted:%d total:%d committed:%d pending:%d}, "+
					"want {next:%d expired:%v evicted:%d total:%d committed:%d pending:%d}",
					ctx, off, window, res.NextBaseOffset, res.OffsetExpired, res.EvictedBytes,
					res.TotalBytes, res.CommittedBytes, res.PendingBytes,
					wantNext, expired, evicted, total, committed, total-committed)
			}
		}
	}
}

// randSegment 生成一段可含 \r、\n、多字节 UTF-8 的随机字节流。
//
// 末尾按随机长度截断，因此**会切断 UTF-8 字符**——这正是真实管道的行为，
// 也用来证明 ProcBuffer 不含任何 UTF-8 逻辑。
func randSegment(rnd *rand.Rand) []byte {
	words := []string{"alpha", "β", "中文", "10%", "\r", "\n", "line\r\n", "x", "千年"}
	n := 1 + rnd.Intn(120)
	out := make([]byte, 0, n+8)
	for len(out) < n {
		out = append(out, words[rnd.Intn(len(words))]...)
	}
	return out[:n]
}

// TestProcBufferDifferentialAgainstModel 是小环 / 微头 / 长流的随机差分。
//
// 维度：maxBytes ∈ {8, 64, 512}（强制回绕）× headMax ∈ {4, 16, 64}（强制真头冻结）
// × 60 步随机段；每步比对 Stats / String / ReadTail / ReadHeadTail / ReadFrom。
func TestProcBufferDifferentialAgainstModel(t *testing.T) {
	for _, maxBytes := range []int{8, 64, 512} {
		for _, headMax := range []int{4, 16, 64} {
			for seed := int64(1); seed <= 3; seed++ {
				rnd := rand.New(rand.NewSource(seed*1000 + int64(maxBytes) + int64(headMax)))
				b := &ProcBuffer{MaxBytes: maxBytes, HeadMaxBytes: headMax}
				m := &procTerminalModel{maxBytes: maxBytes, headMax: headMax}
				for step := 0; step < 60; step++ {
					seg := randSegment(rnd)
					n, err := b.Write(seg)
					if err != nil || n != len(seg) {
						t.Fatalf("Write = (%d,%v), want (%d,nil)", n, err, len(seg))
					}
					m.write(seg)
					m.check(t, step, b, 1+rnd.Intn(70))
				}
			}
		}
	}
}

// TestProcBufferHeadWriteThroughAndFreeze 钉住 §3.3 的真头生命周期契约：
// 前 headMax 字节内的 \r 覆写实时写透（运行中 Head 就是最新一帧），
// 一旦 lineStart 越过 headMax，head 永久冻结且不再被任何 \r 改动。
func TestProcBufferHeadWriteThroughAndFreeze(t *testing.T) {
	b := &ProcBuffer{MaxBytes: 4096, HeadMaxBytes: 8}

	if _, err := b.Write([]byte("abcdefgh")); err != nil {
		t.Fatal(err)
	}
	snap := b.ReadHeadTail(8, 8)
	if snap.Split {
		t.Fatalf("8-byte stream must not split, got %+v", snap)
	}
	if string(snap.Full) != "abcdefgh" {
		t.Fatalf("initial head = %q, want %q", snap.Full, "abcdefgh")
	}

	// \r 回到行首覆写：head 必须实时反映新帧（进度条场景）。
	if _, err := b.Write([]byte("\rXY")); err != nil {
		t.Fatal(err)
	}
	snap = b.ReadHeadTail(8, 8)
	if string(snap.Full) != "XYcdefgh" {
		t.Fatalf("head after \\r overwrite = %q, want %q", snap.Full, "XYcdefgh")
	}

	// cursor 仍在 [0, headMax) 内，覆写继续更新 head。
	if _, err := b.Write([]byte("0123")); err != nil {
		t.Fatal(err)
	}
	if got := string(b.head); got != "XY0123gh" {
		t.Fatalf("head while cursor < headMax = %q, want %q", got, "XY0123gh")
	}

	// \n 把 lineStart 推到 12 >= headMax：head 从此冻结。
	if _, err := b.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	frozen := string(b.head)
	if frozen != "XY0123gh" {
		t.Fatalf("head at freeze point = %q, want %q", frozen, "XY01efgh")
	}
	if _, err := b.Write([]byte("ZZZ\rQWERTY\r\nmore")); err != nil {
		t.Fatal(err)
	}
	if got := string(b.head); got != frozen {
		t.Fatalf("head must stay frozen after lineStart >= headMax: %q, want %q", got, frozen)
	}

	// 冻结的 head 必须仍是流的真开头（MaxBytes=4096，至今没有淘汰）。
	if st := b.Stats(); st.StartOffset != 0 {
		t.Fatalf("test invariant broken: StartOffset = %d, want 0", st.StartOffset)
	}
	if !bytes.HasPrefix([]byte(b.String()), []byte(frozen)) {
		t.Fatalf("head %q is not a prefix of the retained stream %q", frozen, b.String())
	}
}

// TestProcBufferTrueHeadSurvivesEviction 钉住真头与"尾环窗口开头"不是一回事：
// 溢出后 Head 必须仍是流的第 0 字节起，而不是当前保留区间（StartOffset）的开头。
func TestProcBufferTrueHeadSurvivesEviction(t *testing.T) {
	b := &ProcBuffer{MaxBytes: 16, HeadMaxBytes: 8}
	stream := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz")
	if _, err := b.Write(stream); err != nil {
		t.Fatal(err)
	}
	st := b.Stats()
	if st.StartOffset == 0 {
		t.Fatalf("test invariant: expected eviction, stats = %+v", st)
	}
	snap := b.ReadHeadTail(8, 8)
	if !snap.Split {
		t.Fatalf("expected a split snapshot, got %+v", snap)
	}
	if got, want := string(snap.Head), "01234567"; got != want {
		t.Fatalf("true head = %q, want %q (must come from byte 0, not from StartOffset %d)",
			got, want, st.StartOffset)
	}
	if got, want := string(snap.Tail), string(stream[len(stream)-8:]); got != want {
		t.Fatalf("tail = %q, want %q", got, want)
	}
}

// TestProcBufferPendingTailAndFlush 钉住未换行尾巴的可见性规则：
// offset 模式只读已定稿区间；Flush 把尾巴定稿且完全幂等（不双计）。
func TestProcBufferPendingTailAndFlush(t *testing.T) {
	b := &ProcBuffer{MaxBytes: 1024}

	if _, err := b.Write([]byte("progress 10%")); err != nil {
		t.Fatal(err)
	}
	st := b.Stats()
	if st.TotalBytes != 12 || st.CommittedBytes != 0 || st.PendingBytes != 12 {
		t.Fatalf("pending stats = %+v, want {Committed:0 Total:12 Pending:12}", st)
	}
	if res := b.ReadFrom(0, 100); len(res.Data) != 0 || res.NextBaseOffset != 0 {
		t.Fatalf("offset mode must not read the pending tail: %+v", res)
	}
	// Tail 模式仍能看到未定稿的进度帧。
	if got := string(b.ReadTail(100).Data); got != "progress 10%" {
		t.Fatalf("ReadTail = %q, want %q", got, "progress 10%")
	}

	// \r 覆写同一行：总长度不变（不追加），仍是 pending。
	if _, err := b.Write([]byte("\rprogress 50%")); err != nil {
		t.Fatal(err)
	}
	if st := b.Stats(); st.TotalBytes != 12 || st.CommittedBytes != 0 {
		t.Fatalf("after \\r overwrite stats = %+v, want total 12 (12-byte frame) / committed 0", st)
	}
	if got := string(b.ReadTail(100).Data); got != "progress 50%" {
		t.Fatalf("ReadTail after overwrite = %q, want %q", got, "progress 50%")
	}

	// \n 定稿：committed 追平 total。
	if _, err := b.Write([]byte("\ndone")); err != nil {
		t.Fatal(err)
	}
	st = b.Stats()
	if st.TotalBytes != 17 || st.CommittedBytes != 13 || st.PendingBytes != 4 {
		t.Fatalf("after newline stats = %+v, want {Committed:13 Total:17 Pending:4}", st)
	}
	res := b.ReadFrom(0, 100)
	if got, want := string(res.Data), "progress 50%\n"; got != want {
		t.Fatalf("ReadFrom after newline = %q, want %q", got, want)
	}

	// Flush：pending 定稿，重复调用不得双计。
	b.Flush()
	if st := b.Stats(); st.CommittedBytes != 17 || st.PendingBytes != 0 {
		t.Fatalf("after Flush stats = %+v, want committed 17 / pending 0", st)
	}
	b.Flush()
	b.Flush()
	if st := b.Stats(); st.CommittedBytes != 17 || st.PendingBytes != 0 {
		t.Fatalf("Flush must be idempotent, stats = %+v", st)
	}
	if got, want := string(b.ReadFrom(0, 100).Data), "progress 50%\ndone"; got != want {
		t.Fatalf("ReadFrom after Flush = %q, want %q", got, want)
	}
}

// TestProcBufferSingleLineLongerThanRing 覆盖单行超长（lineStart 滑出环外）：
// Committed 由 max(lineStart, Start()) 决定，不会指到已不存在的字节上。
func TestProcBufferSingleLineLongerThanRing(t *testing.T) {
	b := &ProcBuffer{MaxBytes: 16, HeadMaxBytes: 8}
	stream := []byte(strings.Repeat("ab", 40)) // 80 B，单行无换行
	if _, err := b.Write(stream); err != nil {
		t.Fatal(err)
	}
	st := b.Stats()
	if st.StartOffset != 64 || st.TotalBytes != 80 {
		t.Fatalf("stats = %+v, want start 64 / total 80", st)
	}
	if st.CommittedBytes != 64 {
		t.Fatalf("Committed must be clamped to Start(): got %d, want 64", st.CommittedBytes)
	}
	// \r 只能回到 Start()，不会退到已经被淘汰的行首。
	if _, err := b.Write([]byte("\rZZ")); err != nil {
		t.Fatal(err)
	}
	if got, want := string(b.String()), "ZZ"+strings.Repeat("ab", 7); got != want {
		t.Fatalf("after clamped \\r: %q, want %q", got, want)
	}
}

// TestProcBufferLargeChunkedWriteMatchesSingleWrite 钉住 64 KB 分块持锁不改语义。
func TestProcBufferLargeChunkedWriteMatchesSingleWrite(t *testing.T) {
	var whole bytes.Buffer
	for i := 0; i < 6000; i++ {
		fmt.Fprintf(&whole, "line %d progress %3d%%\rline %d done\n", i, i%100, i)
	}
	stream := whole.Bytes()
	if len(stream) <= writeLockChunkBytes {
		t.Fatalf("test stream too small to cross the %d-byte chunk boundary: %d", writeLockChunkBytes, len(stream))
	}

	b := &ProcBuffer{}
	if n, err := b.Write(stream); err != nil || n != len(stream) {
		t.Fatalf("Write = (%d,%v), want (%d,nil)", n, err, len(stream))
	}

	m := &procTerminalModel{maxBytes: DefaultProcRingBytes, headMax: DefaultHeadBytes}
	m.write(stream)
	// 分块边界必须与"一次性写入"完全等价：终端语义没有跨块状态。
	if got, want := b.String(), string(m.buf[m.start():]); got != want {
		t.Fatalf("chunked write diverged from the reference model (len %d vs %d)", len(got), len(want))
	}
	if st, want := b.Stats(), (BufferStats{
		CommittedBytes: m.committed(),
		TotalBytes:     int64(len(m.buf)),
		StartOffset:    m.start(),
		PendingBytes:   int64(len(m.buf)) - m.committed(),
		Overflow:       m.start() > 0,
	}); st != want {
		t.Fatalf("Stats = %+v, want %+v", st, want)
	}
}

// TestProcBufferNeverOverAllocates 钉住内存上界：ring cap <= MaxBytes，head cap <= HeadMaxBytes。
func TestProcBufferNeverOverAllocates(t *testing.T) {
	b := &ProcBuffer{MaxBytes: 64, HeadMaxBytes: 16}
	chunk := bytes.Repeat([]byte("x\r\n"), 21)
	for i := 0; i < 200; i++ {
		if _, err := b.Write(chunk); err != nil {
			t.Fatal(err)
		}
		if cap := b.ring.Cap(); cap > 64 {
			t.Fatalf("ring cap = %d, want <= 64", cap)
		}
		if cap := cap(b.head); cap > 16 {
			t.Fatalf("head cap = %d, want <= 16", cap)
		}
	}
	// 每个 "x\r\n" 只追加 2 字节（x 与 \n），\r 只是回行首覆写。
	if got, want := b.ring.Len(), int64(200*21*2); got != want {
		t.Fatalf("Len = %d, want %d", got, want)
	}
}

// TestProcBufferOversizedSingleWrite 单次写入超过整个窗口时只保留最后 MaxBytes 字节。
func TestProcBufferOversizedSingleWrite(t *testing.T) {
	b := &ProcBuffer{MaxBytes: 8}
	payload := []byte("0123456789ABCDEF")
	if n, err := b.Write(payload); err != nil || n != len(payload) {
		t.Fatalf("Write = (%d,%v)", n, err)
	}
	if got, want := b.String(), string(payload[len(payload)-8:]); got != want {
		t.Fatalf("String = %q, want %q", got, want)
	}
	if st := b.Stats(); st.StartOffset != 8 || st.TotalBytes != 16 {
		t.Fatalf("stats = %+v, want start 8 / total 16", st)
	}
}

// TestProcBufferOversizedSingleLineBeyondRing 覆盖 > 512 KB 的超长单行：
// 单次写入超过整个尾环容量时 ring 只保留最后 512 KB，真头仍是流的前 4 KB，
// Committed 由 max(lineStart, Start()) 决定（不至指向已被淘汰的字节）。
func TestProcBufferOversizedSingleLineBeyondRing(t *testing.T) {
	b := &ProcBuffer{}
	payload := bytes.Repeat([]byte("中"), 200*1024) // 614400 B，单行无换行
	n, err := b.Write(payload)
	if err != nil || n != len(payload) {
		t.Fatalf("Write = (%d,%v), want (%d,nil)", n, err, len(payload))
	}

	st := b.Stats()
	wantStart := int64(len(payload) - DefaultProcRingBytes)
	if st.TotalBytes != int64(len(payload)) || st.StartOffset != wantStart {
		t.Fatalf("stats = %+v, want total %d / start %d", st, len(payload), wantStart)
	}
	if st.CommittedBytes != wantStart || st.PendingBytes != int64(DefaultProcRingBytes) {
		t.Fatalf("stats = %+v, want committed %d / pending %d", st, wantStart, DefaultProcRingBytes)
	}
	if got, want := b.String(), string(payload[wantStart:]); got != want {
		t.Fatalf("retained tail diverged from the source stream")
	}
	if cap := b.ring.Cap(); cap > DefaultProcRingBytes {
		t.Fatalf("ring cap = %d, want <= %d", cap, DefaultProcRingBytes)
	}

	// 真头必须是流的前 4 KB，与"保留区间开头"无关。
	snap := b.ReadHeadTail(DefaultHeadBytes, 32*1024)
	if !snap.Split {
		t.Fatalf("expected a split snapshot, got split=false total=%d", snap.TotalBytes)
	}
	if got, want := string(snap.Head), string(payload[:DefaultHeadBytes]); got != want {
		t.Fatalf("true head is not the stream's first %d bytes", DefaultHeadBytes)
	}
}

// TestProcBufferOffsetBoundaries 覆盖 ReadFrom 的游标边界：不回退、过期上报、越界回显。
func TestProcBufferOffsetBoundaries(t *testing.T) {
	b := &ProcBuffer{MaxBytes: 16}
	if _, err := b.Write([]byte("0123456789abcdef\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write([]byte("XY")); err != nil { // 追加 2 B，淘汰 2 B
		t.Fatal(err)
	}

	// 19 logical bytes with MaxBytes=16 => StartOffset=3, Committed=17.
	if st := b.Stats(); st.StartOffset != 3 || st.CommittedBytes != 17 {
		t.Fatalf("stats = %+v, want start 3 / committed 17", st)
	}
	expired := b.ReadFrom(1, 4)
	if !expired.OffsetExpired || expired.EvictedBytes != 2 || expired.NextBaseOffset != 3 {
		t.Fatalf("expired read = %+v, want evicted 2 / next 3", expired)
	}
	if got := string(expired.Data); got != "3456" {
		t.Fatalf("expired read data = %q, want %q", got, "3456")
	}

	beyond := b.ReadFrom(99, 4)
	if beyond.OffsetExpired || beyond.NextBaseOffset != 99 || beyond.Data != nil {
		t.Fatalf("offset beyond committed must echo back: %+v", beyond)
	}

	atCommit := b.ReadFrom(b.Stats().CommittedBytes, 4)
	if atCommit.NextBaseOffset != 17 || atCommit.Data != nil {
		t.Fatalf("offset == committed must be a no-op echo: %+v", atCommit)
	}
}

// TestProcBufferPageSizeIsExact 是有意变更的判据：新 ReadFrom 纯 bytes，
// 单页长度恒等于 min(window, committed-offset)，不再有 UTF-8 对齐引入的 ±3 字节偏差。
func TestProcBufferPageSizeIsExact(t *testing.T) {
	b := &ProcBuffer{MaxBytes: 8192}
	stream := []byte(strings.Repeat("中文行\n", 4000))
	if _, err := b.Write(stream); err != nil {
		t.Fatal(err)
	}
	var off int64
	pages := 0
	for {
		res := b.ReadFrom(off, 100)
		if len(res.Data) == 0 {
			break
		}
		want := res.CommittedBytes - res.NextBaseOffset
		if want > 100 {
			want = 100
		}
		if int64(len(res.Data)) != want {
			t.Fatalf("page %d: len = %d, want exactly %d", pages, len(res.Data), want)
		}
		off = res.NextBaseOffset + int64(len(res.Data))
		pages++
	}
	if pages == 0 {
		t.Fatal("no pages were read")
	}
}

// TestProcBufferConcurrentReadWrite 在 -race 下覆盖写者与四个读者并发。
func TestProcBufferConcurrentReadWrite(t *testing.T) {
	b := &ProcBuffer{}
	var wg sync.WaitGroup
	stop := make(chan struct{})

	wg.Add(1)
	go func() {
		defer wg.Done()
		chunk := bytes.Repeat([]byte("并发写入 concurrency \n"), 64)
		for i := 0; i < 2000; i++ {
			if _, err := b.Write(chunk); err != nil {
				t.Errorf("Write failed: %v", err)
				return
			}
			if i%97 == 0 {
				b.Flush()
			}
		}
		close(stop)
	}()

	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var off int64
			for {
				select {
				case <-stop:
					return
				default:
				}
				res := b.ReadFrom(off, 1024)
				if len(res.Data) > 0 {
					off = res.NextBaseOffset + int64(len(res.Data))
				}
				_ = b.ReadTail(256)
				_ = b.ReadHeadTail(256, 256)
				_ = b.Stats()
			}
		}(i)
	}
	wg.Wait()
}

// TestProcBufferCloseIdempotent Close 必须幂等（Phase 1 为 no-op 钩子）。
func TestProcBufferCloseIdempotent(t *testing.T) {
	b := &ProcBuffer{MaxBytes: 16}
	if _, err := b.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	b.Close()
	b.Close()
	if got := b.String(); got != "hello" {
		t.Errorf("Close must not drop data in Phase 1, got %q", got)
	}
	if !b.closed {
		t.Errorf("Close must set the closed flag")
	}
}

// TestRegistryRemovalClosesBuffers 钉住 reaper / KillSession / KillAll 对 Close 的调用。
func TestRegistryRemovalClosesBuffers(t *testing.T) {
	newBP := func(session string) *BackgroundProcess {
		return &BackgroundProcess{
			ID:        "proc_x",
			SessionID: session,
			Stdout:    &ProcBuffer{},
			Stderr:    &ProcBuffer{},
		}
	}

	reg := NewProcessRegistry()
	a := newBP("s1")
	reg.Register(a)
	reg.KillSession("s1")
	if !a.Stdout.closed || !a.Stderr.closed {
		t.Errorf("KillSession must Close the stream buffers")
	}

	reg2 := NewProcessRegistry()
	b := newBP("s2")
	reg2.Register(b)
	reg2.KillAll()
	if !b.Stdout.closed || !b.Stderr.closed {
		t.Errorf("KillAll must Close the stream buffers")
	}

	reg3 := NewProcessRegistry()
	c := NewBPForTest("s3")
	reg3.Register(c)
	c.mu.Lock()
	c.done = true
	c.doneAt = c.StartedAt.Add(-2 * DefaultCompletedProcessTTL)
	c.mu.Unlock()
	if reaped := reg3.ReapOnce(DefaultCompletedProcessTTL); reaped != 1 {
		t.Fatalf("expected 1 reaped entry, got %d", reaped)
	}
	if !c.Stdout.closed || !c.Stderr.closed {
		t.Errorf("reaper must Close the stream buffers of removed entries")
	}
}

// NewBPForTest builds a BackgroundProcess with no OS resources for registry tests.
func NewBPForTest(session string) *BackgroundProcess {
	return &BackgroundProcess{
		ID:        "proc_reap",
		SessionID: session,
		StartedAt: time.Now(),
		Stdout:    &ProcBuffer{},
		Stderr:    &ProcBuffer{},
	}
}
