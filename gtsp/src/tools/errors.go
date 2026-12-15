package tools

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall"

	"gTSP/src/api"
)

// typedErr 构造带 spec 错误码的 TSPError，Message 保持调用方原有的可读文案。
func typedErr(code api.ErrorCode, format string, args ...interface{}) error {
	return &api.TSPError{
		Code:    code,
		Message: fmt.Sprintf(format, args...),
	}
}

// classifyOSError 把 os 层返回的路径类错误归到 spec §6 的资源类 / 安全类错误码上。
//
// 只归「资源 / 安全」这两类：
//   - fs.ErrNotExist（ENOENT）与 syscall.ENOTDIR：路径不存在（ENOTDIR 是「路径的某一段
//     不是目录」，对调用方而言同样是「这个路径下没有这个东西」）；
//   - fs.ErrPermission（EACCES / EPERM）：OS 层权限不足；
//   - syscall.EISDIR：期望文件却拿到目录。
//
// 归不进去的（真正的内部故障）返回 ok=false，调用方保留原来的普通 error，
// 由 dispatcher 兜成 server/internal_error —— 不要为了凑数把内部错误也改掉。
func classifyOSError(err error) (api.ErrorCode, bool) {
	switch {
	case err == nil:
		return "", false
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return api.ErrNotFound, true
	case errors.Is(err, fs.ErrPermission):
		return api.ErrOSDenied, true
	case errors.Is(err, syscall.EISDIR):
		return api.ErrIsDirectory, true
	}
	return "", false
}

// classifiedErr 能归类时返回带错误码的 TSPError，否则返回一条普通 error
// （文案与改动前一致，仍走 dispatcher 的 server/internal_error 兜底）。
func classifiedErr(err error, format string, args ...interface{}) error {
	msg := fmt.Sprintf(format, args...)
	if code, ok := classifyOSError(err); ok {
		return &api.TSPError{Code: code, Message: msg}
	}
	return errors.New(msg)
}
