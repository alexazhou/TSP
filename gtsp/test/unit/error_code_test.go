package unit_test

// #580：路径类错误此前以普通 fmt.Errorf 返回，到 dispatcher 就被兜成
// server/internal_error —— spec §6 已有的 resource/* 与 security/* 码全被吞掉。
//
// 本文件把判据钉在 **dispatcher 返回给客户端的 code** 上（真实 tools.RegisterAll +
// 真实 schema，不是直接调 handler），覆盖两类：
//  1. 路径不存在 / 期望文件却是目录 / 无权限 / 文件过大 / 格式不支持 → spec 对应错误码；
//  2. #689：由调用方参数 / 目标文件现状决定的可预期失败（edit 找不到 old_string、
//     多处匹配、前后相同；glob 非法语法；grep_search 非法正则；read_file start_line
//     越过 EOF）→ protocol/invalid_params；
//  3. 真正的服务端异常（handler 返回普通 error）仍兜 server/internal_error
//     —— 不搞「一律改码」凑数。

import (
	"context"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gTSP/src/api"
	"gTSP/src/tools"
)

type errorCodeHarness struct {
	dispatcher *api.Dispatcher
	client     *api.StdioClient
	session    api.Session
	stdout     *bytes.Buffer
}

func newErrorCodeHarness(t *testing.T) *errorCodeHarness {
	t.Helper()

	h := &errorCodeHarness{dispatcher: api.NewDispatcher(), stdout: &bytes.Buffer{}}
	h.client = api.NewStdioClient(nil, h.stdout)
	if err := tools.RegisterAll(h.dispatcher); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	h.session = setupTestSession(t.TempDir())
	h.dispatcher.HandleRequest(h.session, h.client, []byte(`{"operation_id":"init","method":"initialize","input":{"protocolVersion":"0.4"}}`))
	h.stdout.Reset()
	return h
}

// call 发一次 tool 请求，返回响应 type、错误码与错误文本（result 时为 code/message 空串）。
func (h *errorCodeHarness) call(t *testing.T, tool, input string) (typ, code, message string) {
	t.Helper()

	h.stdout.Reset()
	request := fmt.Sprintf(`{"operation_id":"1","method":"tool","tool":%q,"input":%s}`, tool, input)
	h.dispatcher.HandleRequest(h.session, h.client, []byte(request))

	raw := append([]byte(nil), h.stdout.Bytes()...)
	if len(raw) == 0 {
		t.Fatalf("%s %s: no response written", tool, input)
	}
	var envelope struct {
		Type  string      `json:"type"`
		Code  string      `json:"code"`
		Error interface{} `json:"error"`
	}
	final, err := lastProtocolMessage(raw)
	if err != nil {
		t.Fatalf("%s %s: %v", tool, input, err)
	}
	if err := json.Unmarshal(final, &envelope); err != nil {
		t.Fatalf("%s %s: response is not JSON: %v (%s)", tool, input, err, final)
	}
	text, _ := envelope.Error.(string)
	return envelope.Type, envelope.Code, text
}

func mustJSON(t *testing.T, v map[string]interface{}) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %v: %v", v, err)
	}
	return string(raw)
}

// TestDispatcher_ResourceErrorsCarrySpecCodes 覆盖资源类：不存在 / 是目录 / 过大 / 格式不支持。
func TestDispatcher_ResourceErrorsCarrySpecCodes(t *testing.T) {
	dir := t.TempDir()

	textFile := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(textFile, []byte("hello\nworld\n"), 0644); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(dir, "sub")
	if err := os.Mkdir(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	binFile := filepath.Join(dir, "raw.bin")
	if err := os.WriteFile(binFile, []byte{0x00, 0x01, 0x02, 0x00}, 0644); err != nil {
		t.Fatal(err)
	}
	notImage := filepath.Join(dir, "plain.dat")
	if err := os.WriteFile(notImage, []byte("definitely not an image"), 0644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "no-such-path")

	// read_image 的大小限制是可变包级变量：压到 10 字节，用上面那个文本文件触发 too_large。
	originalMaxImageSize := tools.MaxImageSize
	defer func() { tools.MaxImageSize = originalMaxImageSize }()

	h := newErrorCodeHarness(t)

	// list_dir 路径是文件时两边 code 都是 resource/not_found，message 随 OS 错误语义不同：
	// POSIX: os.ReadDir(文件) 是 ENOTDIR → classifiedErr → "error accessing directory: ... not a directory"；
	// Windows: 该错误被 os.IsNotExist 命中 → "directory not found: <path>"。
	listDirFilePathMsg := "error accessing directory"
	if runtime.GOOS == "windows" {
		listDirFilePathMsg = "directory not found"
	}

	cases := []struct {
		name     string
		tool     string
		input    string
		wantCode string
		wantMsg  string
	}{
		{"list_dir nonexistent dir", "list_dir", mustJSON(t, map[string]interface{}{"dir_path": missing}), api.ErrNotFound, "directory not found"},
		{"list_dir path is a file", "list_dir", mustJSON(t, map[string]interface{}{"dir_path": textFile}), api.ErrNotFound, listDirFilePathMsg},
		{"read_file nonexistent", "read_file", mustJSON(t, map[string]interface{}{"file_path": missing}), api.ErrNotFound, "file not found"},
		{"read_file path is a directory", "read_file", mustJSON(t, map[string]interface{}{"file_path": subDir}), api.ErrIsDirectory, "path is a directory"},
		{"read_file binary content", "read_file", mustJSON(t, map[string]interface{}{"file_path": binFile}), api.ErrUnsupportedFormat, "binary"},
		{"read_image nonexistent", "read_image", mustJSON(t, map[string]interface{}{"file_path": missing}), api.ErrNotFound, "file not found"},
		{"read_image path is a directory", "read_image", mustJSON(t, map[string]interface{}{"file_path": subDir}), api.ErrIsDirectory, "path is a directory"},
		{"read_image unsupported format", "read_image", mustJSON(t, map[string]interface{}{"file_path": notImage}), api.ErrUnsupportedFormat, "unsupported image format"},
		{"glob missing path", "glob", mustJSON(t, map[string]interface{}{"path": missing, "pattern": "*"}), api.ErrNotFound, "path not found"},
		{"grep_search missing path", "grep_search", mustJSON(t, map[string]interface{}{"path": missing, "pattern": "x"}), api.ErrNotFound, "path not found"},
		{"edit missing file", "edit", mustJSON(t, map[string]interface{}{"file_path": missing, "old_string": "a", "new_string": "b"}), api.ErrNotFound, "failed to read file"},
		{"edit path is a directory", "edit", mustJSON(t, map[string]interface{}{"file_path": subDir, "old_string": "a", "new_string": "b"}), api.ErrIsDirectory, "failed to read file"},
		// write_file 目标是已存在的目录：macOS 上 rename 报 EEXIST 而非 EISDIR，判据不靠 errno 归类。
		{"write_file path is a directory", "write_file", mustJSON(t, map[string]interface{}{"file_path": subDir, "content": "x"}), api.ErrIsDirectory, "path is a directory"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			typ, code, msg := h.call(t, tc.tool, tc.input)
			if typ != "error" {
				t.Fatalf("expected error response, got type=%q (code=%q msg=%q)", typ, code, msg)
			}
			if code != tc.wantCode {
				t.Errorf("code = %q, want %q (message: %q)", code, tc.wantCode, msg)
			}
			if !strings.Contains(msg, tc.wantMsg) {
				t.Errorf("message = %q, want substring %q", msg, tc.wantMsg)
			}
		})
	}

	// write_file 传目录必须在写临时文件之前就被拒掉，不留 "<dir>.tmp" 残留。
	if _, err := os.Stat(subDir + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("write_file to a directory left %q behind (stat err=%v)", subDir+".tmp", err)
	}

	t.Run("read_image too large", func(t *testing.T) {
		tools.MaxImageSize = 10
		defer func() { tools.MaxImageSize = originalMaxImageSize }()

		typ, code, msg := h.call(t, "read_image", mustJSON(t, map[string]interface{}{"file_path": textFile}))
		if typ != "error" || code != api.ErrTooLarge {
			t.Fatalf("type=%q code=%q msg=%q, want error/%q", typ, code, msg, api.ErrTooLarge)
		}
	})

	t.Run("write_file content too large", func(t *testing.T) {
		target := filepath.Join(dir, "big.txt")
		content := strings.Repeat("a", 100*1024+1)
		typ, code, msg := h.call(t, "write_file", mustJSON(t, map[string]interface{}{"file_path": target, "content": content}))
		if typ != "error" || code != api.ErrTooLarge {
			t.Fatalf("type=%q code=%q msg=%q, want error/%q", typ, code, msg, api.ErrTooLarge)
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Errorf("oversized write must not create the file, stat err=%v", err)
		}
	})
}

// TestDispatcher_OSDeniedCarriesSecurityCode 覆盖无权限：OS 层的 EACCES 必须是
// security/os_denied，而不是 server/internal_error。Windows 不强制执行 POSIX 权限位，跳过。
func TestDispatcher_OSDeniedCarriesSecurityCode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not enforced on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores permission bits; cannot construct EACCES")
	}

	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "secret.txt"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(locked, 0o755) }()

	h := newErrorCodeHarness(t)

	cases := []struct {
		name string
		tool string
		in   string
	}{
		{"list_dir", "list_dir", mustJSON(t, map[string]interface{}{"dir_path": locked})},
		{"read_file", "read_file", mustJSON(t, map[string]interface{}{"file_path": filepath.Join(locked, "secret.txt")})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			typ, code, msg := h.call(t, tc.tool, tc.in)
			if typ != "error" || code != api.ErrOSDenied {
				t.Fatalf("type=%q code=%q msg=%q, want error/%q", typ, code, msg, api.ErrOSDenied)
			}
		})
	}
}

// TestDispatcher_ExpectedStateErrorsCarryInvalidParams 钉住 #689：由调用方参数或目标
// 文件现状决定的可预期失败，必须返回 protocol/invalid_params，绝不落到
// server/internal_error —— 后者只留给真正的服务端异常。
func TestDispatcher_ExpectedStateErrorsCarryInvalidParams(t *testing.T) {
	dir := t.TempDir()
	textFile := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(textFile, []byte("alpha\nalpha\nbeta\n"), 0644); err != nil {
		t.Fatal(err)
	}

	h := newErrorCodeHarness(t)

	cases := []struct {
		name string
		tool string
		in   string
		want string
	}{
		{"edit old_string mismatch", "edit", mustJSON(t, map[string]interface{}{"file_path": textFile, "old_string": "NOT_PRESENT", "new_string": "X"}), "could not find old_string"},
		{"edit old_string ambiguous", "edit", mustJSON(t, map[string]interface{}{"file_path": textFile, "old_string": "alpha", "new_string": "X"}), "occurrences of old_string"},
		{"edit old_string equals new_string", "edit", mustJSON(t, map[string]interface{}{"file_path": textFile, "old_string": "beta", "new_string": "beta"}), "identical"},
		{"grep_search invalid regex", "grep_search", mustJSON(t, map[string]interface{}{"pattern": "([", "path": dir}), "invalid regex"},
		{"glob invalid glob pattern", "glob", mustJSON(t, map[string]interface{}{"pattern": "[", "path": dir}), "invalid glob pattern"},
		{"read_file start_line beyond EOF", "read_file", mustJSON(t, map[string]interface{}{"file_path": textFile, "start_line": 99}), "beyond total lines"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			typ, code, msg := h.call(t, tc.tool, tc.in)
			if typ != "error" || code != api.ErrInvalidParams {
				t.Fatalf("type=%q code=%q msg=%q, want error/%q", typ, code, msg, api.ErrInvalidParams)
			}
			if !strings.Contains(msg, tc.want) {
				t.Errorf("message = %q, want substring %q", msg, tc.want)
			}
		})
	}
}

// TestDispatcher_UnexpectedErrorsStayInternal 是反向对照：handler 返回的普通 error
// （真正的服务端异常）仍必须由 dispatcher 兜成 server/internal_error —— 防止「一律改码」。
func TestDispatcher_UnexpectedErrorsStayInternal(t *testing.T) {
	h := newErrorCodeHarness(t)
	h.dispatcher.Register("boom", func(_ context.Context, session api.Session, params json.RawMessage) (interface{}, error) {
		return nil, fmt.Errorf("unexpected disk failure")
	})
	// initialize 只放行带 schema 的工具；这个无 schema 的测试 handler 手动放行。
	h.session.SetAllowedTools(map[string]bool{"boom": true})

	typ, code, msg := h.call(t, "boom", `{}`)
	if typ != "error" || code != api.ErrInternalError {
		t.Fatalf("type=%q code=%q msg=%q, want error/%q", typ, code, msg, api.ErrInternalError)
	}
	if !strings.Contains(msg, "unexpected disk failure") {
		t.Errorf("message = %q, want substring %q", msg, "unexpected disk failure")
	}
}

// TestDispatcher_ProcessStopUnknownID 钉住 #588③：process_stop 的未知 process_id 与
// process_output 同口径，返回 resource/not_found 错误响应（此前是 result{success:false}）；
// 空 process_id 是参数错误 protocol/invalid_params。
func TestDispatcher_ProcessStopUnknownID(t *testing.T) {
	h := newErrorCodeHarness(t)

	typ, code, msg := h.call(t, "process_stop", mustJSON(t, map[string]interface{}{"process_id": "proc-does-not-exist"}))
	if typ != "error" || code != api.ErrNotFound {
		t.Errorf("unknown process_id: type=%q code=%q msg=%q, want error/%q", typ, code, msg, api.ErrNotFound)
	}
	if !strings.Contains(msg, "not found") {
		t.Errorf("unknown process_id: message = %q, want substring %q", msg, "not found")
	}

	typ, code, msg = h.call(t, "process_stop", mustJSON(t, map[string]interface{}{"process_id": ""}))
	if typ != "error" || code != api.ErrInvalidParams {
		t.Errorf("empty process_id: type=%q code=%q msg=%q, want error/%q", typ, code, msg, api.ErrInvalidParams)
	}

	typ, code, msg = h.call(t, "process_stop", mustJSON(t, map[string]interface{}{}))
	if typ != "error" || code != api.ErrInvalidParams {
		t.Errorf("missing process_id: type=%q code=%q msg=%q, want error/%q", typ, code, msg, api.ErrInvalidParams)
	}
}

// TestDispatcher_HappyPathsUnaffected 是正向对照：改码不影响正常调用。
func TestDispatcher_HappyPathsUnaffected(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(target, []byte("hello\n"), 0644); err != nil {
		t.Fatal(err)
	}

	h := newErrorCodeHarness(t)

	if typ, code, msg := h.call(t, "list_dir", mustJSON(t, map[string]interface{}{"dir_path": dir})); typ != "result" {
		t.Errorf("list_dir happy path: type=%q code=%q msg=%q", typ, code, msg)
	}
	if typ, code, msg := h.call(t, "read_file", mustJSON(t, map[string]interface{}{"file_path": target})); typ != "result" {
		t.Errorf("read_file happy path: type=%q code=%q msg=%q", typ, code, msg)
	}
}
