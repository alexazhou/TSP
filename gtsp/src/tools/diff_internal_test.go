package tools

import (
	"math/rand"
	"strings"
	"testing"
)

// applyOpsToA 用编辑动作序列作用在 a 上，返回结果行；同时校验动作自洽
// （上下文/删除行必须与 a 对应位置逐字相同，索引不能越界）。
func applyOpsToA(t *testing.T, a []string, ops []diffOp) []string {
	t.Helper()
	out := make([]string, 0, len(a))
	for i, op := range ops {
		switch op.kind {
		case ' ':
			if op.oldIdx < 0 || op.oldIdx >= len(a) {
				t.Fatalf("op#%d context oldIdx=%d 越界 (len=%d)", i, op.oldIdx, len(a))
			}
			if a[op.oldIdx] != op.text {
				t.Fatalf("op#%d context 文本不符: a[%d]=%q op=%q", i, op.oldIdx, a[op.oldIdx], op.text)
			}
			out = append(out, op.text)
		case '-':
			if op.oldIdx < 0 || op.oldIdx >= len(a) {
				t.Fatalf("op#%d delete oldIdx=%d 越界", i, op.oldIdx)
			}
			if a[op.oldIdx] != op.text {
				t.Fatalf("op#%d delete 文本不符: a[%d]=%q op=%q", i, op.oldIdx, a[op.oldIdx], op.text)
			}
		case '+':
			if op.oldIdx != -1 {
				t.Fatalf("op#%d insert 的 oldIdx 应为 -1，实际 %d", i, op.oldIdx)
			}
			out = append(out, op.text)
		default:
			t.Fatalf("op#%d 非法 kind=%q", i, op.kind)
		}
	}
	return out
}

// lcsLen 用 O(n*m) DP 求最长公共子序列长度，作为「最小编辑距离」的外部参照。
func lcsLen(a, b []string) int {
	dp := make([][]int, len(a)+1)
	for i := range dp {
		dp[i] = make([]int, len(b)+1)
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			if a[i-1] == b[j-1] {
				dp[i][j] = dp[i-1][j-1] + 1
			} else if dp[i-1][j] >= dp[i][j-1] {
				dp[i][j] = dp[i-1][j]
			} else {
				dp[i][j] = dp[i][j-1]
			}
		}
	}
	return dp[len(a)][len(b)]
}

// TestMyersOps_TransformAndMinimal 用随机用例同时验证两件事：
//  1. 动作序列作用在 a 上必须得到 b（正确性）；
//  2. 编辑次数必须等于 DP 算出的最小编辑距离（最小性，防止退化成「全删全加」）。
func TestMyersOps_TransformAndMinimal(t *testing.T) {
	rng := rand.New(rand.NewSource(20261129))
	alphabet := []string{"a", "b", "c"}

	gen := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = alphabet[rng.Intn(len(alphabet))]
		}
		return out
	}

	cases := 0
	for iter := 0; iter < 2000; iter++ {
		a := gen(rng.Intn(10))
		b := gen(rng.Intn(10))
		ops, ok := myersOps(a, b, 64)
		if !ok {
			t.Fatalf("小用例不应熔断: a=%v b=%v", a, b)
		}
		got := applyOpsToA(t, a, ops)
		if strings.Join(got, "\x00") != strings.Join(b, "\x00") {
			t.Fatalf("结果不符\na=%v\nb=%v\ngot=%v\nops=%v", a, b, got, ops)
		}
		edits := 0
		for _, op := range ops {
			if op.kind != ' ' {
				edits++
			}
		}
		want := len(a) + len(b) - 2*lcsLen(a, b)
		if edits != want {
			t.Fatalf("非最小编辑: edits=%d want=%d\na=%v\nb=%v", edits, want, a, b)
		}
		cases++
	}
	t.Logf("随机用例 %d 条全部通过", cases)
}

// TestDiffLines_Transform 覆盖前后缀快路径（含整块相同、整块新增、整块删除）。
func TestDiffLines_Transform(t *testing.T) {
	cases := []struct {
		name string
		a, b []string
	}{
		{"both empty", nil, nil},
		{"pure insert", nil, []string{"x", "y"}},
		{"pure delete", []string{"x", "y"}, nil},
		{"identical", []string{"x", "y"}, []string{"x", "y"}},
		{"middle replace", []string{"a", "b", "c"}, []string{"a", "B", "c"}},
		{"prefix+suffix", []string{"h", "1", "2", "3", "t"}, []string{"h", "9", "t"}},
		{"interleaved", []string{"a", "b", "a", "b"}, []string{"b", "a", "b", "a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops := diffLines(tc.a, tc.b)
			got := applyOpsToA(t, tc.a, ops)
			if strings.Join(got, "\x00") != strings.Join(tc.b, "\x00") {
				t.Fatalf("结果不符: got=%v want=%v ops=%v", got, tc.b, ops)
			}
		})
	}
}

// TestMiddleOps_AbortFallsBackToBlockReplace 验证熔断路径：编辑距离超限时
// 退化为「中段整块替换」，但结果依然正确。
func TestMiddleOps_AbortFallsBackToBlockReplace(t *testing.T) {
	a := []string{"a1", "a2", "a3"}
	b := []string{"b1", "b2", "b3"}
	ops := middleOps(a, b, len(a), 0) // 直接调用，内部 maxDiffEditDist 不会触发；此处只验正确性
	got := applyOpsToA(t, a, ops)
	if strings.Join(got, "\x00") != strings.Join(b, "\x00") {
		t.Fatalf("结果不符: got=%v want=%v", got, b)
	}

	// 真熔断：把上限压到 1 后调用 myersOps，必须返回 ok=false
	if _, ok := myersOps(a, b, 1); ok {
		t.Fatalf("编辑距离 6 > 上限 1，应熔断返回 ok=false")
	}
}

// TestCmpLinesTagsTermination 锁死行身份的换行态语义：
// 只有「该侧末行」受 finalNewline 影响，且比较键是单射（stripLineTag 可无损还原）。
func TestCmpLinesTagsTermination(t *testing.T) {
	withNL := cmpLines([]string{"a", "b"}, true)
	noNL := cmpLines([]string{"a", "b"}, false)

	if withNL[0] != noNL[0] {
		t.Fatalf("非末行不应受 finalNewline 影响: %q vs %q", withNL[0], noNL[0])
	}
	if withNL[1] == noNL[1] {
		t.Fatalf(`末行换行态不同必须产生不同身份，实际都是 %q`, withNL[1])
	}
	for _, pair := range [][2]any{
		{withNL, []string{"a", "b"}},
		{noNL, []string{"a", "b"}},
	} {
		tagged := pair[0].([]string)
		want := pair[1].([]string)
		for i := range tagged {
			if got := stripLineTag(tagged[i]); got != want[i] {
				t.Fatalf("stripLineTag(%q)=%q want=%q", tagged[i], got, want[i])
			}
		}
	}

	// 空侧没有行，也就没有标记。
	if got := cmpLines(nil, false); got != nil {
		t.Fatalf("空侧应返回 nil，实际 %v", got)
	}
	if got := stripLineTag(""); got != "" {
		t.Fatalf("stripLineTag(\"\")=%q", got)
	}
}
