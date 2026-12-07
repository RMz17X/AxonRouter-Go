package tokensaver

import (
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"
)

func TestGoTestJSONKeepsEveryLineOfAFailedTest(t *testing.T) {
	stream := strings.Join([]string{
		`{"Action":"run","Package":"pkg","Test":"TestA"}`,
		`{"Action":"output","Package":"pkg","Test":"TestA","Output":"=== RUN   TestA\n"}`,
		`{"Action":"output","Package":"pkg","Test":"TestA","Output":"--- FAIL: TestA (0.00s)\n"}`,
		`{"Action":"output","Package":"pkg","Test":"TestA","Output":"    a_test.go:12: boom\n"}`,
		`{"Action":"output","Package":"pkg","Test":"TestA","Output":"    a_test.go:20: and again\n"}`,
		`{"Action":"fail","Package":"pkg","Test":"TestA","Elapsed":0.01}`,
		`{"Action":"output","Package":"pkg","Output":"FAIL\tpkg\t0.1s\n"}`,
		`{"Action":"fail","Package":"pkg","Elapsed":0.1}`,
	}, "\n")

	out := compressGoTestJSON(stream)

	if !strings.Contains(out, "--- FAIL: TestA (0.00s)") {
		t.Errorf("the failure header is gone:\n%s", out)
	}
	if !strings.Contains(out, "a_test.go:12: boom") {
		t.Errorf("the first failure line is gone:\n%s", out)
	}
	if !strings.Contains(out, "a_test.go:20: and again") {
		t.Errorf("the second failure line is gone:\n%s", out)
	}
	if !strings.Contains(out, "1 passed") && !strings.Contains(out, "1 failed") {
		t.Errorf("the summary counts are gone:\n%s", out)
	}
	if strings.Contains(out, `"Action"`) {
		t.Errorf("the raw event stream survived:\n%s", out)
	}
}

// Upstream caps a failure at five lines. This port keeps every line, because
// the trace is what the model needs to fix the failure.
func TestGoTestJSONDoesNotCapAFailureTrace(t *testing.T) {
	lines := []string{`{"Action":"run","Package":"pkg","Test":"TestA"}`}
	for i := 1; i <= 12; i++ {
		lines = append(lines, fmt.Sprintf(
			`{"Action":"output","Package":"pkg","Test":"TestA","Output":"    a_test.go:%d: detail %d\n"}`, i, i))
	}
	lines = append(lines, `{"Action":"fail","Package":"pkg","Test":"TestA","Elapsed":0.01}`)

	out := compressGoTestJSON(strings.Join(lines, "\n"))

	for i := 1; i <= 12; i++ {
		if !strings.Contains(out, fmt.Sprintf("a_test.go:%d: detail %d", i, i)) {
			t.Fatalf("failure line %d was dropped:\n%s", i, out)
		}
	}
}

// A passing test's output is the bulk of a green run and none of it is
// actionable.
func TestGoTestJSONDropsPassingTestOutput(t *testing.T) {
	stream := strings.Join([]string{
		`{"Action":"run","Package":"pkg","Test":"TestOK"}`,
		`{"Action":"output","Package":"pkg","Test":"TestOK","Output":"=== RUN   TestOK\n"}`,
		`{"Action":"output","Package":"pkg","Test":"TestOK","Output":"    --- PASS: TestOK (0.00s)\n"}`,
		`{"Action":"pass","Package":"pkg","Test":"TestOK","Elapsed":0.01}`,
		`{"Action":"output","Package":"pkg","Output":"ok\tpkg\t0.1s\n"}`,
		`{"Action":"pass","Package":"pkg","Elapsed":0.1}`,
	}, "\n")

	out := compressGoTestJSON(stream)

	if strings.Contains(out, "=== RUN") {
		t.Errorf("the passing test's output survived:\n%s", out)
	}
	if !strings.Contains(out, "1 passed") {
		t.Errorf("the pass count is missing:\n%s", out)
	}
}

// A stream that is not a test stream is returned untouched. Replacing a JSON
// document that merely looks like an event stream would corrupt it.
func TestGoTestJSONLeavesOtherJSONAlone(t *testing.T) {
	for _, input := range []string{
		`{"status":"ok","items":[1,2,3]}`,
		`{"hello":"world"}`,
		"not json at all",
		`{"Action":"unknown","Package":"pkg"}`,
	} {
		if out := compressGoTestJSON(input); out != input {
			t.Errorf("compressGoTestJSON(%q) = %q, want unchanged", input, out)
		}
	}
}

// A stream with nothing to summarise is kept: replacing a green run with a
// summary is a rewrite the agent did not ask for.
func TestGoTestJSONKeepsAStreamWithNoResults(t *testing.T) {
	stream := `{"Action":"run","Package":"pkg"}`
	if out := compressGoTestJSON(stream); out != stream {
		t.Errorf("compressGoTestJSON() = %q, want unchanged", out)
	}
}

// The whole request path: a bash result carrying a `go test -json` stream
// must come back as a failure report.
//
// This is the shape that reached the generic json-output filter, which kept
// only the lines naming a status, an error or a message. The event stream
// came through as JSON fragments with the "run" events dropped.
func TestGoTestJSONSurvivesTheRequestPath(t *testing.T) {
	stream := goTestJSONStream(t)

	body := map[string]any{
		"model": "test-model",
		"messages": []any{
			map[string]any{
				"role": "assistant",
				"tool_calls": []any{
					map[string]any{
						"id":   "call_1",
						"type": "function",
						"function": map[string]any{
							"name":      "bash",
							"arguments": `{"command":"go test -json ./..."}`,
						},
					},
				},
			},
			map[string]any{
				"role":         "tool",
				"tool_call_id": "call_1",
				"name":         "bash",
				"content":      stream,
			},
		},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}

	out, changed, _, _ := ProcessRequestMessages(raw, RTKConfig{}, "", true, false, false)
	if !changed {
		t.Fatalf("the stream was not compressed: %s", out)
	}
	for _, want := range []string{"--- FAIL: TestA (0.00s)", "a_test.go:12: boom", "1 failed"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the request path lost %q:\n%s", want, out)
		}
	}
}

// A payload below the compression floor is left alone, the same as every other
// tool result. Upstream's floor is the same number
// (open-sse/rtk/constants.js, MIN_COMPRESS_SIZE = 500).
func TestGoTestJSONBelowTheCompressionFloorIsLeftAlone(t *testing.T) {
	stream := `{"Action":"run","Package":"pkg","Test":"TestA"}`
	if len(stream) >= MinCompressSize {
		t.Fatalf("the fixture is %d bytes, which is not below the %d-byte floor", len(stream), MinCompressSize)
	}

	body := toolResultRequest("bash", stream)
	out, changed, _, _ := ProcessRequestMessages(body, RTKConfig{}, "", true, false, false)
	if changed {
		t.Errorf("a payload below the floor was rewritten: %s", out)
	}
}

// goTestJSONStream builds a `go test -json` stream that is over the
// compression floor, with a passing test and a failing one.
func goTestJSONStream(t *testing.T) string {
	t.Helper()
	lines := []string{
		`{"Action":"run","Package":"pkg","Test":"TestPass"}`,
		`{"Action":"output","Package":"pkg","Test":"TestPass","Output":"=== RUN   TestPass\n"}`,
		`{"Action":"output","Package":"pkg","Test":"TestPass","Output":"    --- PASS: TestPass (0.00s)\n"}`,
		`{"Action":"pass","Package":"pkg","Test":"TestPass","Elapsed":0.01}`,
		`{"Action":"run","Package":"pkg","Test":"TestA"}`,
		`{"Action":"output","Package":"pkg","Test":"TestA","Output":"=== RUN   TestA\n"}`,
		`{"Action":"output","Package":"pkg","Test":"TestA","Output":"--- FAIL: TestA (0.00s)\n"}`,
		`{"Action":"output","Package":"pkg","Test":"TestA","Output":"    a_test.go:12: boom\n"}`,
		`{"Action":"fail","Package":"pkg","Test":"TestA","Elapsed":0.01}`,
		`{"Action":"output","Package":"pkg","Output":"FAIL\tpkg\t0.1s\n"}`,
		`{"Action":"fail","Package":"pkg","Elapsed":0.1}`,
	}
	stream := strings.Join(lines, "\n")
	if len(stream) < MinCompressSize {
		t.Fatalf("the fixture is %d bytes, which is below the %d-byte floor", len(stream), MinCompressSize)
	}
	return stream
}

// The normalisation strips the escapes a progress bar leaves behind and keeps
// the last segment of a carriage-return redraw.
