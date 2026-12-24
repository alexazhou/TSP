package unit_test

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"gTSP/src/api"
)

func TestToolAcceptedThenResult(t *testing.T) {
	stdout := &bytes.Buffer{}
	dispatcher := api.NewDispatcher()
	client := api.NewStdioClient(nil, stdout)
	session := api.NewSession()

	dispatcher.Register("echo", func(_ context.Context, _ api.Session, params json.RawMessage) (interface{}, error) {
		return map[string]string{"ok": "1"}, nil
	})
	dispatcher.HandleRequest(session, client, []byte(`{"operation_id":"0","method":"initialize","input":{"protocolVersion":"0.3"}}`))
	stdout.Reset()

	dispatcher.HandleRequest(session, client, []byte(`{"operation_id":"a1","method":"tool","tool":"echo","input":{}}`))

	lines := bytes.Split(bytes.TrimSpace(stdout.Bytes()), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("want accepted+result, got %d lines: %s", len(lines), stdout.Bytes())
	}
	var accepted api.AcceptedResponse
	if err := json.Unmarshal(lines[0], &accepted); err != nil {
		t.Fatalf("accepted: %v", err)
	}
	if accepted.Type != "accepted" || accepted.OperationID != "a1" {
		t.Fatalf("bad accepted: %+v", accepted)
	}
	var result api.Response
	if err := json.Unmarshal(lines[1], &result); err != nil {
		t.Fatalf("result: %v", err)
	}
	if result.Type != "result" || result.OperationID != "a1" {
		t.Fatalf("bad result: %+v", result)
	}
}

func TestCancelInFlightTool(t *testing.T) {
	stdout := &bytes.Buffer{}
	dispatcher := api.NewDispatcher()
	client := api.NewStdioClient(nil, stdout)
	session := api.NewSession()

	started := make(chan struct{})
	dispatcher.Register("slow", func(ctx context.Context, _ api.Session, _ json.RawMessage) (interface{}, error) {
		close(started)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return map[string]string{"status": "too_late"}, nil
		}
	})
	dispatcher.HandleRequest(session, client, []byte(`{"operation_id":"0","method":"initialize","input":{"protocolVersion":"0.3"}}`))
	stdout.Reset()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		dispatcher.HandleRequest(session, client, []byte(`{"operation_id":"slow1","method":"tool","tool":"slow","input":{}}`))
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("slow tool did not start")
	}

	// Wait until accepted is written
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if bytes.Contains(stdout.Bytes(), []byte(`"type":"accepted"`)) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	dispatcher.HandleRequest(session, client, []byte(`{"operation_id":"c1","method":"cancel","input":{"target_operation_id":"slow1"}}`))
	wg.Wait()

	final, err := lastProtocolMessage(stdout.Bytes())
	if err != nil {
		t.Fatalf("%v (%s)", err, stdout.Bytes())
	}
	// last message should be the cancelled tool error (cancel result may come before or after)
	var sawCancelResult, sawCancelled bool
	for _, line := range bytes.Split(stdout.Bytes(), []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var env struct {
			OperationID string `json:"operation_id"`
			Type        string `json:"type"`
			Code        string `json:"code"`
		}
		_ = json.Unmarshal(line, &env)
		if env.OperationID == "c1" && env.Type == "result" {
			sawCancelResult = true
		}
		if env.OperationID == "slow1" && env.Type == "error" && env.Code == api.ErrOperationCancelled {
			sawCancelled = true
		}
	}
	if !sawCancelResult {
		t.Fatalf("missing cancel result in %s", stdout.Bytes())
	}
	if !sawCancelled {
		t.Fatalf("missing operation/cancelled for slow1 in %s (last=%s)", stdout.Bytes(), final)
	}
}

func TestInvalidParamsSkipsAccepted(t *testing.T) {
	stdout := &bytes.Buffer{}
	dispatcher := api.NewDispatcher()
	client := api.NewStdioClient(nil, stdout)
	session := api.NewSession()
	_ = dispatcher.RegisterWithSchema("needs_name", func(_ context.Context, _ api.Session, _ json.RawMessage) (interface{}, error) {
		t.Fatal("handler should not run")
		return nil, nil
	}, api.ToolDefinition{
		Name: "needs_name",
		InputSchema: map[string]interface{}{
			"type":                 "object",
			"properties":           map[string]interface{}{"name": map[string]interface{}{"type": "string"}},
			"required":             []string{"name"},
			"additionalProperties": false,
		},
	})
	dispatcher.HandleRequest(session, client, []byte(`{"operation_id":"0","method":"initialize","input":{"protocolVersion":"0.3"}}`))
	stdout.Reset()

	dispatcher.HandleRequest(session, client, []byte(`{"operation_id":"bad","method":"tool","tool":"needs_name","input":{}}`))
	if bytes.Contains(stdout.Bytes(), []byte(`"type":"accepted"`)) {
		t.Fatalf("accepted must not be sent on validation failure: %s", stdout.Bytes())
	}
	var errResp api.ErrorResponse
	if err := json.Unmarshal(stdout.Bytes(), &errResp); err != nil {
		t.Fatalf("unmarshal: %v (%s)", err, stdout.Bytes())
	}
	if errResp.Type != "error" || errResp.Code != api.ErrInvalidParams {
		t.Fatalf("want invalid_params error, got %+v", errResp)
	}
}
