package main

import (
	"strings"
	"testing"
)

func TestTokenize(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []string
	}{
		{name: "camelCase splits", input: "autoDetectSmartPools", want: []string{"auto", "detect", "smart", "pools"}},
		{name: "snake_case splits", input: "free_pi_token", want: []string{"free", "pi", "token"}},
		{name: "single chars dropped", input: "a/b", want: []string{}},
		{name: "acronym kept as one token", input: "SSECopy", want: []string{"sse", "copy"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tokenize(tt.input)
			// tokenize also appends the joined form; check the split
			// tokens are present, in order, at the front.
			if len(got) < len(tt.want) {
				t.Fatalf("tokenize(%q) = %v, want at least %v", tt.input, got, tt.want)
			}
			for i, w := range tt.want {
				if got[i] != w {
					t.Fatalf("tokenize(%q) = %v, want %v", tt.input, got, tt.want)
				}
			}
		})
	}
}

func TestSearchFindsExactSymbolFirst(t *testing.T) {
	ix := &Index{Files: map[string]FileRec{}, Chunks: []Chunk{
		{ID: "a.go#func:foo:1", Path: "a.go", Kind: "func", Name: "foo", Signature: "foo()", Start: 1, End: 2, Text: "func foo() {}"},
		{ID: "b.go#func:bar:1", Path: "b.go", Kind: "func", Name: "autoDetectSmartPools", Signature: "autoDetectSmartPools(models []string)", Start: 10, End: 20, Text: "func autoDetectSmartPools(models []string) { return nil }"},
		{ID: "c.go#func:baz:1", Path: "c.go", Kind: "func", Name: "baz", Signature: "baz()", Start: 1, End: 2, Text: "func baz() { // mentions autoDetectSmartPools in a comment }"},
	}}
	s := NewSearcher(ix)
	results := s.Search("autoDetectSmartPools", 3)
	if len(results) == 0 {
		t.Fatal("Search returned no results")
	}
	if results[0].Chunk.Name != "autoDetectSmartPools" {
		t.Fatalf("top hit = %q, want autoDetectSmartPools", results[0].Chunk.Name)
	}
	if !strings.Contains(results[0].Chunk.Path, "b.go") {
		t.Fatalf("top hit path = %q, want b.go", results[0].Chunk.Path)
	}
}

func TestCallersFindsCallers(t *testing.T) {
	ix := &Index{Files: map[string]FileRec{}, Chunks: []Chunk{
		{ID: "a.go#func:callee:1", Path: "a.go", Kind: "func", Name: "callee", Start: 1, End: 2, Text: "func callee() {}"},
		{ID: "b.go#func:caller:1", Path: "b.go", Kind: "func", Name: "caller", Start: 1, End: 5, Text: "func caller() { callee() }", Calls: []string{"callee"}},
	}}
	s := NewSearcher(ix)
	callers := s.Callers("callee")
	if len(callers) != 1 || callers[0].Name != "caller" {
		t.Fatalf("Callers(callee) = %v, want [caller]", callers)
	}
}
