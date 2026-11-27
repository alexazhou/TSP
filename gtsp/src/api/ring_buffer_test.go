package api

// Layer 1 RingBuffer 的白盒测试（§3.1）。
//
// 判据分两类：
//  1. 定向用例：覆写 / 跨界（覆写 + 追加）/ 超容量单次写入 / 微环 / 越界 panic；
//  2. 差分模型：在**完整历史 []byte** 上做同样的 WriteAt / Append，再取尾部
//     maxBytes 作为期望窗口，与 RingBuffer 的保留区间逐字节比对。模型侧不关心
//     环形回绕，因此能独立验证“先覆写、后追加”这条铁律。

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

func TestRingBuffer_AppendAndSlice(t *testing.T) {
	r := NewRingBuffer(64)
	r.Append([]byte("hello"))
	r.Append([]byte(" world"))

	if got := r.Len(); got != 11 {
		t.Fatalf("Len = %d, want 11", got)
	}
	if got := r.Start(); got != 0 {
		t.Fatalf("Start = %d, want 0", got)
	}
	if got := r.String(); got != "hello world" {
		t.Fatalf("String = %q, want %q", got, "hello world")
	}
	if got := string(r.Slice(6, 11)); got != "world" {
		t.Fatalf("Slice(6,11) = %q", got)
	}
	// 区间被窗口/长度意外夹掉的情况
	if got := r.Slice(100, 200); got != nil {
		t.Fatalf("out-of-range Slice should be nil, got %q", got)
	}
	if got := r.Slice(5, 5); got != nil {
		t.Fatalf("empty Slice should be nil, got %q", got)
	}
}

func TestRingBuffer_WriteAtOverwriteInPlace(t *testing.T) {
	r := NewRingBuffer(64)
	r.Append([]byte("abcdef"))

	r.WriteAt(2, []byte("XY")) // 纯环内覆写

	if got := r.String(); got != "abXYef" {
		t.Fatalf("after in-place overwrite = %q, want %q", got, "abXYef")
	}
	if got := r.Len(); got != 6 {
		t.Fatalf("Len changed on pure overwrite: %d", got)
	}
}

func TestRingBuffer_WriteAtSpanningOverwriteAndAppend(t *testing.T) {
	r := NewRingBuffer(64)
	r.Append([]byte("abcdef"))

	r.WriteAt(4, []byte("XYZ")) // 先覆写 "ef"，再追加 "Z"

	if got := r.String(); got != "abcdXYZ" {
		t.Fatalf("after spanning write = %q, want %q", got, "abcdXYZ")
	}
	if got := r.Len(); got != 7 {
		t.Fatalf("Len = %d, want 7", got)
	}
}

func TestRingBuffer_WindowEviction(t *testing.T) {
	r := NewRingBuffer(8)
	r.Append([]byte("0123456789ab"))

	if got := r.Start(); got != 4 {
		t.Fatalf("Start = %d, want 4", got)
	}
	if got := r.String(); got != "456789ab" {
		t.Fatalf("retained = %q, want %q", got, "456789ab")
	}
	if cap := r.Cap(); cap > 8 {
		t.Fatalf("Cap = %d, want <= 8", cap)
	}
	// 已淘汰区间的写入必须被跳过：写 [0,4) 不改变任何保留字节
	r.WriteAt(0, []byte("XXXX"))
	if got := r.String(); got != "456789ab" {
		t.Fatalf("write into evicted region changed window: %q", got)
	}
	// 跨淘汰区与保留区的写入：只有保留区部分生效
	r.WriteAt(2, []byte("ABCD")) // 逻辑 2,3 已淘汰；4,5 有效 → "C","D" 写进 4,5
	if got := r.String(); got != "CD6789ab" {
		t.Fatalf("partial write into window = %q, want %q", got, "CD6789ab")
	}
}

func TestRingBuffer_SingleWriteLargerThanCapacity(t *testing.T) {
	r := NewRingBuffer(8)
	big := make([]byte, 100)
	for i := range big {
		big[i] = byte('a' + i%26)
	}
	r.Append(big)

	if got := r.Len(); got != 100 {
		t.Fatalf("Len = %d, want 100", got)
	}
	if got := r.String(); got != string(big[len(big)-8:]) {
		t.Fatalf("retained = %q, want last 8 bytes %q", got, string(big[len(big)-8:]))
	}
	if cap := r.Cap(); cap > 8 {
		t.Fatalf("Cap = %d, want <= 8 (no oversized allocation)", cap)
	}
}

func TestRingBuffer_MicroRing(t *testing.T) {
	r := NewRingBuffer(1)
	r.Append([]byte("abc"))
	if got := r.String(); got != "c" {
		t.Fatalf("maxBytes=1 retained %q, want %q", got, "c")
	}
	r.WriteAt(2, []byte("Z"))
	if got := r.String(); got != "Z" {
		t.Fatalf("maxBytes=1 after overwrite %q, want %q", got, "Z")
	}
}

func TestRingBuffer_WriteAtPanicsOutOfRange(t *testing.T) {
	r := NewRingBuffer(8)
	r.Append([]byte("abc"))

	for _, off := range []int64{-1, 4} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("WriteAt(offset=%d) should panic", off)
				}
			}()
			r.WriteAt(off, []byte("x"))
		}()
	}
}

func TestRingBuffer_CapNeverExceedsMaxBytes(t *testing.T) {
	for _, maxBytes := range []int{1, 3, 7, 64, 512, 4096} {
		r := NewRingBuffer(maxBytes)
		rng := rand.New(rand.NewSource(int64(maxBytes)))
		for i := 0; i < 200; i++ {
			n := rng.Intn(maxBytes*3 + 1)
			p := make([]byte, n)
			rng.Read(p)
			r.Append(p)
			if cap := r.Cap(); cap > maxBytes {
				t.Fatalf("maxBytes=%d: Cap = %d exceeds limit", maxBytes, cap)
			}
		}
	}
}

// TestRingBuffer_MatchesReferenceModel 是 Layer 1 的主判据：
// 参考模型 = 完整历史 []byte（WriteAt 覆写/追加，永不淘汰）；
// 期望窗口 = 模型尾部 maxBytes 字节。RingBuffer 的保留区间必须与之逐字节相等。
func TestRingBuffer_MatchesReferenceModel(t *testing.T) {
	for _, maxBytes := range []int{8, 64, 512} {
		t.Run(fmt.Sprintf("max=%d", maxBytes), func(t *testing.T) {
			rng := rand.New(rand.NewSource(int64(maxBytes) * 7919))
			r := NewRingBuffer(maxBytes)
			var model []byte // 完整历史

			for step := 0; step < 400; step++ {
				// 写入长度刻意覆盖：0、远小于窗口、等于窗口、远大于窗口
				var n int
				switch step % 5 {
				case 0:
					n = 0
				case 1:
					n = rng.Intn(maxBytes/2 + 1)
				case 2:
					n = rng.Intn(maxBytes + 1)
				case 3:
					n = maxBytes + rng.Intn(maxBytes+1)
				default:
					n = rng.Intn(3)
				}
				p := make([]byte, n)
				for i := range p {
					p[i] = byte('a' + rng.Intn(26))
				}

				// 一半概率走 WriteAt（含“回写已淘汰区间”），一半概率走 Append
				if len(model) > 0 && rng.Intn(2) == 0 {
					offset := int64(rng.Intn(len(model) + 1))
					r.WriteAt(offset, p)
					end := int(offset) + len(p)
					if end > len(model) {
						model = append(model, make([]byte, end-len(model))...)
					}
					copy(model[offset:], p)
				} else {
					r.Append(p)
					model = append(model, p...)
				}

				if got, want := r.Len(), int64(len(model)); got != want {
					t.Fatalf("step %d: Len = %d, want %d", step, got, want)
				}
				wantStart := len(model) - maxBytes
				if wantStart < 0 {
					wantStart = 0
				}
				if got := r.Start(); got != int64(wantStart) {
					t.Fatalf("step %d: Start = %d, want %d", step, got, wantStart)
				}
				want := model[wantStart:]
				if got := r.Slice(r.Start(), r.Len()); !bytes.Equal(got, want) {
					t.Fatalf("step %d: retained mismatch\n got=%q\nwant=%q", step, got, want)
				}
				if cap := r.Cap(); cap > maxBytes {
					t.Fatalf("step %d: Cap = %d > %d", step, cap, maxBytes)
				}
			}
		})
	}
}
