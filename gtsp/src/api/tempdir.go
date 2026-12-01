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

// SetTempDir 设置进程使用的临时目录。dir 为空串表示回退到系统默认（os.TempDir()）。
// 非空值会被解析为绝对路径。
//
// 该函数只记录配置：不校验目录是否存在、不校验可写性、也不创建目录。
// 真正落盘前调用方需自行确认目录可用。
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

	tempDirMu.Lock()
	tempDirOverride = absDir
	tempDirMu.Unlock()
	return nil
}

// GetTempDir 返回当前生效的临时目录：显式配置优先，否则为 os.TempDir()。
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
