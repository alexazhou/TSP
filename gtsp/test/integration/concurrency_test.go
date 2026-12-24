package integration_test

import (
	"context"
	"bytes"
	"encoding/json"
	"gTSP/src/api"
	"gTSP/src/tools"
	"io"
	"strings"
	"testing"
	"time"
)

func readFinalResponse(t *testing.T, ch <-chan []byte, timeout time.Duration) api.Response {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case data := <-ch:
			var resp api.Response
			if err := json.Unmarshal(data, &resp); err != nil {
				t.Fatalf("unmarshal: %v (%s)", err, data)
			}
			if resp.Type == "accepted" || resp.Type == "event" {
				continue
			}
			return resp
		case <-deadline:
			t.Fatal("Timeout waiting for final response")
			return api.Response{}
		}
	}
}

type mockWriter struct {
	responses chan []byte
}

func (m *mockWriter) Write(p []byte) (n int, err error) {
	// Split by newline if multiple responses are written
	lines := strings.Split(string(p), "\n")
	for _, line := range lines {
		if len(strings.TrimSpace(line)) > 0 {
			m.responses <- []byte(line)
		}
	}
	return len(p), nil
}

// initDispatcher initializes a dispatcher synchronously using a throwaway client
func initDispatcher(d *api.Dispatcher, s api.Session) {
	var buf bytes.Buffer
	client := api.NewStdioClient(nil, &buf)
	d.HandleRequest(s, client, []byte(`{"operation_id":"_init","method":"initialize","input":{"protocolVersion":"0.3"}}`))
}

func TestDispatcher_Concurrency(t *testing.T) {
	reader, writer := io.Pipe()
	mockStdout := &mockWriter{responses: make(chan []byte, 10)}
	dispatcher := api.NewDispatcher()
	session := api.NewSession()
	stdioClient := api.NewStdioClient(reader, mockStdout)

	// Register a slow tool and a fast tool
	dispatcher.Register("slow_tool", func(_ context.Context, s api.Session, params json.RawMessage) (interface{}, error) {
		time.Sleep(500 * time.Millisecond)
		return map[string]string{"result": "slow_done"}, nil
	})
	dispatcher.Register("fast_tool", func(_ context.Context, s api.Session, params json.RawMessage) (interface{}, error) {
		return map[string]string{"result": "fast_done"}, nil
	})

	// Initialize before starting ServeStdio
	initDispatcher(dispatcher, session)

	// Start dispatcher in a goroutine
	go dispatcher.ServeStdio(session, stdioClient)

	// Send slow request then fast request immediately
	go func() {
		writer.Write([]byte(`{"operation_id": "slow", "method": "tool", "tool": "slow_tool", "input": {}}` + "\n"))
		time.Sleep(50 * time.Millisecond) // Ensure order in stdin
		writer.Write([]byte(`{"operation_id": "fast", "method": "tool", "tool": "fast_tool", "input": {}}` + "\n"))
		time.Sleep(100 * time.Millisecond)
		writer.Close()
	}()

	var firstID string
	var secondID string

	// Collect first response
	resp := readFinalResponse(t, mockStdout.responses, 1*time.Second)
	firstID = resp.OperationID

	// Collect second response
	resp2 := readFinalResponse(t, mockStdout.responses, 1*time.Second)
	secondID = resp2.OperationID

	// In a serial model, "slow" would be first.
	// In a concurrent model, "fast" should be first because "slow" takes 500ms.
	if firstID != "fast" {
		t.Errorf("Expected 'fast' to complete first, but got %q first", firstID)
	}
	if secondID != "slow" {
		t.Errorf("Expected 'slow' to complete second, but got %q second", secondID)
	}
}

func TestExecuteBash_Concurrency(t *testing.T) {
	reader, writer := io.Pipe()
	mockStdout := &mockWriter{responses: make(chan []byte, 10)}
	dispatcher := api.NewDispatcher()
	session := api.NewSession()
	stdioClient := api.NewStdioClient(reader, mockStdout)

	// Register real bash tool
	tools.RegisterAll(dispatcher)

	// Initialize before starting ServeStdio
	initDispatcher(dispatcher, session)

	go dispatcher.ServeStdio(session, stdioClient)

	// Send a long sleep and a quick echo
	go func() {
		writer.Write([]byte(`{"operation_id": "bash_slow", "method": "tool", "tool": "execute_bash", "input": {"command": "sleep 0.5"}}` + "\n"))
		time.Sleep(50 * time.Millisecond)
		writer.Write([]byte(`{"operation_id": "bash_fast", "method": "tool", "tool": "execute_bash", "input": {"command": "echo fast"}}` + "\n"))
		time.Sleep(100 * time.Millisecond)
		writer.Close()
	}()

	// We expect bash_fast to return its result while bash_slow is still sleeping
	var firstID string

	resp := readFinalResponse(t, mockStdout.responses, 1*time.Second)
	firstID = resp.OperationID

	if firstID != "bash_fast" {
		t.Errorf("Expected bash_fast to finish first, but got %q", firstID)
	}
}
