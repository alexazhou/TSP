package tools

import (
	"bufio"
	"fmt"
	"math/rand"
	"regexp"
	"regexp/syntax"
	"strings"
	"testing"
)

func scanAll(t *testing.T, content string, p GrepSearchParams) []scannedLine {
	t.Helper()
	var prog *syntax.Prog
	if !p.FixedStrings {
		var err error
		prog, err = compileLineProg(p.Pattern, p.CaseSensitive)
		if err != nil {
			t.Fatal(err)
		}
	}
	// 用很小的块，强制跨块。
	ls := newLineScanner(bufio.NewReaderSize(strings.NewReader(content), 16), p, prog)
	var out []scannedLine
	for {
		line, ok, err := ls.next()
		if !ok {
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		out = append(out, line)
	}
}

func refMatch(line string, p GrepSearchParams) bool {
	if p.FixedStrings {
		if p.CaseSensitive {
			return strings.Contains(line, p.Pattern)
		}
		return strings.Contains(strings.ToLower(line), strings.ToLower(p.Pattern))
	}
	pat := p.Pattern
	if !p.CaseSensitive {
		pat = "(?i)" + pat
	}
	return regexp.MustCompile(pat).MatchString(line)
}

func refLines(content string) []string {
	if content == "" {
		return nil
	}
	parts := strings.Split(content, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	for i, s := range parts {
		parts[i] = strings.TrimSuffix(s, "\r")
	}
	return parts
}

func TestStreamScannerMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	alphabet := []string{"a", "b", "A", "B", " ", "_", "中", "É", "é", "K", "\r", "\xff", "\xc3", "x"}
	patterns := []GrepSearchParams{
		{Pattern: "ab", FixedStrings: true, CaseSensitive: true},
		{Pattern: "ab", FixedStrings: true},
		{Pattern: "AB", FixedStrings: true},
		{Pattern: "k", FixedStrings: true},
		{Pattern: "é", FixedStrings: true},
		{Pattern: "中a", FixedStrings: true},
		{Pattern: "\xff", FixedStrings: true, CaseSensitive: true},
		{Pattern: "\xff", FixedStrings: true},
		{Pattern: "", FixedStrings: true},
		{Pattern: "a.b"},
		{Pattern: "a.b", CaseSensitive: true},
		{Pattern: "^ab"},
		{Pattern: "ab$"},
		{Pattern: "^$"},
		{Pattern: "\\bAB\\b"},
		{Pattern: "\\Bab"},
		{Pattern: "(a|bb)+x?"},
		{Pattern: "a{2,3}b"},
		{Pattern: "[^a]"},
		{Pattern: "\\p{Han}"},
		{Pattern: "(?m)^b"},
		{Pattern: "x*"},
		{Pattern: "$"},
		{Pattern: "\\Aab|b\\z"},
		{Pattern: "é+"},
		{Pattern: "(?i)É"},
	}
	for iter := 0; iter < 400; iter++ {
		var b strings.Builder
		n := rng.Intn(120)
		for i := 0; i < n; i++ {
			if rng.Intn(12) == 0 {
				b.WriteString("\n")
				continue
			}
			b.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		if rng.Intn(2) == 0 {
			b.WriteString("\n")
		}
		content := b.String()
		wantLines := refLines(content)
		for _, p := range patterns {
			got := scanAll(t, content, p)
			if len(got) != len(wantLines) {
				t.Fatalf("content %q: got %d lines, want %d", content, len(got), len(wantLines))
			}
			for i, line := range wantLines {
				want := refMatch(line, p)
				if got[i].matched != want {
					t.Fatalf("pattern %+v line %q: matched=%v want %v", p, line, got[i].matched, want)
				}
				if len([]rune(line)) <= maxLineRunes && got[i].text != line {
					t.Fatalf("line %q text %q", line, got[i].text)
				}
			}
		}
	}
	fmt.Println("ok")
}
