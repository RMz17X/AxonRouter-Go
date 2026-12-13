package executor

import (
	"testing"

	dto "github.com/prometheus/client_model/go"

	"axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/observ"
)

// The helpers the narration budget tests need.
//
// The exhaustion has to be visible in ops, and "visible" means two different
// things: a LINE an operator reads in the console, and a NUMBER they alert
// on. Both are pinned here, through the same public surfaces the lane uses.

// lebrelCaptureConsole runs fn and returns the console lines it produced.
//
// The console buffer is cleared first and read after, so the lines belong to
// this call and not to whatever ran before it in the same binary.
func lebrelCaptureConsole(t *testing.T, fn func()) []string {
	t.Helper()
	log.ClearConsoleLogs()
	fn()
	entries := log.ConsoleEntries()
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		lines = append(lines, entry.Line)
	}
	return lines
}

// lebrelNarrationCount returns the number of narration outcomes counted so
// far for one outcome label.
//
// Only the named series is summed. The whole family moves on every
// narration, so a count over it would pass even when the exhaustion was
// never recorded — and the exhaustion is the one an operator alerts on.
func lebrelNarrationCount(t *testing.T, outcome string) float64 {
	t.Helper()
	families, err := observ.Default().Registry().Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	total := 0.0
	for _, family := range families {
		if family.GetName() != "router_tool_narrations_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			if !lebrelNarrationHasLabel(metric, "outcome", outcome) {
				continue
			}
			if metric.Counter != nil {
				total += metric.Counter.GetValue()
			}
		}
	}
	return total
}

// lebrelNarrationHasLabel reports whether a metric carries a label with the
// given name and value.
//
// The series is matched as a whole and added ONCE. Matching inside the
// label loop would add the counter once per matching label, which is
// correct today — there is one outcome label per series — and wrong the
// day a second label of the same name appears.
func lebrelNarrationHasLabel(metric *dto.Metric, name, value string) bool {
	for _, label := range metric.GetLabel() {
		if label.GetName() == name && label.GetValue() == value {
			return true
		}
	}
	return false
}

// lebrelNarrationReasonCount returns the number of narration outcomes
// counted so far for one reason label.
//
// The reason says WHY a reprompt could not run. It is a separate counter
// because the outcome alone does not answer the operator's question: the
// production death of 2026-12-13 was a "failed" outcome, and the graph
// could not say which of the three causes it was.
func lebrelNarrationReasonCount(t *testing.T, reason string) float64 {
	t.Helper()
	families, err := observ.Default().Registry().Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	total := 0.0
	for _, family := range families {
		if family.GetName() != "router_tool_narrations_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			if !lebrelNarrationHasLabel(metric, "reason", reason) {
				continue
			}
			if metric.Counter != nil {
				total += metric.Counter.GetValue()
			}
		}
	}
	return total
}
