package tokensaver

import (
	"encoding/json/v2"
	"strings"
	"testing"
)

func TestReaderToolsAreProtected(t *testing.T) {
	for _, name := range []string{
		"read", "read_file", "readfile", "read_file_v2", "view", "view_file",
		"Read", "READ_FILE", "READ_FILE_V2", "View_File",
	} {
		if !isProtectedTool(name) {
			t.Errorf("isProtectedTool(%q) = false, want true", name)
		}
	}
}

// The reader's content is the shape the git-status filter rewrites, so a
// protected reader is proven on that shape: before the fix, this content came
// back rewritten.
func TestProtectedReaderKeepsItsContentByteForByte(t *testing.T) {
	content := strings.Repeat("On branch main\nnothing to commit, working tree clean\n", 30)

	for _, tool := range []string{"read", "read_file", "readfile", "read_file_v2", "view", "view_file"} {
		t.Run(tool, func(t *testing.T) {
			body := toolResultRequest(tool, content)
			out, changed, _, _ := ProcessRequestMessages(body, RTKConfig{}, "", true, false, false)
			if changed {
				t.Fatalf("ProcessRequestMessages() rewrote a %s result: %s", tool, out)
			}
		})
	}
}

// A tool that is not a reader is still compressed: the protection is a
// targeted exception, not an allowlist. A bash result that carries the same
// content is rewritten by the git-status filter, which drops the explanatory
// lines and keeps the branch line.
func TestNonReaderToolIsStillCompressed(t *testing.T) {
	content := strings.Repeat("On branch main\nnothing to commit, working tree clean\n", 30)

	body := toolResultRequest("bash", content)
	out, changed, _, _ := ProcessRequestMessages(body, RTKConfig{}, "", true, false, false)
	if !changed {
		t.Fatal("ProcessRequestMessages() did not rewrite a bash result")
	}
	if strings.Contains(string(out), "nothing to commit") {
		t.Errorf("the bash result still carries the lines the filter drops: %s", out)
	}
}

// toolResultRequest builds an OpenAI Chat Completions body with one tool call
// and its result, so the tool name reaches the compression path the way a real
// request carries it.
func toolResultRequest(tool, content string) []byte {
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
							"name":      tool,
							"arguments": `{"file_path":"/tmp/a.txt"}`,
						},
					},
				},
			},
			map[string]any{
				"role":         "tool",
				"tool_call_id": "call_1",
				"name":         tool,
				"content":      content,
			},
		},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return raw
}

// The `go test -json` stream is a test stream, and the failure output is the
// part a model needs. The generic json-output filter used to claim it and
// keep only the lines naming a status, an error or a message.
