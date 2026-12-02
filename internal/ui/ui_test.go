package ui

import (
	"bytes"
	"strings"
	"testing"
)

func TestPrintBoxExactWidthUnicodeAndASCII(t *testing.T) {
	for _, ascii := range []bool{false, true} {
		SetASCII(ascii)
		var buf bytes.Buffer
		PrintBox(&buf, "标题 Title（测试）", [][]string{
			{"行1: English + 中文对齐测试"},
			{"行2: 1234567890"},
		})
		lines := strings.Split(strings.Trim(buf.String(), "\n"), "\n")
		if len(lines) < 5 {
			t.Fatalf("unexpected box lines: %d", len(lines))
		}
		wantW := DisplayWidth(lines[0])
		for i, l := range lines {
			if got := DisplayWidth(l); got != wantW {
				t.Errorf("ascii=%v line %d width=%d, want %d: %q", ascii, i, got, wantW, l)
			}
		}
		if ascii && (strings.Contains(buf.String(), "┌") || strings.Contains(buf.String(), "│")) {
			t.Errorf("ASCII mode emitted Unicode box chars:\n%s", buf.String())
		}
	}
	ResetASCII()
}
