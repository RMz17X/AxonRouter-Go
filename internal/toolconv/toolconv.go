// Package toolconv renders the text convention that the lanes without a
// tools parameter use to carry tool calls and tool results.
//
// Two of the gateway's upstream protocols accept a single prompt string and
// no message array: lebrel.ai's encrypted chat endpoint and deepseek.ai's
// web endpoint. A tool call therefore has to travel as PROMPT TEXT, and the
// two lanes have to teach the model the same reading of that text — a model
// that learned one spelling cannot read the other.
//
// The convention is three parts:
//
//   - a recorded call reads "[called <name> with <arguments>]";
//   - a tool result reads "Tool result (<name>) <text>";
//   - the call comes BEFORE its result, so the transcript reads as the
//     sequence the model actually performed.
//
// The spelling lives here, in one place, because the two lanes are the only
// places that render it and a drift between them would be invisible: each
// lane's own tests would still pass, and the model would read a result with
// no cause and call the same tool again.
//
// The lanes also teach this spelling to the model in their tool prompt
// (see deepSeekRenderTools), so the rendering and the instruction stay one
// convention rather than two.
package toolconv

import "strings"

// Call is one recorded tool call.
type Call struct {
	// ID is the call's identifier, the one a tool result refers back to.
	ID string
	// Name is the tool the call invoked.
	Name string
	// Arguments is the call's arguments as text: the JSON the client sent,
	// unquoted when the client sent a string and verbatim when it sent an
	// object.
	Arguments string
}

// RenderCall renders one recorded call as the line the tool prompt names.
//
// A call without arguments renders without the "with" clause: the arguments
// are optional, and "with " followed by nothing would read as a truncated
// call.
//
// A call without a name renders as nothing. The name is what identifies the
// tool, and a call the model cannot name is a call it cannot have made.
func RenderCall(name, arguments string) string {
	if name == "" {
		return ""
	}
	line := "[called " + name
	if arguments != "" {
		line += " with " + arguments
	}
	return line + "]"
}

// RenderCalls renders every recorded call, one call per line.
//
// The calls keep the order the model made them in: a model that asked for
// three things reads them back in that order, and a client that runs them in
// order gets the same order.
func RenderCalls(calls []Call) string {
	lines := make([]string, 0, len(calls))
	for _, call := range calls {
		line := RenderCall(call.Name, call.Arguments)
		if line == "" {
			continue
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}

// ResultPrefix opens the line a tool result renders as.
//
// The spelling lives here because the lanes that READ the convention have to
// recognise it: a lane that decides "the client just sent me a tool result"
// cannot grep for a string this package writes in a different place. So the
// prefix and the renderer are one fact, kept in one file.
const ResultPrefix = "Tool result ("

// RenderResult renders one tool result as the line the tool prompt names.
//
// The name says which tool produced the text. A result whose name is unknown
// is labelled "tool", because a result with no label is indistinguishable
// from an ordinary user turn and the model then has no way to know it is
// looking at data it fetched.
//
// An empty result still renders: "Tool result (read)" is a fact — the tool
// returned nothing — and dropping it would lose the difference between "the
// tool returned nothing" and "the tool was never called".
func RenderResult(name, text string) string {
	if name == "" {
		name = "tool"
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return ResultPrefix + name + ")"
	}
	return ResultPrefix + name + ") " + text
}

// IsResult reports whether the text is a rendered tool result.
//
// It is the read side of the same convention: a caller that needs to know
// "is this turn carrying tool output?" asks here rather than repeating the
// spelling.
func IsResult(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), ResultPrefix)
}
