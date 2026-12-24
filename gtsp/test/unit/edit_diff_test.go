package unit_test

import (
	"context"
	"encoding/json"
	"gTSP/src/api"
	"gTSP/src/tools"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEditDiffExtend(t *testing.T) {
	session := setupTestSession(os.TempDir())
	session.SetPathRules([]api.PathRule{{Action: "allow", Path: "/"}}, []api.PathRule{{Action: "allow", Path: "/"}})

	t.Run("single replace unified diff", func(t *testing.T) {
		tmpFile, err := os.CreateTemp("", "edit-diff-single-*.txt")
		if err != nil {
			t.Fatal(err)
		}
		tmpFile.Close()
		defer os.Remove(tmpFile.Name())

		content := strings.Join([]string{
			"line 1", "line 2", "line 3", "line 4",
			"target old",
			"line 6", "line 7", "line 8", "line 9",
		}, "\n") + "\n"
		if err := os.WriteFile(tmpFile.Name(), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}

		slashPath := filepath.ToSlash(tmpFile.Name())
		params, _ := json.Marshal(map[string]any{
			"file_path":  slashPath,
			"old_string": "target old",
			"new_string": "target new",
		})
		rawRes, err := tools.EditHandler(context.Background(), session, params)
		if err != nil {
			t.Fatal(err)
		}

		b, err := json.Marshal(rawRes)
		if err != nil {
			t.Fatal(err)
		}
		var decoded struct {
			FilePath string `json:"file_path"`
			Status   string `json:"status"`
			Message  string `json:"message"`
			Extend   *struct {
				Diff          string `json:"diff"`
				DiffTruncated bool   `json:"diff_truncated"`
			} `json:"__extend"`
		}
		if err := json.Unmarshal(b, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.Extend == nil {
			t.Fatal("expected __extend to be present")
		}
		if decoded.Extend.DiffTruncated {
			t.Fatal("did not expect diff_truncated to be true")
		}
		diff := decoded.Extend.Diff
		if !strings.Contains(diff, "--- a/"+slashPath+"\n+++ b/"+slashPath+"\n") {
			t.Errorf("missing unified diff header:\n%s", diff)
		}
		if !strings.Contains(diff, "@@ -2,7 +2,7 @@\n") {
			t.Errorf("unexpected hunk header:\n%s", diff)
		}
		if !strings.Contains(diff, "-target old\n+target new\n") {
			t.Errorf("missing replaced lines:\n%s", diff)
		}
		if strings.Contains(diff, "line 1") || strings.Contains(diff, "line 9") {
			t.Errorf("expected only 3 lines of context, got:\n%s", diff)
		}
	})

	t.Run("allow_multiple produces separate hunks", func(t *testing.T) {
		tmpFile, err := os.CreateTemp("", "edit-diff-multi-*.txt")
		if err != nil {
			t.Fatal(err)
		}
		tmpFile.Close()
		defer os.Remove(tmpFile.Name())

		var lines []string
		for i := 1; i <= 20; i++ {
			if i == 2 || i == 18 {
				lines = append(lines, "old_val")
			} else {
				lines = append(lines, "keep")
			}
		}
		if err := os.WriteFile(tmpFile.Name(), []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
			t.Fatal(err)
		}

		params, _ := json.Marshal(map[string]any{
			"file_path":      filepath.ToSlash(tmpFile.Name()),
			"old_string":     "old_val",
			"new_string":     "new_val",
			"allow_multiple": true,
		})
		rawRes, err := tools.EditHandler(context.Background(), session, params)
		if err != nil {
			t.Fatal(err)
		}
		res := rawRes.(tools.EditResult)
		if res.Extend == nil {
			t.Fatal("expected __extend")
		}
		if got := strings.Count(res.Extend.Diff, "@@ "); got != 2 {
			t.Errorf("expected 2 hunks, got %d:\n%s", got, res.Extend.Diff)
		}
	})

	t.Run("CRLF and BOM stripped cleanly from diff", func(t *testing.T) {
		tmpFile, err := os.CreateTemp("", "edit-diff-crlf-*.txt")
		if err != nil {
			t.Fatal(err)
		}
		tmpFile.Close()
		defer os.Remove(tmpFile.Name())

		raw := "\xef\xbb\xbffirst\r\nsecond\r\nthird\r\n"
		if err := os.WriteFile(tmpFile.Name(), []byte(raw), 0644); err != nil {
			t.Fatal(err)
		}

		params, _ := json.Marshal(map[string]any{
			"file_path":  filepath.ToSlash(tmpFile.Name()),
			"old_string": "second",
			"new_string": "updated",
		})
		rawRes, err := tools.EditHandler(context.Background(), session, params)
		if err != nil {
			t.Fatal(err)
		}
		res := rawRes.(tools.EditResult)
		if res.Extend == nil {
			t.Fatal("expected __extend")
		}
		if strings.Contains(res.Extend.Diff, "\r") || strings.Contains(res.Extend.Diff, "\ufeff") {
			t.Errorf("diff should not contain CR or BOM: %q", res.Extend.Diff)
		}
		if !strings.Contains(res.Extend.Diff, "-second\n+updated\n") {
			t.Errorf("unexpected diff:\n%s", res.Extend.Diff)
		}
	})

	t.Run("large diff is truncated", func(t *testing.T) {
		tmpFile, err := os.CreateTemp("", "edit-diff-large-*.txt")
		if err != nil {
			t.Fatal(err)
		}
		tmpFile.Close()
		defer os.Remove(tmpFile.Name())

		var lines []string
		for i := 0; i < 1500; i++ {
			lines = append(lines, "marker_"+strings.Repeat("x", 60))
		}
		if err := os.WriteFile(tmpFile.Name(), []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
			t.Fatal(err)
		}

		params, _ := json.Marshal(map[string]any{
			"file_path":      filepath.ToSlash(tmpFile.Name()),
			"old_string":     "marker_",
			"new_string":     "changed_",
			"allow_multiple": true,
		})
		rawRes, err := tools.EditHandler(context.Background(), session, params)
		if err != nil {
			t.Fatal(err)
		}
		res := rawRes.(tools.EditResult)
		if res.Extend == nil {
			t.Fatal("expected __extend")
		}
		if !res.Extend.DiffTruncated {
			t.Error("expected diff_truncated=true for >64KB diff")
		}
		if len(res.Extend.Diff) > 64*1024 {
			t.Errorf("expected diff <= 64KB, got %d bytes", len(res.Extend.Diff))
		}
	})
}
