// Package main implements axon-index, a fast local context indexer for the
// AxonRouter-Go repository.
//
// Design (see README.md): one chunk per symbol, BM25 lexical search over an
// in-memory inverted index, and 1-hop call-graph expansion for context.
// Standard library only, no cgo, no new go.mod dependency, so the gateway's
// CGO_ENABLED=0 portability guarantee (§4.F) is untouched.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Chunk is one retrievable unit: one Go func/method/type, one TS/Svelte
// export, or one Markdown section.
type Chunk struct {
	ID        string   `json:"id"`
	Path      string   `json:"path"`
	Kind      string   `json:"kind"` // func, method, type, const, var, export, component, doc
	Name      string   `json:"name"`
	Package   string   `json:"package"`
	Signature string   `json:"signature"`
	Start     int      `json:"start"`
	End       int      `json:"end"`
	Text      string   `json:"text"`
	Calls     []string `json:"calls,omitempty"`
	Imports   []string `json:"imports,omitempty"`
	Tags      []string `json:"tags,omitempty"`
}

// FileRec tracks one indexed file for incremental re-indexing.
type FileRec struct {
	Path    string `json:"path"`
	Hash    string `json:"hash"`
	Chunks  int    `json:"chunks"`
	ModTime string `json:"mod_time"`
}

// Index is the on-disk store: .axon-index/index.json at the repo root.
type Index struct {
	Root    string             `json:"root"`
	Commit  string             `json:"commit"`
	BuiltAt string             `json:"built_at"`
	Files   map[string]FileRec `json:"files"`
	Chunks  []Chunk            `json:"chunks"`
}

var (
	// skipDirs are never walked: generated, vendored, or machine-local trees.
	skipDirs = map[string]bool{
		".git": true, ".worktrees": true, ".axon-index": true,
		"node_modules": true, "dist": true, "vendor": true,
		".demo": true, "data": true, ".smoke-data": true,
	}
	skipExts = map[string]bool{
		".png": true, ".jpg": true, ".jpeg": true, ".ico": true,
		".svg": true, ".woff": true, ".woff2": true, ".ttf": true,
		".mp4": true, ".br": true, ".gz": true, ".map": true,
		".lock": true, ".sum": true,
	}
	nonWord = regexp.MustCompile(`[^a-z0-9]+`)
	// apiPath finds route literals like /api/keys or /v1/chat/completions.
	apiPath = regexp.MustCompile(`"/(v1|api)/[a-z0-9/_\-\{\}]*"`)
)

func fileHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n// ... [truncated]"
}

// tokenize splits identifiers and prose into searchable tokens: lowercase,
// camelCase and snake_case aware, so "autoDetectSmartPools" matches
// "smart", "pools", "auto", "detect", and "autodetectsmartpools".
func tokenize(s string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	runes := []rune(s)
	prevUpper, prevLower := false, false
	for i, r := range runes {
		switch {
		case unicode.IsUpper(r):
			// Camel boundary: lower->Upper splits ("auto|Detect"), and
			// an acronym run splits before its last letter when a new
			// word starts ("SSE|Copy", "HTTP|Client").
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if cur.Len() > 0 && (prevLower || (prevUpper && nextLower)) {
				flush()
			}
			cur.WriteRune(unicode.ToLower(r))
			prevUpper, prevLower = true, false
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			cur.WriteRune(unicode.ToLower(r))
			prevUpper, prevLower = false, true
		default:
			flush()
			prevUpper, prevLower = false, false
		}
	}
	flush()
	// Drop 1-char noise, keep the joined form too for exact-name hits.
	kept := out[:0]
	for _, t := range out {
		if len(t) >= 2 {
			kept = append(kept, t)
		}
	}
	joined := strings.Join(out, "")
	if len(joined) >= 3 && joined != "" {
		kept = append(kept, joined)
	}
	return kept
}

func (ix *Index) save(path string) error {
	ix.BuiltAt = time.Now().Format(time.RFC3339)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("mkdir index dir: %w", err)
	}
	b, err := json.Marshal(ix)
	if err != nil {
		return fmt.Errorf("marshal index: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return fmt.Errorf("write index tmp: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename index: %w", err)
	}
	return nil
}

func loadIndex(path string) (*Index, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ix Index
	if err := json.Unmarshal(b, &ix); err != nil {
		return nil, fmt.Errorf("parse index: %w", err)
	}
	if ix.Files == nil {
		ix.Files = map[string]FileRec{}
	}
	return &ix, nil
}

func chunkID(path, kind, name string, start int) string {
	return fmt.Sprintf("%s#%s:%s:%d", path, kind, name, start)
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
