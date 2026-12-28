package unit_test

// process_output 的 block 等待必须监听 ctx.Done()：对正在长阻塞等待的
// process_output 发 cancel，要**立即**以 operation/cancelled 返回，
// 而不是等轮询片到头（最长 60s）或子进程自己结束。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"gTSP/src/api"
	"gTSP/src/tools"
)

// blockCall 在后台跑一次 block:true 的 process_output，返回结果通道。
func blockCall(session api.Session, ctx context.Context, params map[string]interface{}) <-chan error {
	raw, _ := json.Marshal(params)
	done := make(chan error, 1)
	go func() {
		_, err := tools.ProcessOutputHandler(ctx, session, raw)
		done <- err
	}()
	return done
}

func assertCancelledPromptly(t *testing.T, cancel context.CancelFunc, done <-chan error, cancelAt time.Duration) {
	t.Helper()
	time.Sleep(cancelAt)
	cancelAtTime := time.Now()
	cancel()

	select {
	case err := <-done:
		elapsed := time.Since(cancelAtTime)
		if elapsed > time.Second {
			t.Fatalf("process_output 在 cancel 后 %v 才返回（应立即返回，不能等轮询片/进程结束）", elapsed)
		}
		if err == nil {
			t.Fatalf("cancel 后应返回 operation/cancelled 错误，实际 err=nil")
		}
		var tspErr *api.TSPError
		if !errors.As(err, &tspErr) || tspErr.Code != api.ErrOperationCancelled {
			t.Fatalf("期望 operation/cancelled，实际 %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("cancel 后 process_output 超过 3s 仍未返回")
	}
}

// TestProcessOutputBlockWaitCancelIsPrompt 主进程还活着（等待 WaitChan 的分支）。
func TestProcessOutputBlockWaitCancelIsPrompt(t *testing.T) {
	pinTestShell(t)
	session := setupShellTestSession()
	id := startBackground(t, session, "sleep 30")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := blockCall(session, ctx, map[string]interface{}{
		"process_id": id, "block": true, "timeout": 30000,
	})
	assertCancelledPromptly(t, cancel, done, 200*time.Millisecond)
}

// TestProcessOutputBlockWaitCancelDuringLeftoverPoll 主进程已退出、但有存活后代
// （走 time.Sleep 轮询 leftover 的分支）时，cancel 同样要立即返回。
func TestProcessOutputBlockWaitCancelDuringLeftoverPoll(t *testing.T) {
	pinTestShell(t)
	session := setupShellTestSession()

	raw, err := json.Marshal(map[string]interface{}{
		"command": "sleep 25 & echo handed_over",
		"timeout": 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := tools.ExecuteBashHandler(context.Background(), session, raw)
	if err != nil {
		t.Fatalf("execute_bash failed: %v", err)
	}
	handover, ok := res.(tools.ExecuteBashResult)
	if !ok || handover.ProcessID == "" {
		t.Fatalf("expected a handover result with process_id, got %T", res)
	}
	t.Cleanup(func() {
		_, _ = tools.ProcessStopHandler(context.Background(), session, json.RawMessage(fmt.Sprintf(`{"process_id":%q}`, handover.ProcessID)))
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := blockCall(session, ctx, map[string]interface{}{
		"process_id": handover.ProcessID, "block": true, "timeout": 30000,
	})
	assertCancelledPromptly(t, cancel, done, 200*time.Millisecond)
}
