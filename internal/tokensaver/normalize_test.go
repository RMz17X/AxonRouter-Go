package tokensaver

import (
	"strings"
	"testing"
)

func TestNormalizeToolResultStripsEscapesAndRedraws(t *testing.T) {
	input := strings.Repeat("building...\r", 30) + "\x1b[32mdone\x1b[0m   \n" +
		strings.Repeat("x", 500)

	out := normalizeToolResult(input)

	if strings.Contains(out, "\x1b") {
		t.Errorf("the ANSI escapes survived:\n%q", out)
	}
	if strings.Contains(out, "building...") {
		t.Errorf("the progress redraw survived:\n%q", out)
	}
	if !strings.Contains(out, "done") {
		t.Errorf("the final segment was lost:\n%q", out)
	}
	if strings.Contains(out, "done   ") {
		t.Errorf("the trailing blanks survived:\n%q", out)
	}
}

// A CRLF's trailing "\r" is a line ending, not a redraw.
func TestNormalizeToolResultKeepsCRLFLines(t *testing.T) {
	input := strings.Repeat("line\r\n", 100)

	out := normalizeToolResult(input)

	if strings.Contains(out, "\r") {
		t.Errorf("the CR survived:\n%q", out)
	}
	if !strings.Contains(out, "line") {
		t.Errorf("the content was lost:\n%q", out)
	}
}

// A payload shorter than the floor is left alone: stripping escapes from a
// two-line snippet is noise.
func TestNormalizeToolResultLeavesShortPayloadsAlone(t *testing.T) {
	input := "\x1b[32mshort\x1b[0m"
	if out := normalizeToolResult(input); out != input {
		t.Errorf("normalizeToolResult() = %q, want unchanged", out)
	}
}

// The normalisation never makes a payload bigger.
func TestNormalizeToolResultNeverGrowsThePayload(t *testing.T) {
	input := strings.Repeat("plain text line\n", 50)
	if out := normalizeToolResult(input); len(out) > len(input) {
		t.Errorf("normalizeToolResult() grew the payload from %d to %d bytes", len(input), len(out))
	}
}

// A reader's result is never normalised: the escapes and the redraws are part
// of the bytes on disk.
func TestReaderResultIsNotNormalised(t *testing.T) {
	content := "\x1b[31mred\x1b[0m" + strings.Repeat("line\n", 100)

	body := toolResultRequest("read_file", content)
	out, changed, _, _ := ProcessRequestMessages(body, RTKConfig{}, "", true, false, false)
	if changed {
		t.Fatalf("a reader's result was rewritten: %s", out)
	}
}
