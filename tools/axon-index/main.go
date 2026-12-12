// Command axon-index builds and queries a local context index for
// AxonRouter-Go. Run it from the repo root:
//
//	go run ./tools/axon-index index
//	go run ./tools/axon-index search "rate limit sign in"
//	go run ./tools/axon-index context autoDetectSmartPools
//	go run ./tools/axon-index map internal/proxy
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func usage() {
	fmt.Fprintf(os.Stderr, `axon-index - fast local context index for AxonRouter-Go

Usage:
  axon-index index [--root .]              build / rebuild .axon-index/index.json (incremental)
  axon-index search <query> [-n 10]        BM25 search over symbols, docs, routes
  axon-index symbol <name>                 exact / substring symbol lookup
  axon-index context <symbol>              symbol + callers + callees + same-file neighbours
  axon-index map [prefix]                  repo map: dirs, files, top symbols
  axon-index stats                          index stats
`)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	rootFlag := flag.String("root", ".", "repo root")
	nFlag := flag.Int("n", 10, "max results")
	// Parse flags that may appear after the subcommand.
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	fs.StringVar(rootFlag, "root", ".", "repo root")
	fs.IntVar(nFlag, "n", 10, "max results")
	_ = fs.Parse(os.Args[2:])
	args := fs.Args()
	cmd := os.Args[1]

	root, err := filepath.Abs(*rootFlag)
	if err != nil {
		fatal(err)
	}
	indexPath := filepath.Join(root, ".axon-index", "index.json")

	switch cmd {
	case "index":
		prev, _ := loadIndex(indexPath)
		ix, err := buildIndex(root, prev)
		if err != nil {
			fatal(err)
		}
		if err := ix.save(indexPath); err != nil {
			fatal(err)
		}
		fmt.Printf("indexed %d files, %d chunks -> %s (commit %s)\n",
			len(ix.Files), len(ix.Chunks), indexPath, ix.Commit)
	case "stats":
		ix := mustLoad(root, indexPath)
		printStats(ix)
	case "map":
		ix := mustLoad(root, indexPath)
		prefix := ""
		if len(args) > 0 {
			prefix = args[0]
		}
		printMap(ix, prefix, 6)
	case "search":
		if len(args) == 0 {
			fmt.Fprintln(os.Stderr, "search needs a query")
			os.Exit(2)
		}
		ix := mustLoad(root, indexPath)
		s := NewSearcher(ix)
		for _, r := range s.Search(strings.Join(args, " "), *nFlag) {
			fmt.Printf("%.2f  %s:%d  [%s] %s\n    %s\n",
				r.Score, r.Chunk.Path, r.Chunk.Start, r.Chunk.Kind, r.Chunk.Name, r.Snippet)
		}
	case "symbol":
		if len(args) == 0 {
			fmt.Fprintln(os.Stderr, "symbol needs a name")
			os.Exit(2)
		}
		ix := mustLoad(root, indexPath)
		s := NewSearcher(ix)
		for _, c := range s.FindSymbol(args[0]) {
			fmt.Printf("%s:%d  [%s] %s  %s\n", c.Path, c.Start, c.Kind, c.Name, c.Signature)
		}
	case "context":
		if len(args) == 0 {
			fmt.Fprintln(os.Stderr, "context needs a symbol name")
			os.Exit(2)
		}
		ix := mustLoad(root, indexPath)
		s := NewSearcher(ix)
		found := s.FindSymbol(args[0])
		if len(found) == 0 {
			fmt.Fprintf(os.Stderr, "no symbol %q; try: axon-index search %s\n", args[0], args[0])
			os.Exit(1)
		}
		c := found[0]
		fmt.Printf("=== %s:%d [%s] %s ===\n%s\n\n", c.Path, c.Start, c.Kind, c.Name, c.Text)
		if callers := s.Callers(c.Name); len(callers) > 0 {
			fmt.Printf("--- callers (%d) ---\n", len(callers))
			for _, x := range callers {
				fmt.Printf("  %s:%d  %s\n", x.Path, x.Start, x.Name)
			}
			fmt.Println()
		}
		if callees := s.Callees(c); len(callees) > 0 {
			fmt.Printf("--- callees (%d) ---\n", len(callees))
			for _, x := range callees {
				fmt.Printf("  %s:%d  [%s] %s\n", x.Path, x.Start, x.Kind, x.Name)
			}
			fmt.Println()
		}
		if same := s.SameFile(c); len(same) > 0 {
			fmt.Printf("--- same file (%s, %d others) ---\n", c.Path, len(same))
			for _, x := range same {
				fmt.Printf("  %d  [%s] %s\n", x.Start, x.Kind, x.Name)
			}
		}
	default:
		usage()
		os.Exit(2)
	}
}

// mustLoad loads the index, auto-building it on first use.
func mustLoad(root, indexPath string) *Index {
	if ix, err := loadIndex(indexPath); err == nil {
		return ix
	}
	fmt.Fprintln(os.Stderr, "index missing, building it first (one-time)...")
	prev, _ := loadIndex(indexPath)
	ix, err := buildIndex(root, prev)
	if err != nil {
		fatal(err)
	}
	if err := ix.save(indexPath); err != nil {
		fatal(err)
	}
	fmt.Fprintf(os.Stderr, "indexed %d files, %d chunks\n", len(ix.Files), len(ix.Chunks))
	return ix
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "axon-index:", err)
	os.Exit(1)
}
