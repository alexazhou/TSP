package api

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// tempDirOverride 保存由 --temp-dir 显式指定的临时目录。
// 空串表示未显式指定，此时回退到 os.TempDir()。
var (
	tempDirMu       sync.RWMutex
	tempDirOverride string
)

// SetTempDir 校验并设置进程使用的临时目录。dir 为空串表示回退到系统默认
// （os.TempDir()）。
//
// 与 --log-path 同口径：目录不存在就创建，然后真实落一个探针文件验证可写，
// 任何一步失败都返回错误，由调用方在启动阶段直接退出。理由是不能用的目录
// 越早暴露越好——否则要等到某次真正落临时文件时才炸，且现场离配置很远。
//
// 探针文件用 os.CreateTemp 生成（名字随机 + O_EXCL + 0600），不自己拼文件名，
// 避免预置符号链接被跟随。
func SetTempDir(dir string) error {
	if dir == "" {
		tempDirMu.Lock()
		tempDirOverride = ""
		tempDirMu.Unlock()
		return nil
	}

	absDir, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("failed to resolve absolute path for temp dir: %v", err)
	}

	if err := os.MkdirAll(absDir, 0755); err != nil {
		// 报错里带出实际目录与底层原因（MkdirAll 可能失败在祖先目录而非最末级）。
		return fmt.Errorf("failed to create temp dir %q: %v", absDir, err)
	}

	info, err := os.Stat(absDir)
	if err != nil {
		return fmt.Errorf("failed to stat temp dir %q: %v", absDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("temp dir %q is not a directory", absDir)
	}

	probe, err := os.CreateTemp(absDir, ".gtsp-write-probe-*")
	if err != nil {
		return fmt.Errorf("temp dir %q is not writable: %v", absDir, err)
	}
	probeName := probe.Name()
	probe.Close()
	if rmErr := os.Remove(probeName); rmErr != nil {
		return fmt.Errorf("failed to remove write probe %q in temp dir %q: %v", probeName, absDir, rmErr)
	}

	tempDirMu.Lock()
	tempDirOverride = absDir
	tempDirMu.Unlock()
	return nil
}

// GetTempDir 返回当前生效的临时目录：显式配置优先，否则为 os.TempDir()。
// 返回值为空串说明系统默认目录不可用，调用方需自行处理。
//
// 注意：edit / write_file 的原子替换写的是目标文件同目录下的 <file>.tmp，
// 与临时目录无关（os.Rename 要求同一文件系统），不要为了"统一临时文件"把它挪走。
func GetTempDir() string {
	tempDirMu.RLock()
	dir := tempDirOverride
	tempDirMu.RUnlock()

	if dir != "" {
		return dir
	}
	return os.TempDir()
}
