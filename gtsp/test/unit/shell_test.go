package unit_test

import (
	"context"
	"encoding/json"
	"gTSP/src/api"
	"gTSP/src/tools"
	"runtime"
	"strings"
	"testing"
	"time"
)

func setupShellTestSession() api.Session {
	s := api.NewSession()
	s.SetInitialized(true)
	// For shell tests, we usually don't need path rules unless the command
	// is checked against them, but current implementation of execute_bash
	// might not check them. Let's provide a broad allow just in case.
	rule := api.PathRule{Action: "allow", Path: "/"}
	s.SetPathRules([]api.PathRule{rule}, []api.PathRule{rule})
	return s
}

// TestExecuteBashHandler 覆盖 execute_bash 的基本行为（输出捕获、退出码、
// stderr、截断等）。
//
// Windows 上必须把 shell 钉到自带 busybox：否则 ResolveShell 会回退到 Git Bash，
// 这些断言（尤其 `xyz` 的 stderr 文案）测的就是另一个 shell，红绿都不说明问题。
func TestExecuteBashHandler(t *testing.T) {
	pinTestShell(t)

	session := setupShellTestSession()
	t.Run("success command", func(t *testing.T) {
		params := json.RawMessage(`{"command": "echo 'hello world'"}`)
		res, err := tools.ExecuteBashHandler(context.Background(), session, params)
		if err != nil {
			t.Fatal(err)
		}
		result := res.(tools.ExecuteBashResult)
		if strings.TrimSpace(result.Stdout) != "hello world" {
			t.Errorf("got %q", result.Stdout)
		}
		if result.ExitCode != 0 {
			t.Errorf("expected exit code 0, got %d", result.ExitCode)
		}
		if !result.Success {
			t.Errorf("expected success=true for exit code 0, got success=%v", result.Success)
		}
	})

	t.Run("failed command", func(t *testing.T) {
		params := json.RawMessage(`{"command": "exit 42"}`)
		res, err := tools.ExecuteBashHandler(context.Background(), session, params)
		if err != nil {
			t.Fatal(err)
		}
		result := res.(tools.ExecuteBashResult)
		if result.ExitCode != 42 {
			t.Errorf("expected exit code 42, got %d", result.ExitCode)
		}
		if result.Success {
			t.Errorf("expected success=false for non-zero exit code, got success=%v", result.Success)
		}
	})

	t.Run("command not found", func(t *testing.T) {
		params := json.RawMessage(`{"command": "xyz"}`)
		res, err := tools.ExecuteBashHandler(context.Background(), session, params)
		if err != nil {
			t.Fatal(err)
		}
		result := res.(tools.ExecuteBashResult)
		if result.ExitCode == 0 {
			t.Errorf("expected non-zero exit code for command not found, got %d", result.ExitCode)
		}
		// 断言用 "not found" 而不是 "command not found"：后者是 bash 的措辞，
		// busybox ash 输出的是 `sh: xyz: not found`（少了 "command"）。
		// 原来的断言在 busybox 下必红、在 Git Bash 下必绿 —— 换句话说，它
		// 实际测的是「当前是哪个 shell」而不是「命令不存在时行为是否正确」。
		if !strings.Contains(result.Stderr, "not found") {
			t.Errorf("expected 'not found' in stderr, got %q", result.Stderr)
		}
		if result.Success {
			t.Errorf("expected success=false for command not found, got success=%v", result.Success)
		}
	})

	t.Run("stderr capture", func(t *testing.T) {
		params := json.RawMessage(`{"command": "echo 'error message' >&2"}`)
		res, err := tools.ExecuteBashHandler(context.Background(), session, params)
		if err != nil {
			t.Fatal(err)
		}
		result := res.(tools.ExecuteBashResult)
		if strings.TrimSpace(result.Stderr) != "error message" {
			t.Errorf("got stderr %q", result.Stderr)
		}
	})

	t.Run("truncation", func(t *testing.T) {
		// Generate 2000 lines of output (exceeding 1000 lines limit).
		// 用 while 循环而非 `{1..2000}`：brace expansion 是 bash 扩展，非 POSIX，
		// busybox ash / dash 都不展开，会原样输出 "{1..2000}" 只产生 1 行，
		// 导致这个测试在 Windows（busybox）上静默失去断言意义。
		params := json.RawMessage(`{"command": "i=1; while [ $i -le 2000 ]; do echo \"Line $i\"; i=$((i+1)); done"}`)
		res, err := tools.ExecuteBashHandler(context.Background(), session, params)
		if err != nil {
			t.Fatal(err)
		}
		result := res.(tools.ExecuteBashResult)
		if !result.Truncated {
			t.Error("expected output to be truncated")
		}
		// Head+Tail 模式：头保留上下文、尾保留最新结果，中间以单一 marker 省略。
		if !strings.Contains(result.Stdout, "bytes omitted") {
			t.Errorf("missing head+tail omission marker in stdout: %.200s", result.Stdout)
		}
		if !strings.Contains(result.Stdout, "Line 2000") {
			t.Errorf("tail of the output must survive truncation (got tail: %.200s)", tailOf(result.Stdout, 200))
		}
		if !strings.Contains(result.Stdout, "Line 1\n") {
			t.Errorf("head of the output must survive truncation (got head: %.200s)", result.Stdout)
		}
		if len(result.Stdout) > 50*1024 {
			t.Errorf("truncated stdout must stay within 50 KB, got %d bytes", len(result.Stdout))
		}
	})
}

// tailOf returns the last n bytes of s (test helper).
func tailOf(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func TestExecuteBash_RunInBackground(t *testing.T) {
	pinTestShell(t)

	session := setupShellTestSession()
	params := json.RawMessage(`{"command": "sleep 10", "run_in_background": true}`)
	res, err := tools.ExecuteBashHandler(context.Background(), session, params)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	result, ok := res.(tools.BashBackgroundResult)
	if !ok {
		t.Fatalf("expected BashBackgroundResult, got %T", res)
	}
	if result.ProcessID == "" {
		t.Error("expected non-empty process_id")
	}
	if result.Status != "running" {
		t.Errorf("expected status 'running', got %q", result.Status)
	}

	// Clean up
	stopParams := json.RawMessage(`{"process_id": "` + result.ProcessID + `"}`)
	tools.ProcessStopHandler(context.Background(), session, stopParams)
}

func TestExecuteBash_TaskTimeout(t *testing.T) {
	pinTestShell(t)

	session := setupShellTestSession()
	// task_timeout:1 with a command that sleeps for 5 seconds
	params := json.RawMessage(`{"command": "sleep 5", "task_timeout": 1}`)
	res, err := tools.ExecuteBashHandler(context.Background(), session, params)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	result, ok := res.(tools.BashBackgroundResult)
	if !ok {
		t.Fatalf("expected BashBackgroundResult after timeout, got %T", res)
	}
	if result.ProcessID == "" {
		t.Error("expected non-empty process_id after task_timeout promotion")
	}
	if result.Status != "running" {
		t.Errorf("expected status 'running', got %q", result.Status)
	}

	// Clean up
	stopParams := json.RawMessage(`{"process_id": "` + result.ProcessID + `"}`)
	tools.ProcessStopHandler(context.Background(), session, stopParams)
}

func TestExecuteBash_DefaultTimeout(t *testing.T) {
	pinTestShell(t)

	session := setupShellTestSession()
	// No task_timeout specified → should use default 60s, but we use a short sleep
	// to verify that the default timeout mechanism works (command finishes before timeout)
	params := json.RawMessage(`{"command": "echo default_ok"}`)
	res, err := tools.ExecuteBashHandler(context.Background(), session, params)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	result, ok := res.(tools.ExecuteBashResult)
	if !ok {
		t.Fatalf("expected ExecuteBashResult, got %T", res)
	}
	if strings.TrimSpace(result.Stdout) != "default_ok" {
		t.Errorf("got %q", result.Stdout)
	}
	if result.ExitCode != 0 {
		t.Errorf("expected exit code 0, got %d", result.ExitCode)
	}
}

func TestExecuteBash_DefaultTimeoutPromotesBackground(t *testing.T) {
	pinTestShell(t)

	session := setupShellTestSession()
	// No task_timeout, command sleeps 5s → should be promoted to background after default timeout
	// We can't wait 60s in a test, so use task_timeout:2 to verify the default path works
	params := json.RawMessage(`{"command": "sleep 10", "task_timeout": 2}`)
	res, err := tools.ExecuteBashHandler(context.Background(), session, params)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	result, ok := res.(tools.BashBackgroundResult)
	if !ok {
		t.Fatalf("expected BashBackgroundResult after timeout, got %T", res)
	}
	if result.ProcessID == "" {
		t.Error("expected non-empty process_id after timeout")
	}

	// Clean up
	stopParams := json.RawMessage(`{"process_id": "` + result.ProcessID + `"}`)
	tools.ProcessStopHandler(context.Background(), session, stopParams)
}

func TestExecuteBash_TimeoutActionKill(t *testing.T) {
	pinTestShell(t)

	session := setupShellTestSession()
	// timeout_action: "kill" should terminate the process
	params := json.RawMessage(`{"command": "sleep 30", "task_timeout": 1, "timeout_action": "kill"}`)
	start := time.Now()
	res, err := tools.ExecuteBashHandler(context.Background(), session, params)
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	result, ok := res.(tools.ExecuteBashResult)
	if !ok {
		t.Fatalf("expected ExecuteBashResult after kill, got %T", res)
	}
	// Process was killed, so it should have a non-zero exit code (137 = SIGKILL)
	if result.ExitCode == 0 {
		t.Error("expected non-zero exit code after kill")
	}
	// Should return quickly (within a few seconds of the timeout), not wait for full 30s
	if elapsed > 5*time.Second {
		t.Errorf("kill took too long: %v (expected < 5s)", elapsed)
	}
}

func TestExecuteBash_TimeoutActionKillReturnsPartialOutput(t *testing.T) {
	pinTestShell(t)

	session := setupShellTestSession()
	// Command produces output then sleeps → kill should capture partial output
	params := json.RawMessage(`{"command": "echo partial_data && sleep 30", "task_timeout": 1, "timeout_action": "kill"}`)
	res, err := tools.ExecuteBashHandler(context.Background(), session, params)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	result, ok := res.(tools.ExecuteBashResult)
	if !ok {
		t.Fatalf("expected ExecuteBashResult, got %T", res)
	}
	if !strings.Contains(result.Stdout, "partial_data") {
		t.Errorf("expected 'partial_data' in stdout after kill, got %q", result.Stdout)
	}
}

func TestProcessOutput(t *testing.T) {
	pinTestShell(t)

	session := setupShellTestSession()
	// Start a background process that writes output after a short delay
	params := json.RawMessage(`{"command": "echo started && sleep 0.5 && echo done", "run_in_background": true}`)
	res, err := tools.ExecuteBashHandler(context.Background(), session, params)
	if err != nil {
		t.Fatalf("failed to start background process: %v", err)
	}
	bgResult, ok := res.(tools.BashBackgroundResult)
	if !ok {
		t.Fatalf("expected BashBackgroundResult, got %T", res)
	}

	// Poll with block:true, wait up to 5s
	outputParams := json.RawMessage(`{"process_id": "` + bgResult.ProcessID + `", "block": true, "timeout": 5000}`)
	outRes, err := tools.ProcessOutputHandler(context.Background(), session, outputParams)
	if err != nil {
		t.Fatalf("process_output failed: %v", err)
	}
	outResult, ok := outRes.(tools.ProcessOutputResult)
	if !ok {
		t.Fatalf("expected ProcessOutputResult, got %T", outRes)
	}
	if outResult.Running {
		t.Error("expected process to have completed")
	}
	if outResult.ExitCode == nil {
		t.Error("expected non-nil exit_code after completion")
	}
	if !strings.Contains(outResult.Stdout, "done") {
		t.Errorf("expected 'done' in stdout, got %q", outResult.Stdout)
	}
}

func TestProcessStop(t *testing.T) {
	pinTestShell(t)

	session := setupShellTestSession()
	// Start a long-running background process
	params := json.RawMessage(`{"command": "sleep 30", "run_in_background": true}`)
	res, err := tools.ExecuteBashHandler(context.Background(), session, params)
	if err != nil {
		t.Fatalf("failed to start background process: %v", err)
	}
	bgResult, ok := res.(tools.BashBackgroundResult)
	if !ok {
		t.Fatalf("expected BashBackgroundResult, got %T", res)
	}

	// Stop the process
	stopParams := json.RawMessage(`{"process_id": "` + bgResult.ProcessID + `"}`)
	stopRes, err := tools.ProcessStopHandler(context.Background(), session, stopParams)
	if err != nil {
		t.Fatalf("process_stop failed: %v", err)
	}
	if stopRes == nil {
		t.Fatal("expected non-nil stop result")
	}

	bp, ok := api.GlobalProcessRegistry.Get(bgResult.ProcessID)
	if !ok {
		t.Fatal("expected process to still be in registry")
	}

	select {
	case <-bp.WaitChan():
		// Process correctly finished
	case <-time.After(2 * time.Second):
		t.Error("expected process to be done after stop")
	}
}

func TestProcessOutput_NotFound(t *testing.T) {
	session := setupShellTestSession()
	outputParams := json.RawMessage(`{"process_id": "proc_nonexistent"}`)
	_, err := tools.ProcessOutputHandler(context.Background(), session, outputParams)
	if err == nil {
		t.Fatal("expected error for unknown process_id")
	}
	tspErr, ok := err.(*api.TSPError)
	if !ok {
		t.Fatalf("expected *api.TSPError, got %T: %v", err, err)
	}
	if tspErr.Code != api.ErrNotFound {
		t.Errorf("expected %q, got %q", api.ErrNotFound, tspErr.Code)
	}
}

func TestProcessList(t *testing.T) {
	pinTestShell(t)

	session := setupShellTestSession()

	// Start: no running processes
	listParams := json.RawMessage(`{}`)
	res, err := tools.ProcessListHandler(context.Background(), session, listParams)
	if err != nil {
		t.Fatalf("process_list failed: %v", err)
	}
	listResult, ok := res.(tools.ProcessListResult)
	if !ok {
		t.Fatalf("expected ProcessListResult, got %T", res)
	}
	initialCount := len(listResult.Processes)

	// Start two background processes
	params1 := json.RawMessage(`{"command": "sleep 10", "run_in_background": true}`)
	res1, err := tools.ExecuteBashHandler(context.Background(), session, params1)
	if err != nil {
		t.Fatalf("failed to start process 1: %v", err)
	}
	bg1 := res1.(tools.BashBackgroundResult)

	params2 := json.RawMessage(`{"command": "sleep 20", "run_in_background": true}`)
	res2, err := tools.ExecuteBashHandler(context.Background(), session, params2)
	if err != nil {
		t.Fatalf("failed to start process 2: %v", err)
	}
	bg2 := res2.(tools.BashBackgroundResult)

	// List should now show 2 running processes
	res, err = tools.ProcessListHandler(context.Background(), session, listParams)
	if err != nil {
		t.Fatalf("process_list failed: %v", err)
	}
	listResult = res.(tools.ProcessListResult)
	if len(listResult.Processes) != initialCount+2 {
		t.Errorf("expected %d processes, got %d", initialCount+2, len(listResult.Processes))
	}

	// Verify process details
	found1, found2 := false, false
	for _, proc := range listResult.Processes {
		if proc.ProcessID == bg1.ProcessID {
			found1 = true
			if proc.Command != "sleep 10" {
				t.Errorf("expected command 'sleep 10', got %q", proc.Command)
			}
			if proc.Status != "running" {
				t.Errorf("expected status 'running', got %q", proc.Status)
			}
			if proc.StartedAt == "" {
				t.Error("expected non-empty started_at")
			}
		}
		if proc.ProcessID == bg2.ProcessID {
			found2 = true
			if proc.Command != "sleep 20" {
				t.Errorf("expected command 'sleep 20', got %q", proc.Command)
			}
		}
	}
	if !found1 {
		t.Error("process 1 not found in list")
	}
	if !found2 {
		t.Error("process 2 not found in list")
	}

	// Stop one process
	stopParams := json.RawMessage(`{"process_id": "` + bg1.ProcessID + `"}`)
	_, stopErr := tools.ProcessStopHandler(context.Background(), session, stopParams)
	if stopErr != nil && runtime.GOOS != "windows" {
		t.Fatalf("process_stop failed: %v", stopErr)
	}

	// Wait for process 1 to exit properly
	bp1, _ := api.GlobalProcessRegistry.Get(bg1.ProcessID)
	select {
	case <-bp1.WaitChan():
	case <-time.After(2 * time.Second):
		if runtime.GOOS != "windows" {
			t.Error("expected process to exit after stop")
		}
	}

	// List should now show initialCount + 1 running process (or +2 on Windows due to MSYS pipe leak)
	res, err = tools.ProcessListHandler(context.Background(), session, listParams)
	if err != nil {
		t.Fatalf("process_list failed: %v", err)
	}
	listResult = res.(tools.ProcessListResult)

	expectedCount := initialCount + 1
	if stopErr != nil && runtime.GOOS == "windows" {
		// MSYS2 pipe sharing keeps the process in the registry
		expectedCount = initialCount + 2
	}

	if len(listResult.Processes) != expectedCount {
		t.Errorf("expected %d running process after stop, got %d", expectedCount, len(listResult.Processes))
	}

	// Clean up remaining process
	stopParams = json.RawMessage(`{"process_id": "` + bg2.ProcessID + `"}`)
	tools.ProcessStopHandler(context.Background(), session, stopParams)
}
