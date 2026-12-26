package tools

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"gTSP/src/api"
)

// notFoundErr 把 read_file / read_image 的「目标路径不存在」细化成三种可区分的
// 错误（两处共用这一份判定与文案，不各写一份）：
//
//   - 路径中间某段是普通文件（POSIX ENOTDIR）：报出是哪一段不是目录；
//   - 上级目录缺失：报出**从路径起点往下第一个不存在的目录**（哪一级不存在）；
//   - 目录都在、目标本身不存在：`file not found`，并报出它所在的目录。
//
// 三种文案都带 `resource/not_found` 错误码，但开头短语不同（`path component
// is not a directory:` vs `parent directory not found:` vs `file not found:`），
// 调用方只看 message 就能分清是「路径中间那段不是目录」「该换目录」还是「该换
// 文件名」。displayPath 是回显给调用方的入参路径，absPath 是 api.ValidatePath
// 解析后的绝对路径。
func notFoundErr(displayPath, absPath string) error {
	parent := filepath.Dir(absPath)
	existing := parent
	var info os.FileInfo
	var statErr error
	for {
		info, statErr = os.Stat(existing)
		if statErr == nil || !isPathMissingErr(statErr) {
			break
		}
		up := filepath.Dir(existing)
		if up == existing {
			break // 走到根了（正常不会：根总是存在）
		}
		existing = up
	}

	if statErr != nil {
		// 权限等其它故障：别假装成「不存在」，保持原来的笼统文案。
		return typedErr(api.ErrNotFound, "file not found: %s", displayPath)
	}
	if !info.IsDir() {
		// 路径中间某段是普通文件：最深的存在前缀停在那个文件上，它就是不是目录
		// 的那一段（如 `f.txt/child.py` 的 `f.txt`）。
		return typedErr(api.ErrNotFound, "path component is not a directory: %s (requested path: %s)", existing, absPath)
	}

	if existing == parent {
		return typedErr(api.ErrNotFound, "file not found: %s (directory exists: %s)", displayPath, parent)
	}

	// `existing` 往下的第一段就是「从路径起点往下第一个不存在的目录」：存在性是
	// 前缀封闭的（某段不存在，它下面每一段都不存在），所以往上爬到最深的存在前缀
	// 再往下取一段，就是第一个缺失的那一级。
	missing := absPath
	if rel, relErr := filepath.Rel(existing, absPath); relErr == nil {
		if i := strings.IndexRune(rel, filepath.Separator); i > 0 {
			missing = filepath.Join(existing, rel[:i])
		}
	}
	return typedErr(api.ErrNotFound, "parent directory not found: %s (requested path: %s)", missing, absPath)
}

// isPathMissingErr 报告 err 是否表示「路径不存在」：目标缺失（ENOENT），或
// 路径中间某段不是目录（POSIX ENOTDIR —— macOS / Linux 上 os.IsNotExist 对
// 后者返回 false，需要显式识别）。两者都交给 notFoundErr 出精确文案。
func isPathMissingErr(err error) bool {
	return os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR)
}
