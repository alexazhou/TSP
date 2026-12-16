package unit_test

// #604（#603 报告 O-1 / O-5）的回归用例：
//   O-1：read_file 的 end_line 必须是「实际写入 content 的末行」——600 行文件全量读只回 500 行时
//        应报 end_line=500（而不是 600）；从 start_line=10 读则 10..509。
//   O-5：write_file 的 100 KB 上限按「编码后落盘字节数」（encoded bytes）计：
//        utf-16le 102,400 个 ASCII 字符 = 204,800 字节 → too_large；51,200 字符 = 102,400 字节 → 可写；
//        gbk 下 40,000 个「中」= UTF-8 120,000 字节但 GBK 80,000 字节 → 可写。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gTSP/src/api"
)

func TestReadFile_EndLineIsLastLineReturned(t *testing.T) {
	dir := t.TempDir()
	session := setupTestSession(dir)

	var b strings.Builder
	for i := 1; i <= 600; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	path := filepath.Join(dir, "six600.txt")
	if err := os.WriteFile(path, []byte(b.String()), 0644); err != nil {
		t.Fatal(err)
	}

	lineCount := func(content string) int {
		return len(strings.Split(strings.TrimRight(content, "\n"), "\n"))
	}

	t.Run("full read capped at 500 lines reports end_line=500", func(t *testing.T) {
		res, err := callReadFile(t, session, path, "", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if res.TotalLines != 600 {
			t.Errorf("total_lines = %d, want 600", res.TotalLines)
		}
		if res.StartLine != 1 {
			t.Errorf("start_line = %d, want 1", res.StartLine)
		}
		if res.EndLine != 500 {
			t.Errorf("end_line = %d, want 500 (last line actually returned, not total_lines)", res.EndLine)
		}
		if n := lineCount(res.Content); n != 500 {
			t.Errorf("content has %d lines, want 500", n)
		}
		if !strings.Contains(res.Content, "│line 500") {
			t.Errorf("content does not end at line 500: %q", res.Content[len(res.Content)-40:])
		}
	})

	t.Run("start_line=10 capped at 500 returned lines reports end_line=509", func(t *testing.T) {
		res, err := callReadFile(t, session, path, "", 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		if res.StartLine != 10 {
			t.Errorf("start_line = %d, want 10", res.StartLine)
		}
		if res.EndLine != 509 {
			t.Errorf("end_line = %d, want 509", res.EndLine)
		}
		if n := lineCount(res.Content); n != 500 {
			t.Errorf("content has %d lines, want 500", n)
		}
		if !strings.Contains(res.Content, "│line 10") || !strings.Contains(res.Content, "│line 509") {
			t.Errorf("content range mismatch: %q", res.Content[:60])
		}
	})

	t.Run("explicit end_line within file still reported as-is", func(t *testing.T) {
		res, err := callReadFile(t, session, path, "", 2, 3)
		if err != nil {
			t.Fatal(err)
		}
		if res.EndLine != 3 {
			t.Errorf("end_line = %d, want 3", res.EndLine)
		}
		if res.TotalLines != 600 {
			t.Errorf("total_lines = %d, want 600", res.TotalLines)
		}
	})

	t.Run("read to EOF within the cap reports the EOF line", func(t *testing.T) {
		res, err := callReadFile(t, session, path, "", 550, 0)
		if err != nil {
			t.Fatal(err)
		}
		if res.EndLine != 600 {
			t.Errorf("end_line = %d, want 600", res.EndLine)
		}
		if n := lineCount(res.Content); n != 51 {
			t.Errorf("content has %d lines, want 51", n)
		}
	})
}

func TestWriteFile_SizeLimitMeasuredOnEncodedBytes(t *testing.T) {
	dir := t.TempDir()
	session := setupTestSession(dir)

	t.Run("utf-16le 102,400 ASCII chars = 204,800 bytes → too_large, no file", func(t *testing.T) {
		target := filepath.Join(dir, "utf16-big.txt")
		_, err := callWriteFile(t, session, target, strings.Repeat("a", 102400), "utf-16le")
		assertTSPErrorCode(t, err, api.ErrTooLarge)
		if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
			t.Errorf("oversized write must not create the file, stat err=%v", statErr)
		}
	})

	t.Run("utf-16le 51,200 ASCII chars = 102,400 encoded bytes fits", func(t *testing.T) {
		target := filepath.Join(dir, "utf16-max.txt")
		res, err := callWriteFile(t, session, target, strings.Repeat("a", 51200), "utf-16le")
		if err != nil {
			t.Fatalf("51200 utf-16le chars should fit: %v", err)
		}
		if res.Written != 102400 {
			t.Errorf("written = %d, want 102400", res.Written)
		}
		fi, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Size() != 102400 {
			t.Errorf("on-disk size = %d, want 102400", fi.Size())
		}
	})

	t.Run("utf-16le 51,201 ASCII chars = 102,402 bytes → too_large", func(t *testing.T) {
		target := filepath.Join(dir, "utf16-over.txt")
		_, err := callWriteFile(t, session, target, strings.Repeat("a", 51201), "utf-16le")
		assertTSPErrorCode(t, err, api.ErrTooLarge)
		if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
			t.Errorf("oversized write must not create the file, stat err=%v", statErr)
		}
	})

	t.Run("utf-8 boundary unchanged: 102,400 fits, 102,401 → too_large", func(t *testing.T) {
		okTarget := filepath.Join(dir, "utf8-max.txt")
		res, err := callWriteFile(t, session, okTarget, strings.Repeat("a", 102400), "")
		if err != nil {
			t.Fatalf("102400 utf-8 bytes should fit: %v", err)
		}
		if res.Written != 102400 {
			t.Errorf("written = %d, want 102400", res.Written)
		}
		overTarget := filepath.Join(dir, "utf8-over.txt")
		_, err = callWriteFile(t, session, overTarget, strings.Repeat("a", 102401), "")
		assertTSPErrorCode(t, err, api.ErrTooLarge)
		if _, statErr := os.Stat(overTarget); !os.IsNotExist(statErr) {
			t.Errorf("oversized write must not create the file, stat err=%v", statErr)
		}
	})

	t.Run("gbk 40,000 CJK chars: 120,000 UTF-8 bytes input, 80,000 GBK bytes on disk → fits", func(t *testing.T) {
		content := strings.Repeat("中", 40000)
		if len(content) <= 102400 {
			t.Fatalf("test case invalid: UTF-8 byte length %d should exceed 102400", len(content))
		}
		target := filepath.Join(dir, "gbk-ok.txt")
		res, err := callWriteFile(t, session, target, content, "gbk")
		if err != nil {
			t.Fatalf("80000 encoded gbk bytes should fit: %v", err)
		}
		if res.Written != 80000 {
			t.Errorf("written = %d, want 80000", res.Written)
		}
		fi, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Size() != 80000 {
			t.Errorf("on-disk size = %d, want 80000", fi.Size())
		}
	})

	t.Run("gbk 60,000 CJK chars = 120,000 GBK bytes → too_large", func(t *testing.T) {
		target := filepath.Join(dir, "gbk-over.txt")
		_, err := callWriteFile(t, session, target, strings.Repeat("中", 60000), "gbk")
		assertTSPErrorCode(t, err, api.ErrTooLarge)
		if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
			t.Errorf("oversized write must not create the file, stat err=%v", statErr)
		}
	})
}
