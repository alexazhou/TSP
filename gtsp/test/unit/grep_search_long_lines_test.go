package unit_test

import (
	"context"
	"encoding/json"
	"errors"
	"gTSP/src/api"
	"gTSP/src/tools"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

const (
	omittedMatch   = "[Omitted long matching line]"
	omittedContext = "[Omitted long context line]"
)

func grepLong(t *testing.T, dir string, p tools.GrepSearchParams) tools.GrepSearchResult {
	t.Helper()
	p.Path = dir
	raw, _ := json.Marshal(p)
	res, err := tools.GrepSearchHandler(context.Background(), setupTestSession(dir), raw)
	if err != nil {
		t.Fatalf("grep_search error: %v", err)
	}
	return res.(tools.GrepSearchResult)
}

func writeLongFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestGrepSearch_LongLineBoundary64K(t *testing.T) {
	for _, n := range []int{65535, 65536, 70000} {
		dir := t.TempDir()
		long := strings.Repeat("x", n)
		writeLongFile(t, dir, "a.txt", "NEEDLE first\n"+long+"\nNEEDLE last\n")
		out := grepLong(t, dir, tools.GrepSearchParams{Pattern: "NEEDLE", FixedStrings: true})
		if len(out.Matches) != 2 {
			t.Fatalf("line of %d bytes: got %d matches, want 2: %+v", n, len(out.Matches), out)
		}
		if out.Matches[0].LineNumber != 1 || out.Matches[1].LineNumber != 3 {
			t.Errorf("line of %d bytes: line numbers %d,%d", n, out.Matches[0].LineNumber, out.Matches[1].LineNumber)
		}
		if out.Truncated {
			t.Errorf("line of %d bytes: truncated should be false", n)
		}
	}
}

func TestGrepSearch_LongLineItselfMatches(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("a", 40000) + "NEEDLE" + strings.Repeat("b", 40000)
	writeLongFile(t, dir, "a.txt", "short NEEDLE\n"+long+"\n")
	out := grepLong(t, dir, tools.GrepSearchParams{Pattern: "NEEDLE", FixedStrings: true})
	if len(out.Matches) != 2 {
		t.Fatalf("got %d matches, want 2: %+v", len(out.Matches), out)
	}
	if out.Matches[0].Content != "short NEEDLE" {
		t.Errorf("first content = %q", out.Matches[0].Content)
	}
	if out.Matches[1].LineNumber != 2 || out.Matches[1].Content != omittedMatch {
		t.Errorf("long match = %+v, want line 2 with %q", out.Matches[1], omittedMatch)
	}
	if out.Truncated {
		t.Errorf("omitted line must not set truncated")
	}

	// regex path as well
	out = grepLong(t, dir, tools.GrepSearchParams{Pattern: "nee.le"})
	if len(out.Matches) != 2 || out.Matches[1].Content != omittedMatch {
		t.Errorf("regex: %+v", out)
	}
}

func TestGrepSearch_OmittedContextLines(t *testing.T) {
	dir := t.TempDir()
	longCtx := strings.Repeat("c", 3000)
	longMatch := "NEEDLE" + strings.Repeat("m", 3000)
	writeLongFile(t, dir, "a.txt", longCtx+"\nNEEDLE hit\n"+longMatch+"\nNEEDLE again\n"+longCtx+"\n")
	out := grepLong(t, dir, tools.GrepSearchParams{Pattern: "NEEDLE", FixedStrings: true, Context: 1})
	if len(out.Matches) != 3 {
		t.Fatalf("got %d matches, want 3: %+v", len(out.Matches), out)
	}
	// match on line 2: context = [long non-matching line, "NEEDLE hit", long matching line]
	got := out.Matches[0].Context
	want := []string{omittedContext, "NEEDLE hit", omittedMatch}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("context of line 2 = %q, want %q", got, want)
	}
	// long matching line itself
	if out.Matches[1].Content != omittedMatch {
		t.Errorf("content of line 3 = %q", out.Matches[1].Content)
	}
	got = out.Matches[1].Context
	want = []string{"NEEDLE hit", omittedMatch, "NEEDLE again"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("context of line 3 = %q, want %q", got, want)
	}
	got = out.Matches[2].Context
	want = []string{omittedMatch, "NEEDLE again", omittedContext}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("context of line 4 = %q, want %q", got, want)
	}
	if out.Truncated {
		t.Errorf("omitted lines must not set truncated")
	}
}

func TestGrepSearch_RuneBoundary2000(t *testing.T) {
	cases := []struct {
		name string
		line string
		omit bool
	}{
		{"ascii 2000", "NEEDLE" + strings.Repeat("x", 1994), false},
		{"ascii 2001", "NEEDLE" + strings.Repeat("x", 1995), true},
		{"chinese 2000", "NEEDLE" + strings.Repeat("中", 1994), false},
		{"chinese 2001", "NEEDLE" + strings.Repeat("中", 1995), true},
	}
	for _, c := range cases {
		if utf8.RuneCountInString(c.line) != map[bool]int{false: 2000, true: 2001}[c.omit] {
			t.Fatalf("%s: bad fixture length", c.name)
		}
		dir := t.TempDir()
		writeLongFile(t, dir, "a.txt", c.line+"\n")
		out := grepLong(t, dir, tools.GrepSearchParams{Pattern: "NEEDLE", FixedStrings: true})
		if len(out.Matches) != 1 {
			t.Fatalf("%s: got %d matches", c.name, len(out.Matches))
		}
		if c.omit {
			if out.Matches[0].Content != omittedMatch {
				t.Errorf("%s: content = %q, want omitted", c.name, out.Matches[0].Content)
			}
		} else if out.Matches[0].Content != c.line {
			t.Errorf("%s: content changed", c.name)
		}
	}
}

func TestGrepSearch_TotalResultByteLimit(t *testing.T) {
	dir := t.TempDir()
	line := "NEEDLE " + strings.Repeat("y", 1500)
	var b strings.Builder
	for i := 0; i < 60; i++ {
		b.WriteString(line + "\n")
	}
	writeLongFile(t, dir, "a.txt", b.String())
	out := grepLong(t, dir, tools.GrepSearchParams{Pattern: "NEEDLE", FixedStrings: true, MaxMatchesPerFile: 1000, TotalMaxMatches: 1000})
	encoded, _ := json.Marshal(out)
	if len(encoded) > 20*1024 {
		t.Errorf("result JSON is %d bytes, want <= %d", len(encoded), 20*1024)
	}
	if !out.Truncated {
		t.Errorf("expected truncated=true")
	}
	if len(out.Matches) == 0 || len(out.Matches) >= 60 {
		t.Errorf("expected partial matches, got %d", len(out.Matches))
	}
	t.Logf("result bytes=%d matches=%d", len(encoded), len(out.Matches))

	// with context, still within limit
	out = grepLong(t, dir, tools.GrepSearchParams{Pattern: "NEEDLE", FixedStrings: true, MaxMatchesPerFile: 1000, TotalMaxMatches: 1000, Context: 2})
	encoded, _ = json.Marshal(out)
	if len(encoded) > 20*1024 || !out.Truncated {
		t.Errorf("context: bytes=%d truncated=%v", len(encoded), out.Truncated)
	}
}

func TestGrepSearch_UnreadableFileKeepsOthers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not enforced on Windows")
	}
	dir := t.TempDir()
	writeLongFile(t, dir, "a.txt", "NEEDLE a\n")
	writeLongFile(t, dir, "b.txt", "NEEDLE b\n")
	writeLongFile(t, dir, "c.txt", "NEEDLE c\n")
	if err := os.Chmod(filepath.Join(dir, "b.txt"), 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(filepath.Join(dir, "b.txt"), 0644)
	out := grepLong(t, dir, tools.GrepSearchParams{Pattern: "NEEDLE", FixedStrings: true})
	if len(out.Matches) != 2 {
		t.Fatalf("got %d matches, want 2: %+v", len(out.Matches), out)
	}
	if !out.Truncated {
		t.Errorf("expected truncated=true when a file cannot be read")
	}
}

func TestGrepSearch_CancelledStillErrors(t *testing.T) {
	dir := t.TempDir()
	writeLongFile(t, dir, "a.txt", "NEEDLE a\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw, _ := json.Marshal(tools.GrepSearchParams{Path: dir, Pattern: "NEEDLE", FixedStrings: true})
	_, err := tools.GrepSearchHandler(ctx, setupTestSession(dir), raw)
	var tspErr *api.TSPError
	if !errors.As(err, &tspErr) || tspErr.Code != api.ErrOperationCancelled {
		t.Errorf("expected cancelled error, got %v", err)
	}
}

func TestGrepSearch_ShortLinesUnchanged(t *testing.T) {
	dir := t.TempDir()
	writeLongFile(t, dir, "a.txt", "alpha\r\nbeta NEEDLE\r\ngamma")
	out := grepLong(t, dir, tools.GrepSearchParams{Pattern: "needle", Context: 1})
	if len(out.Matches) != 1 {
		t.Fatalf("got %d matches", len(out.Matches))
	}
	m := out.Matches[0]
	if m.Content != "beta NEEDLE" || m.LineNumber != 2 || strings.Join(m.Context, "|") != "alpha|beta NEEDLE|gamma" {
		t.Errorf("unexpected match %+v", m)
	}
	if out.Truncated {
		t.Errorf("truncated should be false")
	}
}

func TestGrepSearch_CrossChunkMatch(t *testing.T) {
	const chunk = 64 * 1024
	cases := []struct {
		name string
		p    tools.GrepSearchParams
		line string
	}{
		{"fixed", tools.GrepSearchParams{Pattern: "NEEDLE", FixedStrings: true, CaseSensitive: true}, strings.Repeat("x", chunk-3) + "NEEDLE" + strings.Repeat("y", 5000)},
		{"fixed fold", tools.GrepSearchParams{Pattern: "NeEdLe", FixedStrings: true}, strings.Repeat("x", chunk-2) + "nEeDlE" + strings.Repeat("y", 5000)},
		{"regex", tools.GrepSearchParams{Pattern: "nee.le"}, strings.Repeat("x", chunk-4) + "NEEDLE" + strings.Repeat("y", 5000)},
		{"regex end anchor", tools.GrepSearchParams{Pattern: "needle$", CaseSensitive: true}, strings.Repeat("x", chunk+100) + "needle"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		writeLongFile(t, dir, "a.txt", "before\n"+c.line+"\nafter\n")
		out := grepLong(t, dir, c.p)
		if len(out.Matches) != 1 || out.Matches[0].LineNumber != 2 {
			t.Errorf("%s: got %+v", c.name, out)
			continue
		}
		if out.Matches[0].Content != omittedMatch {
			t.Errorf("%s: content = %q", c.name, out.Matches[0].Content)
		}
	}
}

func TestGrepSearch_UTF8SplitAcrossChunkStillMatches(t *testing.T) {
	// 三字节汉字跨过 64 KB 块边界，仍应命中，并因超长而省略。
	const chunk = 64 * 1024
	line := strings.Repeat("a", chunk-1) + "中" + strings.Repeat("b", 100)
	dir := t.TempDir()
	writeLongFile(t, dir, "a.txt", line+"\n")
	out := grepLong(t, dir, tools.GrepSearchParams{Pattern: "中", FixedStrings: true})
	if len(out.Matches) != 1 || out.Matches[0].Content != omittedMatch {
		t.Fatalf("expected omitted match, got %+v", out)
	}
	out = grepLong(t, dir, tools.GrepSearchParams{Pattern: "中"})
	if len(out.Matches) != 1 || out.Matches[0].Content != omittedMatch {
		t.Fatalf("regex: expected omitted match, got %+v", out)
	}
}

func TestGrepSearch_CRLFAcrossChunk(t *testing.T) {
	const chunk = 64 * 1024
	// '\r' 正好是第一块的最后一个字节，'\n' 在下一块。行尾 '\r' 不应算作内容。
	line := strings.Repeat("a", chunk-1)
	dir := t.TempDir()
	writeLongFile(t, dir, "a.txt", line+"\r\nNEEDLE\r")
	out := grepLong(t, dir, tools.GrepSearchParams{Pattern: "\r", FixedStrings: true, CaseSensitive: true})
	if len(out.Matches) != 0 {
		t.Fatalf("trailing CR matched as content: %+v", out)
	}
	out = grepLong(t, dir, tools.GrepSearchParams{Pattern: "NEEDLE", FixedStrings: true})
	if len(out.Matches) != 1 || out.Matches[0].LineNumber != 2 {
		t.Fatalf("expected NEEDLE on line 2, got %+v", out)
	}
}

func TestGrepSearch_HugeLineDoesNotStayInResult(t *testing.T) {
	dir := t.TempDir()
	huge := strings.Repeat("z", 8*1024*1024) + "NEEDLE" + strings.Repeat("z", 8*1024*1024)
	writeLongFile(t, dir, "a.txt", "NEEDLE before\n"+huge+"\nctx\nNEEDLE after\n")
	out := grepLong(t, dir, tools.GrepSearchParams{Pattern: "NEEDLE", FixedStrings: true, Context: 1})
	if len(out.Matches) != 3 {
		t.Fatalf("got %d matches, want 3", len(out.Matches))
	}
	if out.Matches[1].Content != omittedMatch {
		t.Errorf("huge match content = %q", out.Matches[1].Content)
	}
	encoded, _ := json.Marshal(out)
	if strings.Contains(string(encoded), "zzzzzzzzzz") {
		t.Errorf("huge line text leaked into result")
	}
	if len(encoded) > 2048 {
		t.Errorf("result too large: %d", len(encoded))
	}
}

func TestGrepSearch_HugeLineMemoryBounded(t *testing.T) {
	dir := t.TempDir()
	huge := strings.Repeat("q", 32*1024*1024)
	writeLongFile(t, dir, "a.txt", "NEEDLE\n"+huge+"\n")
	session := setupTestSession(dir)
	raw, _ := json.Marshal(tools.GrepSearchParams{Path: dir, Pattern: "NEEDLE", FixedStrings: true, Context: 1})
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	res, err := tools.GrepSearchHandler(context.Background(), session, raw)
	if err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	out := res.(tools.GrepSearchResult)
	if len(out.Matches) != 1 || len(out.Matches[0].Context) != 2 || out.Matches[0].Context[1] != omittedContext {
		t.Fatalf("unexpected result %+v", out)
	}
	delta := after.TotalAlloc - before.TotalAlloc
	t.Logf("TotalAlloc delta = %d bytes", delta)
	if delta > 8*1024*1024 {
		t.Errorf("allocated %d bytes while scanning a 32 MB line; memory grows with line length", delta)
	}
}

func TestGrepSearch_HugeLineMemoryBoundedRegexAndFold(t *testing.T) {
	dir := t.TempDir()
	huge := strings.Repeat("Q", 16*1024*1024)
	writeLongFile(t, dir, "a.txt", huge+"needle"+"\n")
	session := setupTestSession(dir)
	for _, p := range []tools.GrepSearchParams{
		{Path: dir, Pattern: "needle", FixedStrings: true},
		{Path: dir, Pattern: "n[e]+dle"},
		{Path: dir, Pattern: "NEEDLE$", CaseSensitive: false},
	} {
		raw, _ := json.Marshal(p)
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		res, err := tools.GrepSearchHandler(context.Background(), session, raw)
		if err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		out := res.(tools.GrepSearchResult)
		if len(out.Matches) != 1 || out.Matches[0].Content != omittedMatch {
			t.Fatalf("pattern %q: unexpected %+v", p.Pattern, out)
		}
		delta := after.TotalAlloc - before.TotalAlloc
		t.Logf("pattern %q TotalAlloc delta = %d", p.Pattern, delta)
		if delta > 8*1024*1024 {
			t.Errorf("pattern %q allocated %d bytes", p.Pattern, delta)
		}
	}
}

// TestGrepSearch_ResultByteAccountingIsExact 钉住 20KB 上限的记账口径：
// 结果里每条 match 的 JSON 字节数逐条累加 == 最终返回 JSON 的实际字节数，
// 且装填是贪心的（再塞下一条就会超限）。
func TestGrepSearch_ResultByteAccountingIsExact(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	// 前 99 行垫底：命中行号都落在 100..159（3 位），保证「下一条 match」
	// 与已装入的最后一条 JSON 大小完全相同，边界断言不受位数变化影响。
	for i := 0; i < 99; i++ {
		b.WriteString("pad\n")
	}
	line := "NEEDLE " + strings.Repeat("y", 1500)
	for i := 0; i < 60; i++ {
		b.WriteString(line + "\n")
	}
	writeLongFile(t, dir, "a.txt", b.String())

	out := grepLong(t, dir, tools.GrepSearchParams{Pattern: "NEEDLE", FixedStrings: true, MaxMatchesPerFile: 1000, TotalMaxMatches: 1000})
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > 20*1024 {
		t.Errorf("result JSON is %d bytes, want <= %d", len(encoded), 20*1024)
	}
	if !out.Truncated || len(out.Matches) == 0 {
		t.Fatalf("want partial matches + truncated=true, got matches=%d truncated=%v", len(out.Matches), out.Truncated)
	}

	// 再加「下一条 match」就一定要超限；否则说明记账口径与实际 JSON 不一致
	// （比如漏了逗号 / 骨架，或者装箱没装到紧）。
	probe := out
	probe.Matches = append([]tools.MatchInfo{}, out.Matches...)
	next := probe.Matches[len(probe.Matches)-1]
	next.LineNumber++
	probe.Matches = append(probe.Matches, next)
	probeJSON, err := json.Marshal(probe)
	if err != nil {
		t.Fatal(err)
	}
	if len(probeJSON) <= 20*1024 {
		t.Errorf("adding one more match gives %d bytes (<= %d): byte accounting is not tight", len(probeJSON), 20*1024)
	}
	t.Logf("result bytes=%d matches=%d, +1 match=%d", len(encoded), len(out.Matches), len(probeJSON))
}

// TestGrepSearch_LongLineChargedByOmittedLength 钉住「大小按替换后的内容计」：
// 单行本身 >20KB 的命中，替换成 Omitted 占位符后只有几十字节，必须能返回，
// 不能因为替换前的行长被 20KB 上限丢掉。
func TestGrepSearch_LongLineChargedByOmittedLength(t *testing.T) {
	dir := t.TempDir()
	huge := strings.Repeat("z", 30000) + "NEEDLE"
	writeLongFile(t, dir, "a.txt", huge+"\n")

	out := grepLong(t, dir, tools.GrepSearchParams{Pattern: "NEEDLE", FixedStrings: true})
	if len(out.Matches) != 1 {
		t.Fatalf("got %d matches, want 1 (long line must be charged by its omitted placeholder, not its raw length)", len(out.Matches))
	}
	if out.Matches[0].Content != omittedMatch {
		t.Errorf("content = %q, want %q", out.Matches[0].Content, omittedMatch)
	}
	if out.Truncated {
		t.Errorf("truncated = true, want false: omitted placeholder is tiny")
	}
}
