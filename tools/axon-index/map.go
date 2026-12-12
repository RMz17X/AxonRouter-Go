package main

import (
	"fmt"
	"sort"
	"strings"
)

// RepoMap prints a compact tree: directory -> files -> top symbols.
// It is the "understand the repo" view an agent reads before diving in.
func printMap(ix *Index, prefix string, maxFiles int) {
	byDir := map[string][]Chunk{}
	for _, c := range ix.Chunks {
		dir := dirOf(c.Path)
		byDir[dir] = append(byDir[dir], c)
	}
	dirs := make([]string, 0, len(byDir))
	for d := range byDir {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		if prefix != "" && !strings.HasPrefix(d, prefix) {
			continue
		}
		chunks := byDir[d]
		files := map[string]int{}
		syms := map[string]bool{}
		for _, c := range chunks {
			files[c.Path]++
			syms[c.Name] = true
		}
		fmt.Printf("%s/  (%d files, %d symbols)\n", d, len(files), len(syms))
		// List files in this dir, most symbols first.
		type fc struct {
			path string
			n    int
		}
		var list []fc
		for p, n := range files {
			list = append(list, fc{p, n})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].n > list[j].n })
		if maxFiles > 0 && len(list) > maxFiles {
			list = list[:maxFiles]
		}
		for _, f := range list {
			names := []string{}
			for _, c := range chunks {
				if c.Path == f.path && (c.Kind == "func" || c.Kind == "method" || c.Kind == "struct" || c.Kind == "type") {
					names = append(names, c.Name)
				}
			}
			sort.Strings(names)
			if len(names) > 8 {
				names = append(names[:8], "...")
			}
			fmt.Printf("  %s (%d) %s\n", f.path, f.n, strings.Join(names, ", "))
		}
	}
}

func printStats(ix *Index) {
	byKind := map[string]int{}
	byDir := map[string]int{}
	for _, c := range ix.Chunks {
		byKind[c.Kind]++
		byDir[dirOf(c.Path)]++
	}
	fmt.Printf("commit: %s  built: %s\n", ix.Commit, ix.BuiltAt)
	fmt.Printf("files: %d  chunks: %d\n", len(ix.Files), len(ix.Chunks))
	fmt.Printf("by kind:\n")
	for _, k := range sortedKeys(byKind) {
		fmt.Printf("  %-10s %d\n", k, byKind[k])
	}
	fmt.Printf("top dirs:\n")
	type dc struct {
		dir string
		n   int
	}
	var list []dc
	for d, n := range byDir {
		list = append(list, dc{d, n})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].n > list[j].n })
	for i, d := range list {
		if i >= 15 {
			break
		}
		fmt.Printf("  %-40s %d\n", d.dir, d.n)
	}
}
