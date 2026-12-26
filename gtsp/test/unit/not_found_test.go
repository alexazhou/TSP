package unit_test

// read_file / read_image 的「路径不存在」精确判据（#742 / #743）：
//   - 路径中间某段是普通文件（ENOTDIR）：错误信息必须指出是哪一段不是目录；
//   - 上级目录缺失：错误信息必须指出**从路径起点往下第一个缺失的目录**（哪一级不存在）；
//   - 目录在、目标不在：明确是 file not found，并给出它所在的目录；
//   - 三种文案可区分；错误码都是 resource/not_found；
//   - 两个工具共用同一套判定/文案（src/tools/not_found.go），所以两边用例对称。

import (
	"context"
	"encoding/json"
	"errors"
	"gTSP/src/api"
	"gTSP/src/tools"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func asTSPError(t *testing.T, err error) *api.TSPError {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	var tspErr *api.TSPError
	if !errors.As(err, &tspErr) {
		t.Fatalf("expected *api.TSPError, got %T: %v", err, err)
	}
	return tspErr
}

func callReadFileForErr(t *testing.T, session api.Session, filePath string) *api.TSPError {
	t.Helper()
	raw, _ := json.Marshal(tools.ReadFileParams{Path: filePath})
	_, err := tools.ReadFileHandler(context.Background(), session, raw)
	return asTSPError(t, err)
}

func callReadImageForErr(t *testing.T, session api.Session, filePath string) *api.TSPError {
	t.Helper()
	raw, _ := json.Marshal(tools.ReadImageParams{FilePath: filePath})
	_, err := tools.ReadImageHandler(context.Background(), session, raw)
	return asTSPError(t, err)
}

func TestReadFileHandler_NotFoundDetails(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "exists", "inner"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "exists", "ok.txt"), []byte("hello\nworld\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	session := setupTestSession(root)

	t.Run("多级目录整体缺失：指到第一个缺失的那一级", func(t *testing.T) {
		missingDir := filepath.Join(root, "scheduleJobService")
		got := callReadFileForErr(t, session, filepath.Join(missingDir, "deep", "core.py"))
		if got.Code != api.ErrNotFound {
			t.Fatalf("code = %q, want %q", got.Code, api.ErrNotFound)
		}
		if !strings.HasPrefix(got.Message, "parent directory not found: ") {
			t.Errorf("message should start with 'parent directory not found: ', got %q", got.Message)
		}
		if !strings.Contains(got.Message, missingDir) {
			t.Errorf("message should name the first missing directory %q, got %q", missingDir, got.Message)
		}
		if deeper := filepath.Join(missingDir, "deep"); strings.Contains(got.Message, "parent directory not found: "+deeper) {
			t.Errorf("message should point at the first missing level %q, not the deeper %q: %q", missingDir, deeper, got.Message)
		}
	})

	t.Run("中间层级缺失：指到缺的那一级", func(t *testing.T) {
		presentDir := filepath.Join(root, "exists")
		missingDir := filepath.Join(presentDir, "missing_mid")
		got := callReadFileForErr(t, session, filepath.Join(missingDir, "sub", "file.txt"))
		if got.Code != api.ErrNotFound {
			t.Fatalf("code = %q, want %q", got.Code, api.ErrNotFound)
		}
		if !strings.Contains(got.Message, "parent directory not found: "+missingDir+" ") {
			t.Errorf("message should name %q as the missing directory, got %q", missingDir, got.Message)
		}
	})

	t.Run("目录存在、文件不存在：file not found + 所在目录", func(t *testing.T) {
		dir := filepath.Join(root, "exists")
		target := filepath.Join(dir, "no-such-file.txt")
		got := callReadFileForErr(t, session, target)
		if got.Code != api.ErrNotFound {
			t.Fatalf("code = %q, want %q", got.Code, api.ErrNotFound)
		}
		if !strings.HasPrefix(got.Message, "file not found: ") {
			t.Errorf("message should start with 'file not found: ', got %q", got.Message)
		}
		if strings.Contains(got.Message, "parent directory not found") {
			t.Errorf("message must not claim a missing parent directory here: %q", got.Message)
		}
		if !strings.Contains(got.Message, dir) {
			t.Errorf("message should name the directory %q, got %q", dir, got.Message)
		}
	})

	t.Run("两种文案可区分", func(t *testing.T) {
		missingDirMsg := callReadFileForErr(t, session, filepath.Join(root, "nope", "a.txt")).Message
		missingFileMsg := callReadFileForErr(t, session, filepath.Join(root, "exists", "nope.txt")).Message
		if missingDirMsg == missingFileMsg {
			t.Fatalf("two cases must be distinguishable, both got %q", missingDirMsg)
		}
		if !strings.Contains(missingDirMsg, "directory") || !strings.Contains(missingFileMsg, "file not found") {
			t.Errorf("unexpected messages: dir-missing=%q file-missing=%q", missingDirMsg, missingFileMsg)
		}
	})

	t.Run("路径中间某段是普通文件：指出不是目录的那一段", func(t *testing.T) {
		notDir := filepath.Join(root, "exists", "ok.txt")
		target := filepath.Join(notDir, "child.py")
		got := callReadFileForErr(t, session, target)
		if got.Code != api.ErrNotFound {
			t.Fatalf("code = %q, want %q", got.Code, api.ErrNotFound)
		}
		if !strings.HasPrefix(got.Message, "path component is not a directory: ") {
			t.Errorf("message should start with 'path component is not a directory: ', got %q", got.Message)
		}
		if !strings.Contains(got.Message, notDir) {
			t.Errorf("message should name the non-directory component %q, got %q", notDir, got.Message)
		}
		if !strings.Contains(got.Message, "requested path: "+target) {
			t.Errorf("message should include the requested path %q, got %q", target, got.Message)
		}
		if strings.Contains(got.Message, "parent directory not found:") || strings.Contains(got.Message, "file not found:") {
			t.Errorf("message must not claim a missing directory/file here: %q", got.Message)
		}
	})

	t.Run("普通文件之下的多级缺失：仍指到那一段不是目录", func(t *testing.T) {
		notDir := filepath.Join(root, "exists", "ok.txt")
		got := callReadFileForErr(t, session, filepath.Join(notDir, "missing", "deep", "child.py"))
		if got.Code != api.ErrNotFound {
			t.Fatalf("code = %q, want %q", got.Code, api.ErrNotFound)
		}
		if !strings.Contains(got.Message, "path component is not a directory: "+notDir+" ") {
			t.Errorf("message should name %q as the non-directory component, got %q", notDir, got.Message)
		}
	})

	t.Run("相对路径下普通文件段也指到绝对路径", func(t *testing.T) {
		chdirTemp(t, root)
		want := filepath.Join(root, "exists", "ok.txt")
		got := callReadFileForErr(t, session, "exists/ok.txt/child.py")
		if got.Code != api.ErrNotFound {
			t.Fatalf("code = %q, want %q", got.Code, api.ErrNotFound)
		}
		if !strings.Contains(got.Message, want) {
			t.Errorf("message should name %q, got %q", want, got.Message)
		}
	})

	t.Run("三种文案可区分", func(t *testing.T) {
		notDirMsg := callReadFileForErr(t, session, filepath.Join(root, "exists", "ok.txt", "child.py")).Message
		missingDirMsg := callReadFileForErr(t, session, filepath.Join(root, "nope", "a.txt")).Message
		missingFileMsg := callReadFileForErr(t, session, filepath.Join(root, "exists", "nope.txt")).Message
		if notDirMsg == missingDirMsg || notDirMsg == missingFileMsg || missingDirMsg == missingFileMsg {
			t.Fatalf("three cases must be pairwise distinguishable: notDir=%q missingDir=%q missingFile=%q", notDirMsg, missingDirMsg, missingFileMsg)
		}
	})

	t.Run("相对路径入参也指到绝对路径的缺失目录", func(t *testing.T) {
		chdirTemp(t, root)
		wantMissing := filepath.Join(root, "rel_missing_dir")
		got := callReadFileForErr(t, session, "rel_missing_dir/core.py")
		if got.Code != api.ErrNotFound {
			t.Fatalf("code = %q, want %q", got.Code, api.ErrNotFound)
		}
		if !strings.Contains(got.Message, wantMissing) {
			t.Errorf("message should name %q, got %q", wantMissing, got.Message)
		}
	})

	t.Run("正常路径仍可读", func(t *testing.T) {
		raw, _ := json.Marshal(tools.ReadFileParams{Path: filepath.Join(root, "exists", "ok.txt")})
		res, err := tools.ReadFileHandler(context.Background(), session, raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		got := res.(tools.ReadFileResult)
		if got.TotalLines != 2 || !strings.Contains(got.Content, "hello") {
			t.Errorf("unexpected result: total_lines=%d content=%q", got.TotalLines, got.Content)
		}
	})
}

func TestReadImageHandler_NotFoundDetails(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "exists"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	pngPath := writeFixture(t, filepath.Join(root, "exists"), "ok.png", makePNG(t))
	session := setupTestSession(root)

	t.Run("多级目录整体缺失：指到第一个缺失的那一级", func(t *testing.T) {
		missingDir := filepath.Join(root, "scheduleJobService")
		got := callReadImageForErr(t, session, filepath.Join(missingDir, "deep", "shot.png"))
		if got.Code != api.ErrNotFound {
			t.Fatalf("code = %q, want %q", got.Code, api.ErrNotFound)
		}
		if !strings.HasPrefix(got.Message, "parent directory not found: ") {
			t.Errorf("message should start with 'parent directory not found: ', got %q", got.Message)
		}
		if !strings.Contains(got.Message, missingDir) {
			t.Errorf("message should name the first missing directory %q, got %q", missingDir, got.Message)
		}
	})

	t.Run("中间层级缺失：指到缺的那一级", func(t *testing.T) {
		missingDir := filepath.Join(root, "exists", "missing_mid")
		got := callReadImageForErr(t, session, filepath.Join(missingDir, "sub", "shot.png"))
		if got.Code != api.ErrNotFound {
			t.Fatalf("code = %q, want %q", got.Code, api.ErrNotFound)
		}
		if !strings.Contains(got.Message, "parent directory not found: "+missingDir+" ") {
			t.Errorf("message should name %q as the missing directory, got %q", missingDir, got.Message)
		}
	})

	t.Run("目录存在、文件不存在：file not found + 所在目录", func(t *testing.T) {
		dir := filepath.Join(root, "exists")
		got := callReadImageForErr(t, session, filepath.Join(dir, "no-such.png"))
		if got.Code != api.ErrNotFound {
			t.Fatalf("code = %q, want %q", got.Code, api.ErrNotFound)
		}
		if !strings.HasPrefix(got.Message, "file not found: ") {
			t.Errorf("message should start with 'file not found: ', got %q", got.Message)
		}
		if strings.Contains(got.Message, "parent directory not found") {
			t.Errorf("message must not claim a missing parent directory here: %q", got.Message)
		}
		if !strings.Contains(got.Message, dir) {
			t.Errorf("message should name the directory %q, got %q", dir, got.Message)
		}
	})

	t.Run("两种文案可区分", func(t *testing.T) {
		missingDirMsg := callReadImageForErr(t, session, filepath.Join(root, "nope", "a.png")).Message
		missingFileMsg := callReadImageForErr(t, session, filepath.Join(root, "exists", "nope.png")).Message
		if missingDirMsg == missingFileMsg {
			t.Fatalf("two cases must be distinguishable, both got %q", missingDirMsg)
		}
	})

	t.Run("路径中间某段是普通文件：指出不是目录的那一段", func(t *testing.T) {
		notDir := filepath.Join(root, "exists", "ok.png")
		target := filepath.Join(notDir, "shot.png")
		got := callReadImageForErr(t, session, target)
		if got.Code != api.ErrNotFound {
			t.Fatalf("code = %q, want %q", got.Code, api.ErrNotFound)
		}
		if !strings.HasPrefix(got.Message, "path component is not a directory: ") {
			t.Errorf("message should start with 'path component is not a directory: ', got %q", got.Message)
		}
		if !strings.Contains(got.Message, notDir) {
			t.Errorf("message should name the non-directory component %q, got %q", notDir, got.Message)
		}
		if !strings.Contains(got.Message, "requested path: "+target) {
			t.Errorf("message should include the requested path %q, got %q", target, got.Message)
		}
		if strings.Contains(got.Message, "parent directory not found:") || strings.Contains(got.Message, "file not found:") {
			t.Errorf("message must not claim a missing directory/file here: %q", got.Message)
		}
	})

	t.Run("普通文件之下的多级缺失：仍指到那一段不是目录", func(t *testing.T) {
		notDir := filepath.Join(root, "exists", "ok.png")
		got := callReadImageForErr(t, session, filepath.Join(notDir, "missing", "deep", "shot.png"))
		if got.Code != api.ErrNotFound {
			t.Fatalf("code = %q, want %q", got.Code, api.ErrNotFound)
		}
		if !strings.Contains(got.Message, "path component is not a directory: "+notDir+" ") {
			t.Errorf("message should name %q as the non-directory component, got %q", notDir, got.Message)
		}
	})

	t.Run("三种文案可区分", func(t *testing.T) {
		notDirMsg := callReadImageForErr(t, session, filepath.Join(root, "exists", "ok.png", "shot.png")).Message
		missingDirMsg := callReadImageForErr(t, session, filepath.Join(root, "nope", "a.png")).Message
		missingFileMsg := callReadImageForErr(t, session, filepath.Join(root, "exists", "nope.png")).Message
		if notDirMsg == missingDirMsg || notDirMsg == missingFileMsg || missingDirMsg == missingFileMsg {
			t.Fatalf("three cases must be pairwise distinguishable: notDir=%q missingDir=%q missingFile=%q", notDirMsg, missingDirMsg, missingFileMsg)
		}
	})

	t.Run("正常路径仍可读", func(t *testing.T) {
		raw, _ := json.Marshal(tools.ReadImageParams{FilePath: pngPath})
		res, err := tools.ReadImageHandler(context.Background(), session, raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		got := res.(tools.ReadImageResult)
		if got.Format != "png" || got.Width != 2 || got.Height != 3 {
			t.Errorf("unexpected result: format=%q %dx%d", got.Format, got.Width, got.Height)
		}
	})
}
