package unit_test

import (
	"context"
	"encoding/json"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gTSP/src/api"
	"gTSP/src/tools"
)

// strp 返回字符串指针（nil 表示"文件不存在"）。
func strp(s string) *string { return &s }

// newPatchRepo 建一个**确定性**的临时 git 仓，用于「把 patch 真应用一遍」的外部判据。
//
// 关键：显式关掉 `core.autocrlf` / `core.eol` / `core.safecrlf`。
// GitHub 的 windows runner 默认 `core.autocrlf=true`，此时 `git apply` 会把补丁里的
// LF **转换成 CRLF 再写盘**（实测：LF 补丁 → 工作区 `a\r\nB\r\nc\r\n`），于是
// 「apply 后与 after 逐字节相同」这条判据会因为**平台 EOL 策略**假红，而不是 diff 有问题。
// 判据本身一个字都不放松：仍然是 git apply + 逐字节比较。
func newPatchRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("环境无 git，跳过外部应用判据")
	}
	dir := t.TempDir()
	runInit := func(args ...string) bool {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Skipf("git %v 失败，跳过外部判据: %v %s", args, err, out)
		}
		return true
	}
	runInit("init", "-q")
	runInit("config", "core.autocrlf", "false")
	runInit("config", "core.eol", "lf")
	runInit("config", "core.safecrlf", "false")
	return dir
}

// isAbsolutePatchPath 判断 diff 头里的路径是否为绝对路径。
//
// 三种形态都要认：POSIX `/x`、Windows 盘符 `C:\x` / `C:/x`、UNC `\\server\share`。
// `git apply` 对任何绝对路径都拒收（POSIX 报 `invalid path`，Windows 盘符形态直接
// 报 `unable to find filename in patch`），所以判据侧必须把它们改写成相对名。
func isAbsolutePatchPath(p string) bool {
	if p == "" || p == "/dev/null" {
		return false
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
		return true
	}
	return len(p) >= 3 && p[1] == ':' &&
		((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) &&
		(p[2] == '\\' || p[2] == '/')
}

// rewriteAbsolutePatchHeads 把 diff 头（`--- …` / `+++ …`）里的绝对路径统一改写成
// `f.txt`，并返回对应的 `-p` 参数。相对路径原样返回 `-p1`。
func rewriteAbsolutePatchHeads(diffText string) (patchText string, strip string) {
	patchText, strip = diffText, "-p1"
	lines := strings.SplitN(patchText, "\n", 3)
	if len(lines) < 2 {
		return patchText, strip
	}
	rewritten := false
	for i := 0; i < 2; i++ {
		head := lines[i]
		switch {
		case strings.HasPrefix(head, "--- "):
			head = strings.TrimPrefix(head, "--- ")
		case strings.HasPrefix(head, "+++ "):
			head = strings.TrimPrefix(head, "+++ ")
		default:
			return patchText, strip // 头两行不是 ---/+++，交给 git 自己报错
		}
		if !isAbsolutePatchPath(head) {
			continue
		}
		patchText = strings.ReplaceAll(patchText, head, "f.txt")
		rewritten = true
	}
	if rewritten {
		strip = "-p0"
	}
	return patchText, strip
}

// applyDiffJudge 是**外部判据**：把生成的 unified diff 用 `git apply` 打到 before 上，
// 结果必须与 after 逐字节相同。只要这条过，就说明格式是"标准可应用"的，
// 而不是"看起来像 diff"。
//
// 三处按设计/平台做的适配（都不放松对 hunk 内容/行数/上下文的校验）：
//   - 绝对路径：D5 要求与调用方向一致，所以 diff 头里是绝对路径、不带 a/ b/ 前缀；
//     `git apply` 拒收绝对路径（含 Windows 盘符形态），这里把头部路径重写成 f.txt（-p0）后再应用。
//   - CRLF：diff 文本按 D4 统一 LF，因此判据在"LF 视图"上验收：before 先归一，
//     应用结果与 after 的 LF 视图比较。
//   - 平台 EOL 策略：临时仓显式 `core.autocrlf=false`（见 newPatchRepo），
//     否则 Windows 上 apply 会把 LF 转成 CRLF，判据会因环境而非 diff 假红。
func applyDiffJudge(t *testing.T, before *string, diffText, wantAfter string, normalizeEOL bool) {
	t.Helper()
	dir := newPatchRepo(t)

	patchText, strip := rewriteAbsolutePatchHeads(diffText)

	target := filepath.Join(dir, "f.txt")
	if before != nil {
		content := *before
		if normalizeEOL {
			content = strings.ReplaceAll(content, "\r\n", "\n")
		}
		if err := os.WriteFile(target, []byte(content), 0644); err != nil {
			t.Fatalf("写 before 失败: %v", err)
		}
	}

	patch := filepath.Join(dir, "p.diff")
	if err := os.WriteFile(patch, []byte(patchText), 0644); err != nil {
		t.Fatalf("写 patch 失败: %v", err)
	}

	cmd := exec.Command("git", "apply", strip, "--whitespace=nowarn", patch)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git apply 失败: %v\n输出:\n%s\n--- diff ---\n%s", err, out, patchText)
	}

	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("读应用结果失败: %v", err)
	}
	gotS, wantS := string(got), wantAfter
	if normalizeEOL {
		gotS = strings.ReplaceAll(gotS, "\r\n", "\n")
		wantS = strings.ReplaceAll(wantS, "\r\n", "\n")
	}
	if gotS != wantS {
		t.Fatalf("应用结果与 after 不一致\n got=%q\nwant=%q\n--- diff ---\n%s", gotS, wantS, patchText)
	}
}

// TestBuildFileExtend_StandardUnifiedDiff 覆盖 diff 生成的主干形态，
// 每条都同时校验：① 元信息（stats/hunks/omitted）② `git apply` 后逐字节一致。
func TestBuildFileExtend_StandardUnifiedDiff(t *testing.T) {
	ten := strings.Join([]string{"l1", "l2", "l3", "l4", "l5", "l6", "l7", "l8", "l9", "l10"}, "\n") + "\n"

	twelve := strings.Join([]string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12"}, "\n") + "\n"
	twoFar := strings.Replace(strings.Replace(twelve, "2\n", "TWO\n", 1), "11\n", "ELEVEN\n", 1)
	twoNear := strings.Replace(strings.Replace(twelve, "5\n", "FIVE\n", 1), "8\n", "EIGHT\n", 1)

	type tc struct {
		name         string
		path         string
		before       *string
		isNew        bool
		after        string
		wantHunks    int
		wantAdded    int
		wantRemoved  int
		normalizeEOL bool
	}
	cases := []tc{
		{
			name: "单行替换", path: "f.txt",
			before: strp("a\nb\nc\n"), after: "a\nB\nc\n",
			wantHunks: 1, wantAdded: 1, wantRemoved: 1,
		},
		{
			name: "多行替换（2行→3行）", path: "f.txt",
			before: strp(ten), after: strings.Replace(ten, "l4\nl5\n", "L4\nL4b\nL5\n", 1),
			wantHunks: 1, wantAdded: 3, wantRemoved: 2,
		},
		{
			name: "文件头变更", path: "f.txt",
			before: strp(ten), after: strings.Replace(ten, "l1\n", "HEAD\n", 1),
			wantHunks: 1, wantAdded: 1, wantRemoved: 1,
		},
		{
			name: "文件尾变更", path: "f.txt",
			before: strp(ten), after: strings.Replace(ten, "l10\n", "TAIL\n", 1),
			wantHunks: 1, wantAdded: 1, wantRemoved: 1,
		},
		{
			name: "无尾换行（两侧都无）", path: "f.txt",
			before: strp("a\nb"), after: "a\nB",
			wantHunks: 1, wantAdded: 1, wantRemoved: 1,
		},
		{
			name: "无尾换行（仅旧侧无）", path: "f.txt",
			before: strp("a\nb"), after: "a\nB\n",
			wantHunks: 1, wantAdded: 1, wantRemoved: 1,
		},
		{
			name: "CRLF 文件", path: "f.txt",
			before: strp("a\r\nb\r\nc\r\n"), after: "a\r\nB\r\nc\r\n",
			wantHunks: 1, wantAdded: 1, wantRemoved: 1, normalizeEOL: true,
		},
		{
			name: "新建文件", path: "f.txt",
			isNew: true, after: "x\ny\n",
			wantHunks: 1, wantAdded: 2, wantRemoved: 0,
		},
		{
			name: "两处远隔（各自成 hunk）", path: "f.txt",
			before: strp(twelve), after: twoFar,
			wantHunks: 2, wantAdded: 2, wantRemoved: 2,
		},
		{
			name: "两处相邻（合并为一个 hunk）", path: "f.txt",
			before: strp(twelve), after: twoNear,
			wantHunks: 1, wantAdded: 2, wantRemoved: 2,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ext := tools.BuildFileExtend(c.path, c.before, c.after, c.isNew)
			if ext == nil {
				t.Fatalf("期望有 __extend，实际为 nil")
			}
			if ext.Omitted != "" {
				t.Fatalf("不应 omit，实际 omitted=%q", ext.Omitted)
			}
			if ext.Diff == "" {
				t.Fatalf("diff 为空")
			}
			if ext.Stats == nil {
				t.Fatalf("diff_stats 缺失")
			}
			if ext.Stats.Hunks != c.wantHunks {
				t.Errorf("hunks=%d want=%d\n%s", ext.Stats.Hunks, c.wantHunks, ext.Diff)
			}
			if ext.Stats.Added != c.wantAdded {
				t.Errorf("added=%d want=%d", ext.Stats.Added, c.wantAdded)
			}
			if ext.Stats.Removed != c.wantRemoved {
				t.Errorf("removed=%d want=%d", ext.Stats.Removed, c.wantRemoved)
			}
			if ext.Truncated {
				t.Errorf("小用例不应截断")
			}
			if !strings.HasPrefix(ext.Diff, "--- ") {
				t.Errorf("缺少 --- 头: %q", ext.Diff)
			}
			if c.isNew && !strings.Contains(ext.Diff, "--- /dev/null") {
				t.Errorf("新建文件应以 /dev/null 作旧侧: %q", ext.Diff)
			}
			if !c.isNew && !strings.Contains(ext.Diff, "--- a/"+c.path) {
				t.Errorf("旧侧路径应为调用方原文 a/%s: %q", c.path, ext.Diff)
			}
			if !strings.Contains(ext.Diff, "+++ b/"+c.path) {
				t.Errorf("新侧路径应为 b/%s: %q", c.path, ext.Diff)
			}

			applyDiffJudge(t, c.before, ext.Diff, c.after, c.normalizeEOL)
		})
	}
}

// TestBuildFileExtend_NoChangeReturnsNil 内容未变化时不产生 __extend。
func TestBuildFileExtend_NoChangeReturnsNil(t *testing.T) {
	s := "same\n"
	if ext := tools.BuildFileExtend("f.txt", &s, "same\n", false); ext != nil {
		t.Fatalf("无变化应返回 nil，实际 %+v", ext)
	}
}

// TestBuildFileExtend_Unrepresentable 二进制/非 UTF-8/超大 → 只报原因，不给 diff。
func TestBuildFileExtend_Unrepresentable(t *testing.T) {
	cases := []struct {
		name   string
		before *string
		after  string
		want   string
	}{
		{"二进制", strp("a\x00b\n"), "a\x00c\n", "binary"},
		{"非UTF8", strp("\xff\xfe\n"), "\xff\xfd\n", "non_utf8"},
		{"过大", strp(strings.Repeat("x\n", 600000)), "small\n", "too_large"},
		{"过大-新侧", strp("small\n"), strings.Repeat("y\n", 600000), "too_large"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ext := tools.BuildFileExtend("f.txt", c.before, c.after, false)
			if ext == nil {
				t.Fatalf("应返回 __extend（带 omitted 原因）")
			}
			if ext.Omitted != c.want {
				t.Fatalf("omitted=%q want=%q", ext.Omitted, c.want)
			}
			if ext.Diff != "" {
				t.Errorf("不可表示时不应给 diff")
			}
		})
	}
}

// TestBuildFileExtend_Truncation 超大 diff 必须截断，且 diff_stats 仍是**全量**。
func TestBuildFileExtend_Truncation(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 2000; i++ {
		b.WriteString(strings.Repeat("o", 20))
		b.WriteString("\n")
	}
	before := b.String()
	after := strings.ReplaceAll(before, "o", "n")

	ext := tools.BuildFileExtend("f.txt", &before, after, false)
	if ext == nil || ext.Stats == nil {
		t.Fatalf("应有 diff 与 stats")
	}
	if !ext.Truncated {
		t.Fatalf("2000 行全改应触发截断")
	}
	if ext.Stats.Added != 2000 || ext.Stats.Removed != 2000 {
		t.Errorf("stats 应按全量算: added=%d removed=%d", ext.Stats.Added, ext.Stats.Removed)
	}
	if !strings.Contains(ext.Diff, "bytes omitted) ...") {
		t.Errorf("截断应带省略标记: %q", ext.Diff[maxInt(0, len(ext.Diff)-120):])
	}
	if lines := strings.Count(ext.Diff, "\n"); lines > 420 {
		t.Errorf("截断后行数 %d 超过预算", lines)
	}
	if len(ext.Diff) > 17*1024 {
		t.Errorf("截断后字节数 %d 超预算", len(ext.Diff))
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ---- handler 级：确认 __extend 真的挂在结果上 ----

func TestEditHandler_ReturnsExtendDiff(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(p, []byte("alpha\nbeta\ngamma\n"), 0644); err != nil {
		t.Fatal(err)
	}
	session := setupTestSession(dir)

	params, _ := json.Marshal(tools.EditParams{FilePath: p, OldString: "beta", NewString: "BETA"})
	res, err := tools.EditHandler(context.Background(), session, params)
	if err != nil {
		t.Fatalf("EditHandler 失败: %v", err)
	}
	got := res.(tools.EditResult)
	if got.Status != "success" {
		t.Fatalf("status=%q", got.Status)
	}
	if got.Extend == nil || got.Extend.Diff == "" {
		t.Fatalf("edit 结果缺 __extend.diff: %+v", got.Extend)
	}
	if got.Extend.Stats == nil || got.Extend.Stats.Added != 1 || got.Extend.Stats.Removed != 1 {
		t.Fatalf("diff_stats 不符: %+v", got.Extend.Stats)
	}

	// 序列化后字段名必须是 __extend（客户端按这个名字摘）
	raw, _ := json.Marshal(got)
	if !strings.Contains(string(raw), `"__extend"`) {
		t.Fatalf("序列化结果缺 __extend 字段: %s", raw)
	}
	// 核心字段仍在，且 diff 不在**顶层**（只在 __extend 里）
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("结果不是 JSON 对象: %v", err)
	}
	if _, ok := top["diff"]; ok {
		t.Fatalf("diff 不应平铺在结果顶层: %s", raw)
	}
	if _, ok := top["__extend"]; !ok {
		t.Fatalf("缺少 __extend: %s", raw)
	}
}

func TestWriteFileHandler_ReturnsExtendDiff(t *testing.T) {
	dir := t.TempDir()
	session := setupTestSession(dir)

	t.Run("新建文件", func(t *testing.T) {
		p := filepath.Join(dir, "new.txt")
		params, _ := json.Marshal(tools.WriteFileParams{Path: p, Content: "one\ntwo\n"})
		res, err := tools.WriteFileHandler(context.Background(), session, params)
		if err != nil {
			t.Fatalf("WriteFileHandler 失败: %v", err)
		}
		got := res.(tools.WriteFileResult)
		if got.Extend == nil || !strings.Contains(got.Extend.Diff, "--- /dev/null") {
			t.Fatalf("新建文件应给 /dev/null 侧: %+v", got.Extend)
		}
		if got.Extend.Stats.Added != 2 || got.Extend.Stats.Removed != 0 {
			t.Fatalf("stats 不符: %+v", got.Extend.Stats)
		}
	})

	t.Run("覆盖已有文件", func(t *testing.T) {
		p := filepath.Join(dir, "exist.txt")
		if err := os.WriteFile(p, []byte("one\ntwo\n"), 0644); err != nil {
			t.Fatal(err)
		}
		params, _ := json.Marshal(tools.WriteFileParams{Path: p, Content: "one\nTWO\nthree\n"})
		res, err := tools.WriteFileHandler(context.Background(), session, params)
		if err != nil {
			t.Fatalf("WriteFileHandler 失败: %v", err)
		}
		got := res.(tools.WriteFileResult)
		if got.Extend == nil || got.Extend.Diff == "" {
			t.Fatalf("覆盖文件应给 diff: %+v", got.Extend)
		}
		before := "one\ntwo\n"
		applyDiffJudge(t, &before, got.Extend.Diff, "one\nTWO\nthree\n", false)
	})

	t.Run("内容未变不给 diff", func(t *testing.T) {
		p := filepath.Join(dir, "same.txt")
		if err := os.WriteFile(p, []byte("same\n"), 0644); err != nil {
			t.Fatal(err)
		}
		params, _ := json.Marshal(tools.WriteFileParams{Path: p, Content: "same\n"})
		res, err := tools.WriteFileHandler(context.Background(), session, params)
		if err != nil {
			t.Fatalf("WriteFileHandler 失败: %v", err)
		}
		if got := res.(tools.WriteFileResult); got.Extend != nil {
			t.Fatalf("无变化不应给 __extend: %+v", got.Extend)
		}
	})
}

// TestBuildFileExtend_ContextIsThreeLines 锁死「上下文 3 行」与 hunk 头格式。
//
// 这条是给变异测试用的判据：把 diffContextLines 改成 2 或 4，hunk 头就不再是
// `@@ -2,7 +2,7 @@`，此处必然变红（否则说明没有任何用例真正盯着上下文行数）。
func TestBuildFileExtend_ContextIsThreeLines(t *testing.T) {
	lines := []string{"l1", "l2", "l3", "l4", "l5", "l6", "l7", "l8", "l9", "l10"}
	before := strings.Join(lines, "\n") + "\n"
	after := strings.Replace(before, "l5\n", "L5\n", 1)

	ext := tools.BuildFileExtend("f.txt", &before, after, false)
	if ext == nil || ext.Stats == nil {
		t.Fatalf("应有 diff 与 stats")
	}
	if ext.Stats.ContextLines != 3 {
		t.Fatalf("context_lines=%d want=3", ext.Stats.ContextLines)
	}
	// 变更在第 5 行、上下文各 3 行 ⇒ 2..8 共 7 行
	if !strings.Contains(ext.Diff, "@@ -2,7 +2,7 @@\n") {
		t.Fatalf("hunk 头不符（应为 @@ -2,7 +2,7 @@）:\n%s", ext.Diff)
	}
	// 上下文行数自校验：hunk 里以空格开头的行必须恰好 6 行（3 前 + 3 后）
	ctx := 0
	for _, ln := range strings.Split(ext.Diff, "\n") {
		if strings.HasPrefix(ln, " ") {
			ctx++
		}
	}
	if ctx != 6 {
		t.Fatalf("上下文字面行数=%d want=6\n%s", ctx, ext.Diff)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 末行「换行态」必须算作行身份的一部分
//
// 反例来源（gtsp 测试 2026-11-29 验收打回）：同一行文本「后面有 \n」与
// 「是文件末尾且无 \n」若被当成同一行，就会产出
//   ① 「context 行 + \ No newline 标记」这种 git 拒收的组合（apply rc=1）；
//   ② 纯换行态变化被判成「无变化」，diff 只有 ---/+++ 两行、hunks=0（apply rc=128）。
// 下面 C1–C4 就是当时给出的四个复现形状，全部要求「apply 后与 after 逐字节相同」。
// ─────────────────────────────────────────────────────────────────────────────

func TestBuildFileExtend_TrailingNewlineIdentity(t *testing.T) {
	type tc struct {
		name          string
		before        *string
		after         string
		wantHunks     int
		wantAdded     int
		wantRemoved   int
		wantEOLMarker bool // 期望出现 `\ No newline at end of file`
	}
	cases := []tc{
		{
			// C1：旧侧末行无换行，新侧只剩首行（首行在两侧的换行态不同）
			name:      "C1 旧侧末行无换行 + 截断到首行",
			before:    strp("alpha\ndelta\ngamma\nalpha\n中文行"),
			after:     "alpha",
			wantHunks: 1, wantAdded: 1, wantRemoved: 5, wantEOLMarker: true,
		},
		{
			// C2：只删掉结尾换行
			name:      "C2 仅去掉结尾换行",
			before:    strp("a\nb\n"),
			after:     "a\nb",
			wantHunks: 1, wantAdded: 1, wantRemoved: 1, wantEOLMarker: true,
		},
		{
			// C3：只加上结尾换行
			name:      "C3 仅补上结尾换行",
			before:    strp("a\nb"),
			after:     "a\nb\n",
			wantHunks: 1, wantAdded: 1, wantRemoved: 1, wantEOLMarker: true,
		},
		{
			// C4：删掉末行，旧末行无换行、新末行无换行
			name:      "C4 删掉末行（两侧都无结尾换行）",
			before:    strp("l1\nl2\nl3"),
			after:     "l1\nl2",
			wantHunks: 1, wantAdded: 1, wantRemoved: 2, wantEOLMarker: true,
		},
		{
			name:      "空文件 → 单行无结尾换行",
			before:    strp(""),
			after:     "x",
			wantHunks: 1, wantAdded: 1, wantRemoved: 0, wantEOLMarker: true,
		},
		{
			name:      "空文件 → 单行带结尾换行（不应有标记）",
			before:    strp(""),
			after:     "x\n",
			wantHunks: 1, wantAdded: 1, wantRemoved: 0,
		},
		{
			name:      "单行文件仅换行态变化",
			before:    strp("only"),
			after:     "only\n",
			wantHunks: 1, wantAdded: 1, wantRemoved: 1, wantEOLMarker: true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ext := tools.BuildFileExtend("f.txt", c.before, c.after, false)
			if ext == nil {
				t.Fatalf("内容有变化却返回 nil（纯换行态变化被漏判）before=%q after=%q", *c.before, c.after)
			}
			if ext.Omitted != "" {
				t.Fatalf("不应 omit，实际 %q", ext.Omitted)
			}
			if ext.Diff == "" || ext.Stats == nil {
				t.Fatalf("diff/stats 缺失: %+v", ext)
			}
			if ext.Stats.Hunks != c.wantHunks {
				t.Errorf("hunks=%d want=%d\n%s", ext.Stats.Hunks, c.wantHunks, ext.Diff)
			}
			if ext.Stats.Added != c.wantAdded || ext.Stats.Removed != c.wantRemoved {
				t.Errorf("stats=%d/%d want=%d/%d\n%s",
					ext.Stats.Added, ext.Stats.Removed, c.wantAdded, c.wantRemoved, ext.Diff)
			}
			// context 行两侧必须字节一致 ⇒ 紧跟在「空格开头」行后的
			// `\ No newline` 标记都是非法组合（git 会拒收）。
			lines := strings.Split(ext.Diff, "\n")
			for i := 0; i+1 < len(lines); i++ {
				if strings.HasPrefix(lines[i], " ") && strings.HasPrefix(lines[i+1], "\\ No newline") {
					t.Fatalf("context 行后出现 \\ No newline 标记（git 不接受）:\n%s", ext.Diff)
				}
			}
			hasMarker := strings.Contains(ext.Diff, "\\ No newline at end of file")
			if hasMarker != c.wantEOLMarker {
				t.Errorf("\\ No newline 标记=%v want=%v\n%s", hasMarker, c.wantEOLMarker, ext.Diff)
			}
			applyDiffJudge(t, c.before, ext.Diff, c.after, false)
		})
	}
}

// TestBuildFileExtend_RandomRoundTrip 随机往返属性测试：
// 随机行内容、随机增删改、**随机末行换行态**，判据固定为
// 「`git apply` 后与 after 逐字节相同」——这是唯一能覆盖「换行态 × 结构」组合空间的判据。
//
// 固定随机种子，失败可复现。
func TestBuildFileExtend_RandomRoundTrip(t *testing.T) {
	// 与 applyDiffJudge 同一个确定性仓（关掉 core.autocrlf，否则 Windows 上
	// apply 会把 LF 转 CRLF，逐字节判据会假红）。
	dir := newPatchRepo(t)

	rng := rand.New(rand.NewSource(402))
	alphabet := []string{"a", "b", "c", "d", "e", "中文", "x y", "  ind"}

	genLines := func() []string {
		n := rng.Intn(7)
		out := make([]string, n)
		for i := range out {
			out[i] = alphabet[rng.Intn(len(alphabet))]
		}
		return out
	}
	render := func(lines []string, finalNL bool) string {
		if len(lines) == 0 {
			return ""
		}
		s := strings.Join(lines, "\n")
		if finalNL {
			s += "\n"
		}
		return s
	}
	mutate := func(src []string) []string {
		out := append([]string(nil), src...)
		for k := rng.Intn(3); k >= 0; k-- {
			switch rng.Intn(3) {
			case 0: // 删
				if len(out) > 0 {
					i := rng.Intn(len(out))
					out = append(out[:i], out[i+1:]...)
				}
			case 1: // 增
				i := rng.Intn(len(out) + 1)
				out = append(out[:i], append([]string{alphabet[rng.Intn(len(alphabet))]}, out[i:]...)...)
			case 2: // 改
				if len(out) > 0 {
					out[rng.Intn(len(out))] = alphabet[rng.Intn(len(alphabet))]
				}
			}
		}
		return out
	}
	totalLines := func(s string) int {
		if s == "" {
			return 0
		}
		n := strings.Count(s, "\n")
		if !strings.HasSuffix(s, "\n") {
			n++
		}
		return n
	}

	const rounds = 300
	onlyNL := 0
	same := 0
	for i := 0; i < rounds; i++ {
		var beforeLines, afterLines []string
		if i%5 == 4 { // 20% 两侧独立随机（差异更大）
			beforeLines, afterLines = genLines(), genLines()
		} else {
			beforeLines = genLines()
			afterLines = mutate(beforeLines)
		}
		beforeNL, afterNL := rng.Intn(2) == 0, rng.Intn(2) == 0
		// 每 10 轮注入 2 例「内容完全相同、只有末行换行态不同」——
		// 这正是打回时漏判、会产出空 diff 的形状，必须专门覆盖。
		if i%10 == 3 {
			afterLines, beforeNL, afterNL = beforeLines, true, false
		} else if i%10 == 5 {
			afterLines, beforeNL, afterNL = beforeLines, false, true
		}
		before := render(beforeLines, beforeNL)
		after := render(afterLines, afterNL)
		if before == after {
			same++
			continue
		}
		if strings.TrimSuffix(before, "\n") == strings.TrimSuffix(after, "\n") {
			onlyNL++
		}

		ext := tools.BuildFileExtend("f.txt", &before, after, false)
		if ext == nil {
			t.Fatalf("case %d: 内容有变化却返回 nil\nbefore=%q\nafter=%q", i, before, after)
		}
		if ext.Diff == "" || ext.Stats == nil {
			t.Fatalf("case %d: diff/stats 缺失（纯换行态变化？）\nbefore=%q\nafter=%q\n%+v", i, before, after, ext)
		}
		if ext.Stats.Hunks < 1 {
			t.Fatalf("case %d: hunks=%d\nbefore=%q\nafter=%q\n%s", i, ext.Stats.Hunks, before, after, ext.Diff)
		}
		if d := ext.Stats.Added - ext.Stats.Removed; d != totalLines(after)-totalLines(before) {
			t.Fatalf("case %d: added-removed=%d 与行数差 %d 不符\nbefore=%q\nafter=%q\n%s",
				i, d, totalLines(after)-totalLines(before), before, after, ext.Diff)
		}

		// 外部判据：写 before → apply → 逐字节比对 after
		target := filepath.Join(dir, "f.txt")
		if err := os.WriteFile(target, []byte(before), 0644); err != nil {
			t.Fatalf("case %d: 写 before 失败: %v", i, err)
		}
		patch := filepath.Join(dir, "p.diff")
		if err := os.WriteFile(patch, []byte(ext.Diff), 0644); err != nil {
			t.Fatalf("case %d: 写 patch 失败: %v", i, err)
		}
		applyCmd := exec.Command("git", "apply", "-p1", "--whitespace=nowarn", patch)
		applyCmd.Dir = dir
		if out, err := applyCmd.CombinedOutput(); err != nil {
			t.Fatalf("case %d: git apply 失败: %v\n输出: %s\nbefore=%q\nafter=%q\n--- diff ---\n%s",
				i, err, out, before, after, ext.Diff)
		}
		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatalf("case %d: 读结果失败: %v", i, err)
		}
		if string(got) != after {
			t.Fatalf("case %d: apply 结果与 after 不一致\n got=%q\nwant=%q\nbefore=%q\n--- diff ---\n%s",
				i, string(got), after, before, ext.Diff)
		}
	}
	t.Logf("随机往返 %d 轮：全部 apply 后逐字节一致（其中仅换行态变化 %d 例，两侧内容相同跳过 %d 例）",
		rounds, onlyNL, same)
}

// TestToolDescriptionsMentionExtend 交付标准 5：模型可见的工具说明必须与实现一致。
// `__extend` 是新出现的返回字段，两个工具的 Description 都要提到它（并说明面向 LLM 的
// 客户端会摘掉，避免模型以为自己能看到 diff）。这条判据防「实现加了、说明没加」回退。
func TestToolDescriptionsMentionExtend(t *testing.T) {
	for _, schema := range []api.ToolDefinition{tools.EditSchema, tools.WriteFileSchema} {
		if !strings.Contains(schema.Description, "__extend") {
			t.Errorf("%s 的 Description 未提及 __extend: %q", schema.Name, schema.Description)
		}
		if !strings.Contains(schema.Description, "unified diff") {
			t.Errorf("%s 的 Description 未说明 __extend 内容是 unified diff", schema.Name)
		}
		if !strings.Contains(schema.Description, "strip") {
			t.Errorf("%s 的 Description 未说明客户端会摘掉该字段（模型看不到）", schema.Name)
		}
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 判据自身的跨平台适配（守卫：不要把这两个适配删掉）
//
// CI 事故（run 46287969404，windows-amd64）：9 个子例「应用结果与 after 不一致」+
// TestWriteFileHandler_ReturnsExtendDiff/覆盖已有文件 报
// `error: unable to find filename in patch at …/p.diff:1`。
// 根因有两层，都是**判据侧**而非 diff 实现：
//   ① windows runner 默认 core.autocrlf=true ⇒ git apply 把 LF 补丁转 CRLF 写盘，
//      逐字节比较必然不等（macOS 上把 GIT_CONFIG_GLOBAL 设 autocrlf=true 可原地复现）；
//   ② diff 头里是 Windows 绝对路径（C:\…），git apply 解析不出文件名。
// ─────────────────────────────────────────────────────────────────────────────

func TestRewriteAbsolutePatchHeads(t *testing.T) {
	const hunk = "@@ -1,2 +1,2 @@\n a\n-b\n+B\n"
	cases := []struct {
		name      string
		diff      string
		wantStrip string
		wantNamed []string // 头部期望包含的片段
		wantNot   []string
	}{
		{
			name:      "相对路径不动",
			diff:      "--- a/f.txt\n+++ b/f.txt\n" + hunk,
			wantStrip: "-p1",
			wantNamed: []string{"--- a/f.txt", "+++ b/f.txt"},
		},
		{
			name:      "POSIX 绝对路径",
			diff:      "--- /tmp/x/f.txt\n+++ /tmp/x/f.txt\n" + hunk,
			wantStrip: "-p0",
			wantNamed: []string{"--- f.txt", "+++ f.txt"},
			wantNot:   []string{"/tmp/x/f.txt"},
		},
		{
			// 事故 ② 的原样形状
			name:      "Windows 反斜杠绝对路径",
			diff:      `--- C:\Users\RUNNER~1\AppData\Local\Temp\X\f.txt` + "\n" + `+++ C:\Users\RUNNER~1\AppData\Local\Temp\X\f.txt` + "\n" + hunk,
			wantStrip: "-p0",
			wantNamed: []string{"--- f.txt", "+++ f.txt"},
			wantNot:   []string{`C:\Users`},
		},
		{
			name:      "Windows 正斜杠绝对路径",
			diff:      "--- C:/Users/x/f.txt\n+++ C:/Users/x/f.txt\n" + hunk,
			wantStrip: "-p0",
			wantNamed: []string{"--- f.txt", "+++ f.txt"},
			wantNot:   []string{"C:/Users"},
		},
		{
			name:      "UNC 路径",
			diff:      `--- \\server\share\f.txt` + "\n" + `+++ \\server\share\f.txt` + "\n" + hunk,
			wantStrip: "-p0",
			wantNamed: []string{"--- f.txt", "+++ f.txt"},
			wantNot:   []string{`\\server`},
		},
		{
			name:      "新建文件：旧侧 /dev/null 保留，新侧绝对路径改写",
			diff:      "--- /dev/null\n+++ C:\\tmp\\f.txt\n" + hunk,
			wantStrip: "-p0",
			wantNamed: []string{"--- /dev/null", "+++ f.txt"},
			wantNot:   []string{`C:\tmp`},
		},
		{
			name:      "头两行不是 ---/+++：原样交给 git 报错",
			diff:      "not a diff\nat all\n",
			wantStrip: "-p1",
			wantNamed: []string{"not a diff", "at all"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, strip := rewriteAbsolutePatchHeads(c.diff)
			if strip != c.wantStrip {
				t.Fatalf("strip=%q want=%q", strip, c.wantStrip)
			}
			for _, w := range c.wantNamed {
				if !strings.Contains(got, w) {
					t.Errorf("改写结果缺 %q:\n%s", w, got)
				}
			}
			for _, w := range c.wantNot {
				if strings.Contains(got, w) {
					t.Errorf("改写结果残留 %q:\n%s", w, got)
				}
			}
			// 行数不变（只换路径，不动结构）
			if n1, n2 := strings.Count(c.diff, "\n"), strings.Count(got, "\n"); n1 != n2 {
				t.Errorf("行数变了: %d -> %d", n1, n2)
			}
		})
	}
}

// TestApplyJudgeHandlesWindowsAbsoluteHead 把「Windows 绝对路径头」这一形状端到端跑一遍：
// 判据仍走真 `git apply` + 逐字节比较，因此这条在任何平台上都能守住事故 ②。
func TestApplyJudgeHandlesWindowsAbsoluteHead(t *testing.T) {
	before := "one\ntwo\n"
	diff := "--- C:\\Users\\RUNNER~1\\AppData\\Local\\Temp\\X\\exist.txt\n" +
		"+++ C:\\Users\\RUNNER~1\\AppData\\Local\\Temp\\X\\exist.txt\n" +
		"@@ -1,2 +1,3 @@\n one\n-two\n+TWO\n+three\n"
	applyDiffJudge(t, &before, diff, "one\nTWO\nthree\n", false)
}

// TestPatchRepoIgnoresHostAutocrlf 锁住「临时仓关掉 autocrlf」这一适配：
// 即便宿主全局配置是 autocrlf=true，判据也必须拿到 LF 逐字节一致的结果。
// （不做这一步，Windows CI 上 apply 会把 LF 转 CRLF 而假红。）
func TestPatchRepoIgnoresHostAutocrlf(t *testing.T) {
	dir := newPatchRepo(t)
	cmd := exec.Command("git", "config", "--get", "core.autocrlf")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("读取 core.autocrlf 失败: %v %s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "false" {
		t.Fatalf("临时仓 core.autocrlf=%q，应为 false", got)
	}
}
