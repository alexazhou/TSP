package unit_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gTSP/src/tools"
)

// TestWriteFileHandler_ExtendWithEncoding 锁死 dev 特有的 encoding 交互：
// 旧文件按本次写入的 encoding 解码成 Unicode 后再做 diff，不能因为磁盘上是
// gbk 字节就误报 non_utf8 而丢掉 __extend。
func TestWriteFileHandler_ExtendWithEncoding(t *testing.T) {
	dir := t.TempDir()
	session := setupTestSession(dir)
	p := filepath.Join(dir, "gbk.txt")

	write := func(content string) tools.WriteFileResult {
		t.Helper()
		params, _ := json.Marshal(tools.WriteFileParams{Path: p, Content: content, Encoding: "gbk"})
		res, err := tools.WriteFileHandler(context.Background(), session, params)
		if err != nil {
			t.Fatalf("WriteFileHandler 失败: %v", err)
		}
		return res.(tools.WriteFileResult)
	}

	first := write("old中文\n")
	if first.Extend == nil || first.Extend.Diff == "" || first.Extend.Omitted != "" {
		t.Fatalf("新建 gbk 文件应给 diff: %+v", first.Extend)
	}

	second := write("new中文\n")
	if second.Extend == nil {
		t.Fatal("覆盖 gbk 文件缺 __extend")
	}
	if second.Extend.Omitted != "" {
		t.Fatalf("gbk 旧内容应能解码后再 diff，不该 omitted: %+v", second.Extend)
	}
	if !strings.Contains(second.Extend.Diff, "-old中文\n") || !strings.Contains(second.Extend.Diff, "+new中文\n") {
		t.Fatalf("diff 内容不符: %q", second.Extend.Diff)
	}
}

// TestWriteFileHandler_ExtendOldTooLarge 旧文件超过 diff 预算（1 MB）时不读进内存，
// 直接给 diff_omitted=too_large，且写入本身照常成功。
func TestWriteFileHandler_ExtendOldTooLarge(t *testing.T) {
	dir := t.TempDir()
	session := setupTestSession(dir)
	p := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(p, []byte(strings.Repeat("x", 1024*1024+1)), 0644); err != nil {
		t.Fatal(err)
	}

	params, _ := json.Marshal(tools.WriteFileParams{Path: p, Content: "small\n"})
	res, err := tools.WriteFileHandler(context.Background(), session, params)
	if err != nil {
		t.Fatalf("WriteFileHandler 失败: %v", err)
	}
	got := res.(tools.WriteFileResult)
	if got.Extend == nil || got.Extend.Omitted != "too_large" {
		t.Fatalf("旧文件超 1MB 应给 diff_omitted=too_large: %+v", got.Extend)
	}
	if got.Written != int64(len("small\n")) {
		t.Fatalf("written=%d", got.Written)
	}
	if onDisk, _ := os.ReadFile(p); string(onDisk) != "small\n" {
		t.Fatalf("落盘内容不符: %q", onDisk)
	}
}
