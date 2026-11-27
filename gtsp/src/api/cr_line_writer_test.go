package api

// Layer 2 CRLineWriter 的白盒测试（§3.2）。
//
// 两个判据层次：
//  1. 终端语义定向用例：\r\n 跨块拆分、进度条原地刷新、短行覆写长行（留尾巴，
//     与真实终端一致）、Flush 幂等；
//  2. 逐字节参考模型差分：模型按“一个字节一个动作”实现终端语义，writer 按
//     “段批量”实现；随机流（含 \r、\n、\r\n、跨块拆分）下两者保留区间必须逐字节相等。

import (
	"bytes"
	"math/rand"
	"testing"
)

// memSink 是“无限宽一维数组”的 ByteArraySink 实现：覆写 + 追加，永不淘汰。
type memSink struct {
	data []byte
}

func (m *memSink) WriteAt(offset int64, p []byte) {
	if offset < 0 || offset > int64(len(m.data)) {
		panic("memSink.WriteAt: offset out of range")
	}
	end := int(offset) + len(p)
	if end > len(m.data) {
		m.data = append(m.data, make([]byte, end-len(m.data))...)
	}
	copy(m.data[offset:], p)
}

func (m *memSink) Start() int64 { return 0 }
func (m *memSink) Len() int64   { return int64(len(m.data)) }
func (m *memSink) String() string {
	return string(m.data)
}

func TestCRLineWriter_TerminalSemantics(t *testing.T) {
	cases := []struct {
		name         string
		chunks       []string
		wantStream   string
		wantCommit   int64 // Flush 之前的 CommittedBytes
		flushChecked bool
	}{
		{
			name:       "plain newline",
			chunks:     []string{"abc\n"},
			wantStream: "abc\n",
			wantCommit: 4,
		},
		{
			name:       "crlf collapsed to lf",
			chunks:     []string{"abc\r\n"},
			wantStream: "abc\n",
			wantCommit: 4,
		},
		{
			name:       "cr at end of write, lf in next write",
			chunks:     []string{"abc\r", "\n"},
			wantStream: "abc\n",
			wantCommit: 4,
		},
		{
			name:       "progress bar overwrites in place",
			chunks:     []string{"10%\r50%\r100%\n"},
			wantStream: "100%\n",
			wantCommit: 5,
		},
		{
			name:       "short line over long line keeps tail (terminal semantics)",
			chunks:     []string{"hello\rHI\n"},
			wantStream: "HIllo\n",
			wantCommit: 6,
		},
		{
			name:       "carriage return alone does not commit",
			chunks:     []string{"abc"},
			wantStream: "abc",
			wantCommit: 0,
		},
		{
			name:       "cr then normal bytes then lf",
			chunks:     []string{"ab\r", "cd", "\n", "ef"},
			wantStream: "cd\nef",
			wantCommit: 3,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sink := &memSink{}
			var w CRLineWriter
			for _, chunk := range tc.chunks {
				w.Write([]byte(chunk), sink)
			}
			if got := sink.String(); got != tc.wantStream {
				t.Fatalf("stream = %q, want %q", got, tc.wantStream)
			}
			if got := w.Committed(sink); got != tc.wantCommit {
				t.Fatalf("Committed = %d, want %d", got, tc.wantCommit)
			}
		})
	}
}

func TestCRLineWriter_FlushIsIdempotent(t *testing.T) {
	sink := &memSink{}
	var w CRLineWriter
	w.Write([]byte("pending tail without newline"), sink)

	if got := w.Committed(sink); got != 0 {
		t.Fatalf("before Flush Committed = %d, want 0", got)
	}
	if got := sink.Len(); got != int64(len("pending tail without newline")) {
		t.Fatalf("bytes must already be in sink, Len = %d", got)
	}

	w.Flush(sink)
	first := w.Committed(sink)
	w.Flush(sink)
	w.Flush(sink)

	if first != sink.Len() {
		t.Fatalf("after Flush Committed = %d, want Len %d", first, sink.Len())
	}
	if got := w.Committed(sink); got != first {
		t.Fatalf("repeated Flush changed Committed: %d -> %d", first, got)
	}
	if got := sink.Len(); got != first {
		t.Fatalf("Flush must not append bytes: Len = %d, committed = %d", got, first)
	}
}

// TestCRLineWriter_CursorClampedToWindowStart 钉住“lineStart 滑出环外”这条边界：
// 单行超长把行首顶出窗口后，\r 最多退回 sink.Start()，绝不能指到已淘汰字节。
func TestCRLineWriter_CursorClampedToWindowStart(t *testing.T) {
	ring := NewRingBuffer(8)
	var w CRLineWriter

	w.Write([]byte("abcdefghij"), &ring) // 无换行：窗口只剩 "cdefghij"，lineStart 仍是 0
	if got, want := ring.String(), "cdefghij"; got != want {
		t.Fatalf("ring = %q, want %q", got, want)
	}
	if got := w.Committed(&ring); got != ring.Start() {
		t.Fatalf("Committed = %d, want clamped to Start %d", got, ring.Start())
	}

	w.Write([]byte("\rX"), &ring) // \r 退回 max(lineStart=0, Start=2)=2，再原地写 X

	if got, want := ring.String(), "Xdefghij"; got != want {
		t.Fatalf("after \\r overwrite ring = %q, want %q", got, want)
	}
	if got := ring.Len(); got != 10 {
		t.Fatalf("overwrite must not append: Len = %d", got)
	}
}

// byteModel 是逐字节参考模型：一个字节一个动作，与 writer 的段批量实现完全独立。
type byteModel struct {
	data      []byte
	lineStart int64
	cursor    int64
}

func (m *byteModel) feed(p []byte) {
	for _, b := range p {
		switch b {
		case '\r':
			m.cursor = m.lineStart
		case '\n':
			m.data = append(m.data, '\n')
			m.lineStart = int64(len(m.data))
			m.cursor = m.lineStart
		default:
			if int(m.cursor) < len(m.data) {
				m.data[m.cursor] = b
			} else {
				m.data = append(m.data, b)
			}
			m.cursor++
		}
	}
}

func (m *byteModel) committed() int64 { return m.lineStart }

func TestCRLineWriter_MatchesByteModel(t *testing.T) {
	alphabet := []byte{'a', 'b', 'c', '\r', '\n', '\r', '\n', 'Z'}
	for seed := int64(0); seed < 20; seed++ {
		rng := rand.New(rand.NewSource(seed))
		sink := &memSink{}
		model := &byteModel{}
		var w CRLineWriter

		for step := 0; step < 60; step++ {
			n := rng.Intn(9) // 0..8 字节，刻意制造 \r 与 \n 被拆到两次 Write 的情形
			chunk := make([]byte, n)
			for i := range chunk {
				chunk[i] = alphabet[rng.Intn(len(alphabet))]
			}
			w.Write(chunk, sink)
			model.feed(chunk)

			if !bytes.Equal(sink.data, model.data) {
				t.Fatalf("seed %d step %d: stream mismatch\n got=%q\nwant=%q", seed, step, sink.data, model.data)
			}
			if got, want := w.Committed(sink), model.committed(); got != want {
				t.Fatalf("seed %d step %d: Committed = %d, want %d", seed, step, got, want)
			}
		}

		// EOF：Flush 后双方都应“整条流已定稿”
		w.Flush(sink)
		if got := w.Committed(sink); got != sink.Len() {
			t.Fatalf("seed %d: after Flush Committed = %d, want Len %d", seed, got, sink.Len())
		}
	}
}
