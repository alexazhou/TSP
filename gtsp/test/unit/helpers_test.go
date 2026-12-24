package unit_test

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// lastProtocolMessage returns the last non-accepted, non-event JSON line from stdout.
func lastProtocolMessage(raw []byte) ([]byte, error) {
	lines := bytes.Split(raw, []byte("\n"))
	var last []byte
	for _, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var peek struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(line, &peek); err != nil {
			return nil, err
		}
		if peek.Type == "accepted" || peek.Type == "event" {
			continue
		}
		last = line
	}
	if last == nil {
		return nil, fmt.Errorf("no final response in %q", raw)
	}
	return last, nil
}
