package unit_test

import (
	"context"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"gTSP/src/api"
	"gTSP/src/tools"
)

func assertTSPErrorCode(t *testing.T, err error, wantCode api.ErrorCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error with code %q, got nil", wantCode)
	}
	var tspErr *api.TSPError
	if !errors.As(err, &tspErr) {
		t.Fatalf("expected *api.TSPError with code %q, got %T: %v", wantCode, err, err)
	}
	if tspErr.Code != wantCode {
		t.Fatalf("expected error code %q, got %q (message: %s)", wantCode, tspErr.Code, tspErr.Message)
	}
}

func callWriteFile(t *testing.T, session api.Session, path, content, enc string) (tools.WriteFileResult, error) {
	t.Helper()
	payload := map[string]interface{}{
		"file_path": filepath.ToSlash(path),
		"content":   content,
	}
	if enc != "" {
		payload["encoding"] = enc
	}
	raw, _ := json.Marshal(payload)
	res, err := tools.WriteFileHandler(context.Background(), session, raw)
	if err != nil {
		return tools.WriteFileResult{}, err
	}
	return res.(tools.WriteFileResult), nil
}

func callReadFile(t *testing.T, session api.Session, path, enc string, startLine, endLine int) (tools.ReadFileResult, error) {
	t.Helper()
	payload := map[string]interface{}{
		"file_path": filepath.ToSlash(path),
	}
	if enc != "" {
		payload["encoding"] = enc
	}
	if startLine > 0 {
		payload["start_line"] = startLine
	}
	if endLine > 0 {
		payload["end_line"] = endLine
	}
	raw, _ := json.Marshal(payload)
	res, err := tools.ReadFileHandler(context.Background(), session, raw)
	if err != nil {
		return tools.ReadFileResult{}, err
	}
	return res.(tools.ReadFileResult), nil
}

func callEditFile(t *testing.T, session api.Session, path, oldStr, newStr, enc string) (tools.EditResult, error) {
	t.Helper()
	payload := map[string]interface{}{
		"file_path":  filepath.ToSlash(path),
		"old_string": oldStr,
		"new_string": newStr,
	}
	if enc != "" {
		payload["encoding"] = enc
	}
	raw, _ := json.Marshal(payload)
	res, err := tools.EditHandler(context.Background(), session, raw)
	if err != nil {
		return tools.EditResult{}, err
	}
	return res.(tools.EditResult), nil
}

func TestEncoding_WhitelistRoundTrip(t *testing.T) {
	session := setupTestSession(t.TempDir())

	cases := []struct {
		name        string
		encoding    string
		wantEcho    string
		text        string
		expectedRaw []byte // optional exact raw bytes check
	}{
		{
			name:     "utf-8",
			encoding: "utf-8",
			wantEcho: "utf-8",
			text:     "Hello 世界 🌍\nLine 2",
		},
		{
			name:     "utf8 alias",
			encoding: "utf8",
			wantEcho: "utf-8",
			text:     "Hello 世界",
		},
		{
			name:     "utf-16le",
			encoding: "utf-16le",
			wantEcho: "utf-16le",
			text:     "Hello 世界",
		},
		{
			name:     "utf-16be",
			encoding: "utf-16be",
			wantEcho: "utf-16be",
			text:     "Hello 世界",
		},
		{
			name:        "gbk",
			encoding:    "gbk",
			wantEcho:    "gbk",
			text:        "你好，世界！",
			expectedRaw: []byte{0xC4, 0xE3, 0xBA, 0xC3, 0xA3, 0xAC, 0xCA, 0xC0, 0xBD, 0xE7, 0xA3, 0xA1},
		},
		{
			name:     "gb2312 alias",
			encoding: "gb2312",
			wantEcho: "gbk",
			text:     "中文测试",
		},
		{
			name:     "gb18030",
			encoding: "gb18030",
			wantEcho: "gb18030",
			text:     "你好𠮷世界", // includes SMP char U+20BB7
		},
		{
			name:        "windows-1252",
			encoding:    "windows-1252",
			wantEcho:    "windows-1252",
			text:        "Café €100",
			expectedRaw: []byte{'C', 'a', 'f', 0xE9, ' ', 0x80, '1', '0', '0'},
		},
		{
			name:     "cp1252 alias",
			encoding: "cp1252",
			wantEcho: "windows-1252",
			text:     "€—™",
		},
		{
			name:        "iso-8859-1",
			encoding:    "iso-8859-1",
			wantEcho:    "iso-8859-1",
			text:        "Café naïve",
			expectedRaw: []byte{'C', 'a', 'f', 0xE9, ' ', 'n', 'a', 0xEF, 'v', 'e'},
		},
		{
			name:     "latin1 alias",
			encoding: "latin1",
			wantEcho: "iso-8859-1",
			text:     "résumé",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "sample.txt")

			wRes, err := callWriteFile(t, session, path, tc.text, tc.encoding)
			if err != nil {
				t.Fatalf("write_file failed: %v", err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read raw file: %v", err)
			}
			if wRes.Written != int64(len(raw)) {
				t.Errorf("written=%d, want %d (actual encoded bytes)", wRes.Written, len(raw))
			}
			if tc.expectedRaw != nil && !bytes.Equal(raw, tc.expectedRaw) {
				t.Errorf("raw bytes mismatch:\ngot  %x\nwant %x", raw, tc.expectedRaw)
			}

			rRes, err := callReadFile(t, session, path, tc.encoding, 0, 0)
			if err != nil {
				t.Fatalf("read_file failed: %v", err)
			}
			if rRes.Encoding != tc.wantEcho {
				t.Errorf("encoding echo=%q, want %q", rRes.Encoding, tc.wantEcho)
			}
			if !strings.Contains(rRes.Content, strings.Split(tc.text, "\n")[0]) {
				t.Errorf("read content %q missing expected text", rRes.Content)
			}
		})
	}
}

func TestEncoding_InvalidBytesRejected(t *testing.T) {
	session := setupTestSession(t.TempDir())

	cases := []struct {
		name     string
		encoding string
		raw      []byte
	}{
		{
			name:     "gbk invalid 0xFF",
			encoding: "gbk",
			raw:      []byte{0xC4, 0xE3, 0xFF, 0xBA, 0xC3},
		},
		{
			name:     "utf-16le unpaired high surrogate",
			encoding: "utf-16le",
			raw:      []byte{0x00, 0xD8, 0x41, 0x00},
		},
		{
			name:     "utf-16be odd byte length",
			encoding: "utf-16be",
			raw:      []byte{0x00, 0x41, 0x00},
		},
		{
			name:     "windows-1252 undefined 0x81",
			encoding: "windows-1252",
			raw:      []byte{'A', 0x81, 'B'},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bad.txt")
			if err := os.WriteFile(path, tc.raw, 0644); err != nil {
				t.Fatal(err)
			}

			_, err := callReadFile(t, session, path, tc.encoding, 0, 0)
			assertTSPErrorCode(t, err, api.ErrUnsupportedFormat)

			_, err = callEditFile(t, session, path, "A", "Z", tc.encoding)
			assertTSPErrorCode(t, err, api.ErrUnsupportedFormat)

			// Verify file was not modified
			after, _ := os.ReadFile(path)
			if !bytes.Equal(after, tc.raw) {
				t.Fatalf("file was modified on failed edit")
			}
		})
	}
}

func TestEncoding_UnknownAndUnencodable(t *testing.T) {
	session := setupTestSession(t.TempDir())

	t.Run("unknown encoding and bare utf-16", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "test.txt")
		_ = os.WriteFile(path, []byte("hello"), 0644)

		for _, badEnc := range []string{"utf-16", "shift_jis", "ascii", "bogus", "---", "___", "   "} {
			_, err := callReadFile(t, session, path, badEnc, 0, 0)
			assertTSPErrorCode(t, err, api.ErrInvalidParams)

			_, err = callWriteFile(t, session, path, "hello", badEnc)
			assertTSPErrorCode(t, err, api.ErrInvalidParams)

			_, err = callEditFile(t, session, path, "hello", "world", badEnc)
			assertTSPErrorCode(t, err, api.ErrInvalidParams)
		}
	})

	t.Run("unencodable character names rune and codepoint", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "gbk.txt")
		// Write valid GBK first
		if _, err := callWriteFile(t, session, path, "你好", "gbk"); err != nil {
			t.Fatal(err)
		}

		// Try writing emoji via write_file
		_, err := callWriteFile(t, session, path, "你好🚀", "gbk")
		assertTSPErrorCode(t, err, api.ErrInvalidParams)
		if !strings.Contains(err.Error(), "U+1F680") || !strings.Contains(err.Error(), "gbk") {
			t.Errorf("error should name offending char U+1F680 and encoding gbk, got: %v", err)
		}

		// Try editing with Euro sign in iso-8859-1
		isoPath := filepath.Join(t.TempDir(), "iso.txt")
		if _, err := callWriteFile(t, session, isoPath, "price: 10", "iso-8859-1"); err != nil {
			t.Fatal(err)
		}
		_, err = callEditFile(t, session, isoPath, "10", "€10", "iso-8859-1")
		assertTSPErrorCode(t, err, api.ErrInvalidParams)
		if !strings.Contains(err.Error(), "U+20AC") || !strings.Contains(err.Error(), "iso-8859-1") {
			t.Errorf("error should name U+20AC and iso-8859-1, got: %v", err)
		}
	})
}

func TestEncoding_BOMAndCRLFPreserved(t *testing.T) {
	session := setupTestSession(t.TempDir())

	t.Run("utf-16le BOM preserved on edit", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "bom.txt")
		// UTF-16LE BOM (FF FE) + "hello\r\nworld"
		raw := []byte{
			0xFF, 0xFE,
			'h', 0, 'e', 0, 'l', 0, 'l', 0, 'o', 0, '\r', 0, '\n', 0,
			'w', 0, 'o', 0, 'r', 0, 'l', 0, 'd', 0,
		}
		if err := os.WriteFile(path, raw, 0644); err != nil {
			t.Fatal(err)
		}

		if _, err := callEditFile(t, session, path, "world", "TSP", "utf-16le"); err != nil {
			t.Fatalf("edit failed: %v", err)
		}

		after, _ := os.ReadFile(path)
		want := []byte{
			0xFF, 0xFE,
			'h', 0, 'e', 0, 'l', 0, 'l', 0, 'o', 0, '\r', 0, '\n', 0,
			'T', 0, 'S', 0, 'P', 0,
		}
		if !bytes.Equal(after, want) {
			t.Errorf("BOM or CRLF not preserved:\ngot  %x\nwant %x", after, want)
		}
	})

	t.Run("CRLF preserved and missing CRLF hint", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "crlf.txt")
		raw := []byte("alpha\r\nbeta\r\ngamma\r\n")
		if err := os.WriteFile(path, raw, 0644); err != nil {
			t.Fatal(err)
		}

		// LF-only match across lines fails with CRLF hint
		_, err := callEditFile(t, session, path, "alpha\nbeta", "alpha\nBETA", "")
		if err == nil || !strings.Contains(err.Error(), "CRLF") {
			t.Errorf("expected CRLF hint when LF match fails, got: %v", err)
		}

		// Exact CRLF match succeeds and preserves CRLF
		if _, err := callEditFile(t, session, path, "alpha\r\nbeta", "alpha\r\nBETA", ""); err != nil {
			t.Fatalf("edit with CRLF failed: %v", err)
		}
		after, _ := os.ReadFile(path)
		if string(after) != "alpha\r\nBETA\r\ngamma\r\n" {
			t.Errorf("unexpected file content: %q", string(after))
		}
	})
}

func TestEncoding_DefaultUTF8AndBinaryBoundaries(t *testing.T) {
	session := setupTestSession(t.TempDir())

	t.Run("invalid UTF-8 after 512 bytes fails loudly", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "late_bad.txt")
		data := append(bytes.Repeat([]byte("a"), 600), 0xFF, 0xFE, 'b')
		if err := os.WriteFile(path, data, 0644); err != nil {
			t.Fatal(err)
		}

		res, err := callReadFile(t, session, path, "", 0, 0)
		assertTSPErrorCode(t, err, api.ErrUnsupportedFormat)
		if res.Content != "" {
			t.Errorf("expected zero content on error, got %q", res.Content)
		}

		_, err = callEditFile(t, session, path, "a", "b", "")
		assertTSPErrorCode(t, err, api.ErrUnsupportedFormat)
	})

	t.Run("NUL before 512B triggers binary, NUL after 512B still readable", func(t *testing.T) {
		earlyNul := filepath.Join(t.TempDir(), "early_nul.txt")
		_ = os.WriteFile(earlyNul, append([]byte("hello"), 0x00), 0644)
		_, err := callReadFile(t, session, earlyNul, "", 0, 0)
		assertTSPErrorCode(t, err, api.ErrUnsupportedFormat)
		if !strings.Contains(err.Error(), "binary") {
			t.Errorf("expected binary error message, got: %v", err)
		}

		lateNul := filepath.Join(t.TempDir(), "late_nul.txt")
		data := append(bytes.Repeat([]byte("a"), 600), 0x00, 'b')
		_ = os.WriteFile(lateNul, data, 0644)
		res, err := callReadFile(t, session, lateNul, "", 0, 0)
		if err != nil {
			t.Fatalf("NUL after 512B is valid UTF-8 and should succeed, got: %v", err)
		}
		if res.Encoding != "utf-8" {
			t.Errorf("expected encoding=utf-8, got %q", res.Encoding)
		}
	})

	t.Run("GBK file without encoding gives encoding hint instead of binary error", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "gbk_doc.txt")
		// >20 Chinese characters so first 512B has >10 invalid UTF-8 bytes
		if _, err := callWriteFile(t, session, path, strings.Repeat("这是一段标准的中文GBK测试文本。", 5), "gbk"); err != nil {
			t.Fatal(err)
		}
		_, err := callReadFile(t, session, path, "", 0, 0)
		assertTSPErrorCode(t, err, api.ErrUnsupportedFormat)
		if !strings.Contains(err.Error(), "specify 'encoding'") {
			t.Errorf("expected encoding hint for GBK file, got: %v", err)
		}
		if strings.Contains(err.Error(), "binary") {
			t.Errorf("GBK text file should not be misclassified as binary, got: %v", err)
		}
	})

	t.Run("explicit utf-8 and utf8 match omitted behavior", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ok.txt")
		_ = os.WriteFile(path, []byte("hello\nworld\n"), 0644)

		rOmit, err := callReadFile(t, session, path, "", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		rUTF8, err := callReadFile(t, session, path, "utf-8", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		rAlias, err := callReadFile(t, session, path, "utf8", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if rOmit.Encoding != "utf-8" || rUTF8 != rOmit || rAlias != rOmit {
			t.Errorf("mismatch among omitted/utf-8/utf8: %+v vs %+v vs %+v", rOmit, rUTF8, rAlias)
		}
	})
}

func TestEncoding_TruncationRuneBoundaryAndLongLines(t *testing.T) {
	session := setupTestSession(t.TempDir())

	t.Run("25KB truncation aligns to UTF-8 rune boundary", func(t *testing.T) {
		// Create lines of 3-byte Chinese chars so the 1024-byte cap lands mid-rune.
		// Line 1..15: "   1│" (7 bytes) + 20 * 3 bytes ("中" = 60 bytes) + "\n" = 68 bytes.
		// 15 lines = 1020 bytes -> 4 bytes left for line 16 -> prefix "  16│" (7 bytes) won't fit!
		// Also test when prefix fits but cut lands mid-rune:
		// 10 lines * 95 bytes ("   1│" 7B + 29*"中" 87B + "\n" 1B = 95B) = 950B.
		// Line 11: room = 1024 - 950 - 1 = 73B. prefix "  11│" = 7B. avail = 66B = 22 * 3B.
		// Use 1-byte 'x' to shift offset by 1 so avail % 3 != 0!
		path := filepath.Join(t.TempDir(), "cjk_26kb.txt")
		var buf bytes.Buffer
		buf.WriteString("x\n") // line 1: "   1│x\n" = 9 bytes
		for i := 2; i <= 500; i++ {
			buf.WriteString(strings.Repeat("中", 25))
			buf.WriteByte('\n')
		}
		if buf.Len() <= 25*1024 {
			t.Fatalf("fixture too small: %d", buf.Len())
		}
		if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}

		res, err := callReadFile(t, session, path, "", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Truncated {
			t.Fatal("expected truncated=true")
		}
		if !utf8.ValidString(res.Content) {
			t.Fatalf("truncated content is not valid UTF-8")
		}
	})

	t.Run("25KB truncation when remaining space cannot fit first rune", func(t *testing.T) {
		// Construct content where line N leaves room for prefix + 1 or 2 bytes,
		// while line N+1 starts with a 3-byte rune "中".
		// Line 1..9: prefix is 7 bytes ("   1│"). Wait: '│' is U+2502 = 3 bytes!
		// So "   1│" is 4 spaces/digits + 3 bytes = 7 bytes.
		// Let's compute exact byte lengths:
		// Target buffer before last line: e.g. 1015 bytes.
		// Line 1: 7 + 1007 + 1 = 1015 bytes!
		// Wait: on line 2, room = 1024 - 1015 - 1 = 8 bytes.
		// prefix "   2│" = 7 bytes. avail = 8 - 7 = 1 byte!
		// Line 2 starts with "中" (3 bytes), so cut == 0 -> line 2 must NOT be written, EndLine must be 1!
		path := filepath.Join(t.TempDir(), "exact_cut_zero.txt")
		var buf bytes.Buffer
		buf.WriteString(strings.Repeat("a", 1007))
		buf.WriteByte('\n')
		buf.WriteString("中")
		buf.WriteByte('\n')
		buf.WriteString(strings.Repeat("b\n", 13000)) // push > 25KB
		if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}

		res, err := callReadFile(t, session, path, "", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Truncated {
			t.Fatal("expected truncated=true")
		}
		if res.EndLine != 1 {
			t.Errorf("expected EndLine=1 when line 2 cannot fit first rune, got %d", res.EndLine)
		}
		if strings.Contains(res.Content, "   2│") {
			t.Errorf("empty line 2 prefix should not be written when first rune does not fit")
		}
	})

	t.Run("single line >2000 runes truncated and >64KB line succeeds", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "long_line.txt")
		// 100KB single line with multibyte chars (> 64KB bufio.Scanner limit and > 2000 runes)
		line := strings.Repeat("汉", 2500) + strings.Repeat("a", 100*1024)
		if err := os.WriteFile(path, []byte(line), 0644); err != nil {
			t.Fatal(err)
		}

		// Use start_line=1 to bypass 25KB full-read truncation and hit single-line 2000-rune cap
		res, err := callReadFile(t, session, path, "", 1, 1)
		if err != nil {
			t.Fatalf("100KB single line should not fail: %v", err)
		}
		if !res.Truncated {
			t.Errorf("expected Truncated=true for >2000 rune line")
		}
		if !strings.Contains(res.Content, "... [line truncated: first 2000 of ") {
			t.Errorf("expected single-line truncation notice, got tail: %q", res.Content[len(res.Content)-120:])
		}
		if strings.Contains(res.Content, "file truncated:") {
			t.Errorf("should not include file-level truncation notice on single-line cap")
		}
		if !utf8.ValidString(res.Content) {
			t.Errorf("truncated line content is not valid UTF-8")
		}
	})
}

func TestEncoding_16MBSizeCapAndGBKEditPreserve(t *testing.T) {
	session := setupTestSession(t.TempDir())

	t.Run("over 16MB returns resource/too_large", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "huge.txt")
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(16*1024*1024 + 1); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Close()

		_, err = callReadFile(t, session, path, "", 0, 0)
		assertTSPErrorCode(t, err, api.ErrTooLarge)

		_, err = callEditFile(t, session, path, "a", "b", "")
		assertTSPErrorCode(t, err, api.ErrTooLarge)
	})

	t.Run("GBK edit preserves untouched bytes", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "gbk_edit.txt")
		if _, err := callWriteFile(t, session, path, "第一行：你好\n第二行：世界\n第三行：再见\n", "gbk"); err != nil {
			t.Fatal(err)
		}
		before, _ := os.ReadFile(path)

		if _, err := callEditFile(t, session, path, "第二行：世界", "第二行：中国", "gbk"); err != nil {
			t.Fatalf("GBK edit failed: %v", err)
		}
		after, _ := os.ReadFile(path)

		// Untouched prefix ("第一行：你好\n") and suffix ("\n第三行：再见\n") must be byte-identical
		prefixLen := bytes.Index(before, []byte("\n")) + 1
		suffixStartBefore := bytes.LastIndex(before[:len(before)-1], []byte("\n"))
		suffixStartAfter := bytes.LastIndex(after[:len(after)-1], []byte("\n"))
		if !bytes.Equal(before[:prefixLen], after[:prefixLen]) {
			t.Errorf("untouched prefix bytes changed")
		}
		if !bytes.Equal(before[suffixStartBefore:], after[suffixStartAfter:]) {
			t.Errorf("untouched suffix bytes changed")
		}

		rRes, err := callReadFile(t, session, path, "gbk", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(rRes.Content, "第二行：中国") {
			t.Errorf("expected edited GBK text, got: %q", rRes.Content)
		}
	})
}

func TestEncoding_NormalizationNullAndEmptyFile(t *testing.T) {
	session := setupTestSession(t.TempDir())

	t.Run("normalization variants", func(t *testing.T) {
		variants := []struct {
			input string
			want  string
		}{
			{"UTF_8", "utf-8"},
			{"UTF 8", "utf-8"},
			{"GB_2312", "gbk"},
			{"Windows 1252", "windows-1252"},
			{"ISO_8859_1", "iso-8859-1"},
			{"UTF_16_LE", "utf-16le"},
			{"UTF 16 BE", "utf-16be"},
		}
		for _, tc := range variants {
			path := filepath.Join(t.TempDir(), "norm.txt")
			if _, err := callWriteFile(t, session, path, "abc", tc.input); err != nil {
				t.Fatalf("write %q failed: %v", tc.input, err)
			}
			rRes, err := callReadFile(t, session, path, tc.input, 0, 0)
			if err != nil {
				t.Fatalf("read %q failed: %v", tc.input, err)
			}
			if rRes.Encoding != tc.want {
				t.Errorf("input %q: got encoding %q, want %q", tc.input, rRes.Encoding, tc.want)
			}
		}
	})

	t.Run("explicit null encoding defaults to utf-8", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "null_enc.txt")
		wRaw, _ := json.Marshal(map[string]interface{}{
			"file_path": filepath.ToSlash(path),
			"content":   "hello null\n",
			"encoding":  nil,
		})
		if _, err := tools.WriteFileHandler(context.Background(), session, wRaw); err != nil {
			t.Fatalf("write with null encoding failed: %v", err)
		}
		rRaw, _ := json.Marshal(map[string]interface{}{
			"file_path": filepath.ToSlash(path),
			"encoding":  nil,
		})
		res, err := tools.ReadFileHandler(context.Background(), session, rRaw)
		if err != nil {
			t.Fatalf("read with null encoding failed: %v", err)
		}
		if rRes := res.(tools.ReadFileResult); rRes.Encoding != "utf-8" {
			t.Errorf("expected utf-8, got %q", rRes.Encoding)
		}
		eRaw, _ := json.Marshal(map[string]interface{}{
			"file_path":  filepath.ToSlash(path),
			"old_string": "hello",
			"new_string": "hi",
			"encoding":   nil,
		})
		if _, err := tools.EditHandler(context.Background(), session, eRaw); err != nil {
			t.Fatalf("edit with null encoding failed: %v", err)
		}
	})

	t.Run("zero-byte empty files", func(t *testing.T) {
		for _, enc := range []string{"utf-8", "gbk", "utf-16le"} {
			path := filepath.Join(t.TempDir(), "empty.txt")
			if err := os.WriteFile(path, nil, 0644); err != nil {
				t.Fatal(err)
			}
			res, err := callReadFile(t, session, path, enc, 0, 0)
			if err != nil {
				t.Fatalf("empty file read (%s) failed: %v", enc, err)
			}
			if res.TotalLines != 0 || res.EndLine != 0 || res.Truncated || res.Encoding != enc {
				t.Errorf("empty file (%s): unexpected result %+v", enc, res)
			}
		}
	})
}

func TestEncoding_BOMBigEndianAndLegitimateFFFD(t *testing.T) {
	session := setupTestSession(t.TempDir())

	t.Run("utf-16be BOM preserved on edit", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "bom_be.txt")
		raw := []byte{
			0xFE, 0xFF,
			0, 'h', 0, 'i', 0, '\n',
			0, 'o', 0, 'l', 0, 'd',
		}
		if err := os.WriteFile(path, raw, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := callEditFile(t, session, path, "old", "new", "utf-16be"); err != nil {
			t.Fatalf("edit utf-16be failed: %v", err)
		}
		after, _ := os.ReadFile(path)
		want := []byte{
			0xFE, 0xFF,
			0, 'h', 0, 'i', 0, '\n',
			0, 'n', 0, 'e', 0, 'w',
		}
		if !bytes.Equal(after, want) {
			t.Errorf("utf-16be BOM not preserved:\ngot  %x\nwant %x", after, want)
		}
	})

	t.Run("legitimate U+FFFD round-trips in utf-8 and utf-16le", func(t *testing.T) {
		for _, enc := range []string{"utf-8", "utf-16le"} {
			path := filepath.Join(t.TempDir(), "fffd.txt")
			if _, err := callWriteFile(t, session, path, "ok \uFFFD end\n", enc); err != nil {
				t.Fatalf("write (%s) failed: %v", enc, err)
			}
			res, err := callReadFile(t, session, path, enc, 0, 0)
			if err != nil {
				t.Fatalf("read (%s) failed: %v", enc, err)
			}
			if !strings.Contains(res.Content, "\uFFFD") {
				t.Errorf("expected U+FFFD in content (%s), got %q", enc, res.Content)
			}
		}
	})
}

func TestEncoding_WriteFileUTF16Expansion(t *testing.T) {
	session := setupTestSession(t.TempDir())

	// #604 O-5：100 KB（102,400 字节）上限按「编码后落盘字节数」计（spec/tools/write_file.md）。
	// utf-16le 对 ASCII 翻倍，所以 60 KB ASCII 输入 → 120 KB 落盘会被拒；
	// 51,200 字符 = 102,400 字节仍可写。
	t.Run("60KB ASCII expands to 120KB on disk → too_large", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "utf16_big.txt")
		content := strings.Repeat("a", 60*1024)
		_, err := callWriteFile(t, session, path, content, "utf-16le")
		assertTSPErrorCode(t, err, api.ErrTooLarge)
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Errorf("oversized write must not create the file, stat err=%v", statErr)
		}
	})

	t.Run("51,200 ASCII chars = 102,400 encoded bytes fits", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "utf16_max.txt")
		wRes, err := callWriteFile(t, session, path, strings.Repeat("a", 51200), "utf-16le")
		if err != nil {
			t.Fatalf("write_file utf-16le at the 100 KB encoded boundary should succeed: %v", err)
		}
		if wRes.Written != 102400 {
			t.Errorf("Written=%d, want %d", wRes.Written, 102400)
		}
	})
}

func TestEncoding_LineTruncationBoundaries(t *testing.T) {
	session := setupTestSession(t.TempDir())

	t.Run("multibyte >2000 bytes but <=2000 runes is not truncated", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "cjk_1000.txt")
		// 1000 Chinese chars = 3000 bytes (> 2000 bytes), but only 1000 runes (<= 2000).
		if err := os.WriteFile(path, []byte(strings.Repeat("中", 1000)), 0644); err != nil {
			t.Fatal(err)
		}
		res, err := callReadFile(t, session, path, "", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if res.Truncated {
			t.Errorf("1000 runes should not be truncated even though byte len > 2000")
		}
	})

	t.Run("exactly 2000 runes vs 2001 runes", func(t *testing.T) {
		p2000 := filepath.Join(t.TempDir(), "r2000.txt")
		_ = os.WriteFile(p2000, []byte(strings.Repeat("a", 2000)), 0644)
		r2000, err := callReadFile(t, session, p2000, "", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if r2000.Truncated {
			t.Errorf("exactly 2000 runes should not be truncated")
		}

		p2001 := filepath.Join(t.TempDir(), "r2001.txt")
		_ = os.WriteFile(p2001, []byte(strings.Repeat("a", 2001)), 0644)
		r2001, err := callReadFile(t, session, p2001, "", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if !r2001.Truncated || !strings.Contains(r2001.Content, "first 2000 of 2001 chars shown") {
			t.Errorf("2001 runes should be truncated with notice, got truncated=%v content=%q", r2001.Truncated, r2001.Content)
		}
	})

	t.Run("<=25KB full read triggers single-line truncation without file-level notice", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "small_long_line.txt")
		_ = os.WriteFile(path, []byte(strings.Repeat("x", 2500)+"\nshort\n"), 0644)

		res, err := callReadFile(t, session, path, "", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Truncated {
			t.Errorf("expected Truncated=true")
		}
		if !strings.Contains(res.Content, "first 2000 of 2500 chars shown") {
			t.Errorf("expected single-line truncation notice, got: %q", res.Content)
		}
		if strings.Contains(res.Content, "file truncated:") {
			t.Errorf("should not emit file-level truncation notice for <=25KB file")
		}
		if !strings.Contains(res.Content, "   2│short\n") {
			t.Errorf("line 2 should still be returned intact")
		}
	})

	t.Run(">25KB full read prioritizes 1KB file truncation over single-line notice", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "big_long_line.txt")
		_ = os.WriteFile(path, []byte(strings.Repeat("y", 30*1024)), 0644)

		res, err := callReadFile(t, session, path, "", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Truncated {
			t.Errorf("expected Truncated=true")
		}
		if !strings.Contains(res.Content, "file truncated:") {
			t.Errorf("expected file-level truncation notice")
		}
		if strings.Contains(res.Content, "line truncated:") {
			t.Errorf("should not emit single-line truncation notice on >25KB full read")
		}
	})

	t.Run("25KB truncation when buffer hits exact capBytes-1 (room <= 0)", func(t *testing.T) {
		// Line 1: "   1│" (7B) + 1015*'a' + "\n" (1B) = 1023B -> room = 1024 - 1023 - 1 = 0!
		path := filepath.Join(t.TempDir(), "exact_room_zero.txt")
		var buf bytes.Buffer
		buf.WriteString(strings.Repeat("a", 1015))
		buf.WriteByte('\n')
		buf.WriteString(strings.Repeat("b\n", 13000))
		_ = os.WriteFile(path, buf.Bytes(), 0644)

		res, err := callReadFile(t, session, path, "", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Truncated || res.EndLine != 1 {
			t.Errorf("expected Truncated=true and EndLine=1, got truncated=%v endLine=%d", res.Truncated, res.EndLine)
		}
	})
}

func TestEncoding_DispatcherSchemaAndErrors(t *testing.T) {
	h := newErrorCodeHarness(t)
	dir := t.TempDir()
	gbkPath := filepath.ToSlash(filepath.Join(dir, "sample.txt"))

	// 1. write_file with encoding=gbk through Dispatcher (JSON schema validation)
	typ, code, msg := h.call(t, "write_file", `{"file_path":"`+gbkPath+`","content":"你好世界\n","encoding":"gbk"}`)
	if typ != "result" {
		t.Fatalf("write_file failed: %s %s %s", typ, code, msg)
	}

	// 2. edit with encoding=gbk through Dispatcher (EditSchema must allow encoding)
	typ, code, msg = h.call(t, "edit", `{"file_path":"`+gbkPath+`","old_string":"世界","new_string":"TSP","encoding":"gbk"}`)
	if typ != "result" {
		t.Fatalf("edit with encoding failed: %s %s %s", typ, code, msg)
	}

	// 3. read_file with encoding=gbk through Dispatcher
	typ, code, msg = h.call(t, "read_file", `{"file_path":"`+gbkPath+`","encoding":"gbk"}`)
	if typ != "result" {
		t.Fatalf("read_file failed: %s %s %s", typ, code, msg)
	}

	// 4. read_file without encoding on GBK file -> resource/unsupported_format
	typ, code, _ = h.call(t, "read_file", `{"file_path":"`+gbkPath+`"}`)
	if typ != "error" || code != api.ErrUnsupportedFormat {
		t.Fatalf("expected %s, got typ=%s code=%s", api.ErrUnsupportedFormat, typ, code)
	}

	// 5. edit with unknown encoding -> protocol/invalid_params
	typ, code, _ = h.call(t, "edit", `{"file_path":"`+gbkPath+`","old_string":"a","new_string":"b","encoding":"utf-16"}`)
	if typ != "error" || code != api.ErrInvalidParams {
		t.Fatalf("expected %s, got typ=%s code=%s", api.ErrInvalidParams, typ, code)
	}

	// 6. write_file with unencodable char -> protocol/invalid_params
	typ, code, _ = h.call(t, "write_file", `{"file_path":"`+gbkPath+`","content":"🚀","encoding":"gbk"}`)
	if typ != "error" || code != api.ErrInvalidParams {
		t.Fatalf("expected %s, got typ=%s code=%s", api.ErrInvalidParams, typ, code)
	}
}
