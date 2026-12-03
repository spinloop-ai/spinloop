package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

// A wrapped line is the terminal's own break: hard at the column, wide
// clusters whole on the next row, and a line the pane can hold arriving as
// the single row it always was.
func TestDashWrapLines(t *testing.T) {
	cases := []struct {
		name  string
		line  string
		width int
		want  []string
	}{
		{"fits as one row", "short", 10, []string{"short"}},
		{"exact multiple", "abcdefgh", 4, []string{"abcd", "efgh"}},
		{"remainder row", "abcdefghij", 4, []string{"abcd", "efgh", "ij"}},
		{"wide cluster moves whole", "a漢b", 2, []string{"a", "漢", "b"}},
		{"empty line stays a row", "", 10, []string{""}},
		{"zero width draws the line whole", "漢漢", 0, []string{"漢漢"}},
		{"pane narrower than one wide glyph", "漢漢", 1, []string{"漢漢"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := dashWrapLines(tc.line, tc.width)
			if len(got) != len(tc.want) {
				t.Fatalf("rows = %q, want %q", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("rows = %q, want %q", got, tc.want)
				}
			}
		})
	}
}

// Nothing is lost or duplicated across the break: the rows reassemble the
// line exactly.
func TestDashWrapLinesLosesNothing(t *testing.T) {
	line := strings.Repeat("漢x", 60)
	rows := dashWrapLines(line, 7)
	if strings.Join(rows, "") != line {
		t.Errorf("rejoining the rows did not recover the line:\n%q", rows)
	}
}

// Off is today's clip: one row per line, cut at the pane's width.
func TestDashLogRowsClippedVersusWrapped(t *testing.T) {
	lines := []string{strings.Repeat("x", 10), "y"}

	wrapped := dashLogRows(lines, 4, true)
	if len(wrapped) != 4 || wrapped[0] != "xxxx" || wrapped[3] != "y" {
		t.Errorf("wrapped rows = %q", wrapped)
	}

	clipped := dashLogRows(lines, 4, false)
	if len(clipped) != 2 || clipped[0] != "xxxx" || clipped[1] != "y" {
		t.Errorf("clipped rows = %q", clipped)
	}
}

// Tabs are expanded before the pane measures them: a tab counts as zero
// cells, so a line of tab-separated output would otherwise measure far
// shorter than the terminal draws it and wrap at the wrong column.
func TestDashExpandTabs(t *testing.T) {
	cases := []struct {
		name string
		line string
		want string
	}{
		{"no tab is unchanged", "short line", "short line"},
		{"tab after three cells", "abc\td", "abc     d"},
		{"tab at a stop", "abcdefgh\td", "abcdefgh        d"},
		{"tab after a tab", "abc\t\td", "abc             d"},
		{"escape sequences are left alone", "\x1b[31m\tx\x1b[0m", "\x1b[31m        x\x1b[0m"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := expandTabs(tc.line); got != tc.want {
				t.Errorf("expandTabs(%q) = %q, want %q", tc.line, got, tc.want)
			}
		})
	}
}

// A wrapped line of tab-separated output wraps at the column the terminal
// draws it at: every row fits, and the rows reassemble the line.
func TestDashLogRowsWrapsTabSeparatedLine(t *testing.T) {
	line := "REPORT RequestId: a90ee822\tDuration: 1.46 ms\tBilled Duration: 2 ms\tMemory Size: 512 MB\tMax Memory Used: 53 MB"
	rows := dashLogRows([]string{line}, 30, true)
	if len(rows) < 2 {
		t.Fatalf("expected a wrapped line, got %q", rows)
	}
	for _, row := range rows {
		if lipgloss.Width(row) > 30 {
			t.Errorf("a row overflows the pane: %q (width %d)", row, lipgloss.Width(row))
		}
	}
	// The rows reassemble the expanded line — only tabs became spaces.
	joined := strings.Join(rows, "")
	if joined != expandTabs(line) {
		t.Errorf("rows do not reassemble the line: %q vs %q", joined, expandTabs(line))
	}
}
