package unit_test

import (
	"context"
	"encoding/json"
	"errors"
	"gTSP/src/api"
	"gTSP/src/tools"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestGrepSearch_GlobPatterns(t *testing.T) {
	tmpDir := t.TempDir()

	files := map[string]string{
		"a.ts":              "const preferredTeamId = 1;\n",
		"b.vue":             "const preferredTeamId = 2;\n",
		"c.txt":             "const preferredTeamId = 3;\n",
		"d.{ts,vue}":        "const preferredTeamId = 4;\n",
		"pkg/sub/deep.go":   "package sub\nconst preferredTeamId = 5\n",
		"src/app.ts":        "const preferredTeamId = 6;\n",
		"src/nested/sub.ts": "const preferredTeamId = 7;\n",
		"other/mod.ts":      "const preferredTeamId = 8;\n",
	}

	for rel, content := range files {
		full := filepath.Join(tmpDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	session := setupTestSession(tmpDir)

	runGrep := func(t *testing.T, p tools.GrepSearchParams) ([]string, error) {
		t.Helper()
		p.Path = tmpDir
		p.Pattern = "preferredTeamId"
		p.FixedStrings = true
		raw, _ := json.Marshal(p)
		res, err := tools.GrepSearchHandler(context.Background(), session, raw)
		if err != nil {
			return nil, err
		}
		out := res.(tools.GrepSearchResult)
		got := make([]string, 0, len(out.Matches))
		for _, m := range out.Matches {
			got = append(got, filepath.ToSlash(m.FilePath))
		}
		sort.Strings(got)
		return got, nil
	}

	t.Run("include brace expansion", func(t *testing.T) {
		got, err := runGrep(t, tools.GrepSearchParams{IncludePattern: "*.{ts,vue}"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"a.ts", "b.vue", "other/mod.ts", "src/app.ts", "src/nested/sub.ts"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("include filename pattern still matches subdirectories", func(t *testing.T) {
		got, err := runGrep(t, tools.GrepSearchParams{IncludePattern: "*.go"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"pkg/sub/deep.go"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("include double star path pattern", func(t *testing.T) {
		got, err := runGrep(t, tools.GrepSearchParams{IncludePattern: "**/*.ts"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"a.ts", "other/mod.ts", "src/app.ts", "src/nested/sub.ts"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("include dir prefix pattern", func(t *testing.T) {
		got, err := runGrep(t, tools.GrepSearchParams{IncludePattern: "src/**"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"src/app.ts", "src/nested/sub.ts"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("exclude brace expansion", func(t *testing.T) {
		got, err := runGrep(t, tools.GrepSearchParams{ExcludePattern: "*.{ts,vue}"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"c.txt", "d.{ts,vue}", "pkg/sub/deep.go"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("exclude dir prefix pattern", func(t *testing.T) {
		got, err := runGrep(t, tools.GrepSearchParams{
			IncludePattern: "**/*.ts",
			ExcludePattern: "src/**",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"a.ts", "other/mod.ts"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("invalid include_pattern returns ErrInvalidParams", func(t *testing.T) {
		_, err := runGrep(t, tools.GrepSearchParams{IncludePattern: "["})
		if err == nil {
			t.Fatal("expected error for invalid include_pattern, got nil")
		}
		var tspErr *api.TSPError
		if !errors.As(err, &tspErr) || tspErr.Code != api.ErrInvalidParams {
			t.Fatalf("expected ErrInvalidParams, got %v", err)
		}
		if !strings.Contains(tspErr.Message, "include_pattern") {
			t.Errorf("expected error message to mention include_pattern, got %q", tspErr.Message)
		}
	})

	t.Run("invalid exclude_pattern returns ErrInvalidParams", func(t *testing.T) {
		_, err := runGrep(t, tools.GrepSearchParams{ExcludePattern: "["})
		if err == nil {
			t.Fatal("expected error for invalid exclude_pattern, got nil")
		}
		var tspErr *api.TSPError
		if !errors.As(err, &tspErr) || tspErr.Code != api.ErrInvalidParams {
			t.Fatalf("expected ErrInvalidParams, got %v", err)
		}
		if !strings.Contains(tspErr.Message, "exclude_pattern") {
			t.Errorf("expected error message to mention exclude_pattern, got %q", tspErr.Message)
		}
	})
}

func TestGrepSearch_Context(t *testing.T) {
	tmpDir := t.TempDir()
	content := strings.Join([]string{
		"line 1 MATCH",
		"line 2",
		"line 3",
		"line 4 MATCH",
		"line 5",
		"line 6",
		"line 7 MATCH",
	}, "\n")
	if err := os.WriteFile(filepath.Join(tmpDir, "sample.txt"), []byte(content), 0644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	session := setupTestSession(tmpDir)

	t.Run("context=2 includes surrounding lines without out-of-bounds padding", func(t *testing.T) {
		raw, _ := json.Marshal(tools.GrepSearchParams{
			Path:         tmpDir,
			Pattern:      "MATCH",
			FixedStrings: true,
			Context:      2,
		})
		res, err := tools.GrepSearchHandler(context.Background(), session, raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		matches := res.(tools.GrepSearchResult).Matches
		if len(matches) != 3 {
			t.Fatalf("expected 3 matches, got %d", len(matches))
		}

		want0 := []string{"line 1 MATCH", "line 2", "line 3"}
		if !reflect.DeepEqual(matches[0].Context, want0) {
			t.Errorf("match 0 context = %v, want %v", matches[0].Context, want0)
		}

		want1 := []string{"line 2", "line 3", "line 4 MATCH", "line 5", "line 6"}
		if !reflect.DeepEqual(matches[1].Context, want1) {
			t.Errorf("match 1 context = %v, want %v", matches[1].Context, want1)
		}

		want2 := []string{"line 5", "line 6", "line 7 MATCH"}
		if !reflect.DeepEqual(matches[2].Context, want2) {
			t.Errorf("match 2 context = %v, want %v", matches[2].Context, want2)
		}
	})

	t.Run("context=2 with max_matches_per_file still populates trailing context", func(t *testing.T) {
		raw, _ := json.Marshal(tools.GrepSearchParams{
			Path:              tmpDir,
			Pattern:           "MATCH",
			FixedStrings:      true,
			Context:           2,
			MaxMatchesPerFile: 1,
		})
		res, err := tools.GrepSearchHandler(context.Background(), session, raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		matches := res.(tools.GrepSearchResult).Matches
		if len(matches) != 1 {
			t.Fatalf("expected 1 match, got %d", len(matches))
		}
		want0 := []string{"line 1 MATCH", "line 2", "line 3"}
		if !reflect.DeepEqual(matches[0].Context, want0) {
			t.Errorf("match 0 context = %v, want %v", matches[0].Context, want0)
		}
	})

	t.Run("context omitted or 0 omits context field in JSON", func(t *testing.T) {
		raw, _ := json.Marshal(tools.GrepSearchParams{
			Path:         tmpDir,
			Pattern:      "MATCH",
			FixedStrings: true,
		})
		res, err := tools.GrepSearchHandler(context.Background(), session, raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		encoded, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("marshal result: %v", err)
		}
		if strings.Contains(string(encoded), `"context"`) {
			t.Errorf("expected context field to be omitted when context=0, got %s", string(encoded))
		}
	})
}

func TestListDir_IgnorePatternsGlob(t *testing.T) {
	tmpDir := t.TempDir()
	for _, rel := range []string{"a.ts", "b.vue", "c.txt"} {
		if err := os.WriteFile(filepath.Join(tmpDir, rel), []byte("x"), 0644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	session := setupTestSession(tmpDir)

	t.Run("ignore_patterns supports brace expansion", func(t *testing.T) {
		raw, _ := json.Marshal(tools.ListDirParams{
			Path:           tmpDir,
			IgnorePatterns: []string{"*.{ts,vue}"},
		})
		res, err := tools.ListDirHandler(context.Background(), session, raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		items := res.(tools.ListDirResult).Items
		if len(items) != 1 || items[0].Path != "c.txt" {
			t.Errorf("expected only c.txt, got %+v", items)
		}
	})

	t.Run("invalid ignore_patterns returns ErrInvalidParams", func(t *testing.T) {
		raw, _ := json.Marshal(tools.ListDirParams{
			Path:           tmpDir,
			IgnorePatterns: []string{"["},
		})
		_, err := tools.ListDirHandler(context.Background(), session, raw)
		var tspErr *api.TSPError
		if !errors.As(err, &tspErr) || tspErr.Code != api.ErrInvalidParams {
			t.Fatalf("expected ErrInvalidParams, got %v", err)
		}
	})
}
