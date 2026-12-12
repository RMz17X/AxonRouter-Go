package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// indexable reports whether a repo-relative path should be indexed.
func indexable(rel string) bool {
	// CHANGELOG.md is 30k lines of release history: it drowns code hits
	// in every search. Current changes live in .changes/ fragments
	// (AGENTS.md §7.6); the changelog is history, not context.
	if rel == "CHANGELOG.md" {
		return false
	}
	parts := strings.Split(rel, "/")
	for _, p := range parts {
		if skipDirs[p] {
			return false
		}
	}
	if skipExts[filepath.Ext(rel)] {
		return false
	}
	switch filepath.Ext(rel) {
	case ".go", ".ts", ".js", ".svelte", ".md":
		return true
	}
	return false
}

// parseAny dispatches one file to the right parser.
func parseAny(root, rel string, src []byte) ([]Chunk, error) {
	switch filepath.Ext(rel) {
	case ".go":
		return parseGoFile(root, rel, src)
	case ".ts", ".js", ".svelte":
		return parseFrontFile(rel, src), nil
	case ".md":
		// Only top-level and docs/wiki Markdown: README-style context.
		// Deep Markdown (node_modules etc.) is already excluded by walk.
		if strings.Count(rel, "/") > 2 && !strings.HasPrefix(rel, "docs/") && !strings.HasPrefix(rel, "wiki/") {
			return nil, nil
		}
		return parseDocFile(rel, src), nil
	}
	return nil, nil
}

// buildIndex walks the repo and (re)builds the index incrementally:
// unchanged files (same sha) keep their old chunks.
func buildIndex(root string, prev *Index) (*Index, error) {
	ix := &Index{
		Root:  root,
		Files: map[string]FileRec{},
	}
	if prev != nil {
		ix.Files = prev.Files
	}
	// Keep old chunks for unchanged files, keyed by path.
	kept := map[string][]Chunk{}
	if prev != nil {
		for _, c := range prev.Chunks {
			kept[c.Path] = append(kept[c.Path], c)
		}
	}
	seen := map[string]bool{}
	var parseErrs []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if !indexable(rel) {
			return nil
		}
		seen[rel] = true
		src, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		hash := fileHash(src)
		if prev != nil {
			if old, ok := prev.Files[rel]; ok && old.Hash == hash {
				ix.Files[rel] = old
				ix.Chunks = append(ix.Chunks, kept[rel]...)
				return nil
			}
		}
		chunks, err := parseAny(root, rel, src)
		if err != nil {
			parseErrs = append(parseErrs, err.Error())
			return nil
		}
		info, _ := d.Info()
		ix.Files[rel] = FileRec{Path: rel, Hash: hash, Chunks: len(chunks), ModTime: info.ModTime().Format("2006-01-02")}
		ix.Chunks = append(ix.Chunks, chunks...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Drop deleted files.
	for rel := range ix.Files {
		if !seen[rel] {
			delete(ix.Files, rel)
		}
	}
	sort.Slice(ix.Chunks, func(i, j int) bool {
		if ix.Chunks[i].Path != ix.Chunks[j].Path {
			return ix.Chunks[i].Path < ix.Chunks[j].Path
		}
		return ix.Chunks[i].Start < ix.Chunks[j].Start
	})
	// Reassign stable IDs after sort (IDs embed path+line, so unchanged).
	if out, err := exec.Command("git", "-C", root, "rev-parse", "--short", "HEAD").Output(); err == nil {
		ix.Commit = strings.TrimSpace(string(out))
	}
	if len(parseErrs) > 0 {
		fmt.Fprintf(os.Stderr, "index: %d files failed to parse (skipped):\n", len(parseErrs))
		for _, e := range parseErrs[:min(10, len(parseErrs))] {
			fmt.Fprintf(os.Stderr, "  %s\n", e)
		}
	}
	return ix, nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
