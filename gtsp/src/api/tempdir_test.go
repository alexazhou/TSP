package api

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// resetTempDir 把全局临时目录恢复成默认值，并在用例结束后再次复位，
// 避免用例之间互相污染（全局状态）。
func resetTempDir(t *testing.T) {
	t.Helper()
	if err := SetTempDir(""); err != nil {
		t.Fatalf("SetTempDir(\"\") failed: %v", err)
	}
	t.Cleanup(func() {
		_ = SetTempDir("")
	})
}

// 未显式指定时必须回退到系统默认目录，而不是空串或当前工作目录。
func TestGetTempDirDefaultsToOS(t *testing.T) {
	resetTempDir(t)

	got, want := GetTempDir(), os.TempDir()
	if got != want {
		t.Fatalf("GetTempDir() = %q, want os.TempDir() = %q", got, want)
	}
}

// 显式指定后必须原样生效（按绝对路径口径比对，避免 Windows 路径分隔符差异）。
func TestSetTempDirOverride(t *testing.T) {
	resetTempDir(t)

	dir := filepath.Join(string(filepath.Separator), "var", "tmp", "gtsp-temp")
	want, absErr := filepath.Abs(dir)
	if absErr != nil {
		t.Fatalf("filepath.Abs(%q) failed: %v", dir, absErr)
	}

	if err := SetTempDir(dir); err != nil {
		t.Fatalf("SetTempDir(%q) failed: %v", dir, err)
	}
	if got := GetTempDir(); got != want {
		t.Fatalf("GetTempDir() = %q, want %q", got, want)
	}
}

// 相对路径必须被解析成绝对路径，否则会被后续 os.Chdir(--workdir) 改义。
func TestSetTempDirRelativeResolvedToAbsolute(t *testing.T) {
	resetTempDir(t)

	if err := SetTempDir("relative-tmp"); err != nil {
		t.Fatalf("SetTempDir(\"relative-tmp\") failed: %v", err)
	}

	got := GetTempDir()
	if !filepath.IsAbs(got) {
		t.Fatalf("GetTempDir() = %q, want an absolute path", got)
	}
	if !strings.HasSuffix(got, "relative-tmp") {
		t.Fatalf("GetTempDir() = %q, want suffix %q", got, "relative-tmp")
	}
}

// 复位语义：传空串必须重新回到系统默认，而不是"保持上一次的值"。
func TestSetTempDirEmptyRestoresDefault(t *testing.T) {
	resetTempDir(t)

	if err := SetTempDir(filepath.Join(string(filepath.Separator), "tmp", "somewhere-else")); err != nil {
		t.Fatalf("SetTempDir failed: %v", err)
	}
	if got, want := GetTempDir(), os.TempDir(); got == want {
		t.Fatalf("precondition failed: override did not take effect, GetTempDir() = %q", got)
	}

	if err := SetTempDir(""); err != nil {
		t.Fatalf("SetTempDir(\"\") failed: %v", err)
	}
	if got, want := GetTempDir(), os.TempDir(); got != want {
		t.Fatalf("after reset: GetTempDir() = %q, want %q", got, want)
	}
}

// 并发读写不能触发 data race（用 go test -race 跑才有意义）。
func TestGetTempDirConcurrentAccess(t *testing.T) {
	resetTempDir(t)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := SetTempDir(filepath.Join(string(filepath.Separator), "tmp", "concurrent")); err != nil {
				t.Errorf("SetTempDir failed: %v", err)
			}
		}()
		go func() {
			defer wg.Done()
			if GetTempDir() == "" {
				t.Error("GetTempDir() returned an empty path")
			}
		}()
	}
	wg.Wait()
}
