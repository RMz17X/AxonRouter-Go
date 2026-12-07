package tokensaver

import (
	"regexp"
	"strings"
)

// The normalisation stage of upstream's RTK proxy: the inert part that turns a
// tool result into the text a terminal would have shown.
//
// Upstream added it in `feat(rtk): add upstream-safe normalization and exempt
// Read results` (open-sse/rtk/index.js, `normalizeToolResult`). It does three
// things:
//
//   - strips the ANSI CSI and OSC escape sequences a progress bar or a
//     coloured build leaves in the captured output;
//   - keeps only the final segment of a carriage-return progress redraw, since
//     that is the only part that was ever displayed;
//   - trims the trailing blanks of every line.
//
// Two rules decide when it runs, and both matter:
//
//   - it runs only for a tool whose name is known. An unknown tool could be a
//     reader under another name, and rewriting a reader's output makes the
//     agent's next Edit miss its `old_string`.
//   - it never runs for a reader. Upstream exempts every Read result from
//     every transform, and this port keeps that exemption.
//
// The result is only kept when it is not longer than the input, so the stage
// can never make a payload bigger.

// normalizeMinChars is upstream's NORMALIZE_MIN_CHARS: a shorter payload is
// left alone, because stripping escapes from a two-line snippet is noise.
const normalizeMinChars = 400

var (
	// reAnsiCSI matches an ANSI CSI escape sequence.
	reAnsiCSI = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	// reAnsiOSC matches an ANSI OSC escape sequence, terminated by BEL or by
	// the string terminator.
	reAnsiOSC = regexp.MustCompile(`\x1b\][\s\S]*?(?:\x07|\x1b\\)`)
)

// normalizeToolResult normalises a tool result the way upstream's proxy does.
//
// A payload shorter than normalizeMinChars, or one that the normalisation
// would not shrink, is returned unchanged.
func normalizeToolResult(text string) string {
	if len(text) < normalizeMinChars {
		return text
	}
	out := text
	if strings.Contains(out, "\x1b") {
		out = reAnsiOSC.ReplaceAllString(out, "")
		out = reAnsiCSI.ReplaceAllString(out, "")
	}
	out = normalizeResultLines(out)
	// Never hand back something longer than the original.
	if len(out) >= len(text) {
		return text
	}
	return out
}

// normalizeResultLines keeps the final segment of every carriage-return
// redraw and trims the trailing blanks of each line.
//
// A CRLF's trailing "\r" is a line ending, not a redraw, so it is dropped
// before the last "\r" is looked for.
func normalizeResultLines(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = normalizeResultLine(line)
	}
	return strings.Join(lines, "\n")
}

// normalizeResultLine reduces one line to what a terminal would display.
func normalizeResultLine(line string) string {
	if strings.HasSuffix(line, "\r") {
		line = strings.TrimSuffix(line, "\r")
	}
	if idx := strings.LastIndex(line, "\r"); idx >= 0 {
		line = line[idx+1:]
	}
	return strings.TrimRight(line, " \t")
}
