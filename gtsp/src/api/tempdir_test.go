package api

import (
	"os"
	"path/filepath"
	"runtime"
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

// 目录不存在时要自动创建（与 --log-path 同口径），而不是报错或静默通过。
func TestSetTempDirCreatesMissingDirectory(t *testing.T) {
	resetTempDir(t)

	dir := filepath.Join(t.TempDir(), "a", "b", "c")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("precondition failed: %q should not exist yet (err=%v)", dir, err)
	}

	if err := SetTempDir(dir); err != nil {
		t.Fatalf("SetTempDir(%q) failed: %v", dir, err)
	}

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("temp dir %q was not created: %v", dir, err)
	}
	if !info.IsDir() {
		t.Fatalf("%q is not a directory after SetTempDir", dir)
	}
	if got := GetTempDir(); got != dir {
		t.Fatalf("GetTempDir() = %q, want %q", got, dir)
	}
}

// 路径存在但是普通文件时必须报错（MkdirAll 会返回 ENOTDIR，不能当成 ok）。
func TestSetTempDirRejectsNonDirectory(t *testing.T) {
	resetTempDir(t)

	filePath := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(filePath, []byte("x"), 0644); err != nil {
		t.Fatalf("failed to prepare %q: %v", filePath, err)
	}

	err := SetTempDir(filePath)
	if err == nil {
		t.Fatalf("SetTempDir(%q) = nil error, want failure for a non-directory path", filePath)
	}

	// 失败时不得把坏路径写进全局状态。
	if got := GetTempDir(); got != os.TempDir() {
		t.Fatalf("after failed SetTempDir, GetTempDir() = %q, want default %q", got, os.TempDir())
	}
}

// 目录不可写时必须报错（靠真实落探针文件发现，而不是靠权限位推断）。
func TestSetTempDirRejectsUnwritableDirectory(t *testing.T) {
	resetTempDir(t)

	if runtime.GOOS == "windows" {
		t.Skip("chmod-based unwritable check is not portable to Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("running as root: permission bits do not block writes")
	}

	dir := t.TempDir()
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatalf("failed to chmod %q: %v", dir, err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(dir, 0700)
	})

	if err := SetTempDir(dir); err == nil {
		t.Fatalf("SetTempDir(%q) = nil error, want failure for an unwritable directory", dir)
	}
}

// 探针文件必须清理干净，不能在用户的临时目录里留下垃圾。
func TestSetTempDirLeavesNoProbeFile(t *testing.T) {
	resetTempDir(t)

	dir := t.TempDir()
	if err := SetTempDir(dir); err != nil {
		t.Fatalf("SetTempDir(%q) failed: %v", dir, err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("failed to read %q: %v", dir, err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".gtsp-write-probe-") {
			t.Fatalf("write probe file %q was not removed", e.Name())
		}
	}
}

// 相对路径必须被解析成绝对路径，否则会被后续 --workdir 的 os.Chdir 改义。
func TestSetTempDirRelativeResolvedToAbsolute(t *testing.T) {
	resetTempDir(t)

	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd() failed: %v", err)
	}
	base := t.TempDir()
	if err := os.Chdir(base); err != nil {
		t.Fatalf("os.Chdir(%q) failed: %v", base, err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(oldWd)
	})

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
	if _, err := os.Stat(got); err != nil {
		t.Fatalf("resolved temp dir %q should exist: %v", got, err)
	}
}

// 复位语义：传空串必须重新回到系统默认，而不是"保持上一次的值"。
func TestSetTempDirEmptyRestoresDefault(t *testing.T) {
	resetTempDir(t)

	if err := SetTempDir(t.TempDir()); err != nil {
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

// 并发读写不能触发 data race（需 go test -race 才有意义）。
func TestGetTempDirConcurrentAccess(t *testing.T) {
	resetTempDir(t)

	dirs := []string{t.TempDir(), t.TempDir()}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		dir := dirs[i%len(dirs)]
		go func() {
			defer wg.Done()
			if err := SetTempDir(dir); err != nil {
				t.Errorf("SetTempDir(%q) failed: %v", dir, err)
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
