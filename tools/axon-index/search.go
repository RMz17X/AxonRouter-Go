package main

import (
	"math"
	"sort"
	"strings"
)

// Searcher holds the in-memory inverted index built from an Index.
type Searcher struct {
	ix     *Index
	post   map[string][]int // token -> chunk indices
	tf     map[string]map[int]int
	docLen []int
	avgLen float64
	byID   map[string]int
	byName map[string][]int
}

func NewSearcher(ix *Index) *Searcher {
	s := &Searcher{
		ix: ix, post: map[string][]int{}, tf: map[string]map[int]int{},
		docLen: make([]int, len(ix.Chunks)), byID: map[string]int{},
		byName: map[string][]int{},
	}
	total := 0
	for i, c := range ix.Chunks {
		s.byID[c.ID] = i
		s.byName[strings.ToLower(c.Name)] = append(s.byName[strings.ToLower(c.Name)], i)
		// Name tokens weigh 3x: a symbol match must beat a body mention.
		toks := tokenize(c.Name + " " + c.Name + " " + c.Name + " " + c.Signature + " " + c.Path + " " + c.Text)
		s.docLen[i] = len(toks)
		total += len(toks)
		seen := map[string]bool{}
		for _, t := range toks {
			if s.tf[t] == nil {
				s.tf[t] = map[int]int{}
			}
			s.tf[t][i]++
			if !seen[t] {
				seen[t] = true
				s.post[t] = append(s.post[t], i)
			}
		}
	}
	if len(ix.Chunks) > 0 {
		s.avgLen = float64(total) / float64(len(ix.Chunks))
	}
	return s
}

// Result is one ranked hit.
type Result struct {
	Chunk   Chunk
	Score   float64
	Snippet string
}

func snippetFor(c Chunk, query []string) string {
	text := c.Signature
	if c.Text != "" {
		text = c.Text
	}
	low := strings.ToLower(text)
	best := -1
	for _, q := range query {
		if i := strings.Index(low, q); i >= 0 && (best < 0 || i < best) {
			best = i
		}
	}
	if best < 0 {
		if len(text) > 300 {
			return text[:300] + "..."
		}
		return text
	}
	start := best - 80
	if start < 0 {
		start = 0
	}
	end := best + 220
	if end > len(text) {
		end = len(text)
	}
	s := text[start:end]
	if start > 0 {
		s = "..." + s
	}
	if end < len(text) {
		s += "..."
	}
	// Snippets must stay one logical block: cut at newlines for display.
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

// Search runs BM25 with symbol-name and path boosts.
func (s *Searcher) Search(query string, n int) []Result {
	qtoks := tokenize(query)
	if len(qtoks) == 0 {
		return nil
	}
	N := float64(len(s.ix.Chunks))
	scores := map[int]float64{}
	for _, t := range qtoks {
		post, ok := s.post[t]
		if !ok {
			continue
		}
		df := float64(len(post))
		idf := math.Log(1 + (N-df+0.5)/(df+0.5))
		for _, i := range post {
			tf := float64(s.tf[t][i])
			dl := float64(s.docLen[i])
			bm25 := idf * (tf * 2.2) / (tf + 1.2*(1-0.75+0.75*dl/math.Max(s.avgLen, 1)))
			scores[i] += bm25
		}
	}
	// Boosts: exact symbol-name hit, name contains query, path contains query.
	qlow := strings.ToLower(query)
	for i, c := range s.ix.Chunks {
		name := strings.ToLower(c.Name)
		if name == qlow {
			scores[i] += 20
		} else if strings.Contains(name, qlow) && len(qlow) >= 3 {
			scores[i] += 8
		}
		if strings.Contains(strings.ToLower(c.Path), qlow) && len(qlow) >= 3 {
			scores[i] += 2
		}
		// Code beats prose on a tie: a func definition is more useful
		// context than a doc mention of the same words.
		switch c.Kind {
		case "func", "method", "struct", "type", "interface":
			scores[i] += 1
		}
		for _, call := range c.Calls {
			if strings.ToLower(call) == qlow {
				scores[i] += 1
			}
		}
	}
	type scored struct {
		i int
		s float64
	}
	var ranked []scored
	for i, sc := range scores {
		if sc > 0 {
			ranked = append(ranked, scored{i, sc})
		}
	}
	sort.Slice(ranked, func(a, b int) bool {
		if ranked[a].s != ranked[b].s {
			return ranked[a].s > ranked[b].s
		}
		return s.ix.Chunks[ranked[a].i].Path < s.ix.Chunks[ranked[b].i].Path
	})
	if n <= 0 {
		n = 10
	}
	if len(ranked) > n {
		ranked = ranked[:n]
	}
	out := make([]Result, 0, len(ranked))
	for _, r := range ranked {
		c := s.ix.Chunks[r.i]
		out = append(out, Result{Chunk: c, Score: r.s, Snippet: snippetFor(c, qtoks)})
	}
	return out
}

// FindSymbol returns chunks whose name matches exactly (case-insensitive),
// falling back to a name-contains search.
func (s *Searcher) FindSymbol(name string) []Chunk {
	low := strings.ToLower(name)
	if idxs, ok := s.byName[low]; ok {
		out := make([]Chunk, 0, len(idxs))
		for _, i := range idxs {
			out = append(out, s.ix.Chunks[i])
		}
		return out
	}
	var out []Chunk
	for _, c := range s.ix.Chunks {
		if strings.Contains(strings.ToLower(c.Name), low) {
			out = append(out, c)
		}
	}
	return out
}

// Callers returns chunks that call the named symbol.
func (s *Searcher) Callers(name string) []Chunk {
	low := strings.ToLower(name)
	var out []Chunk
	for _, c := range s.ix.Chunks {
		for _, call := range c.Calls {
			if strings.ToLower(call) == low {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// Callees resolves a chunk's Calls to their defining chunks (first match
// per name, preferring the same package).
func (s *Searcher) Callees(c Chunk) []Chunk {
	var out []Chunk
	seen := map[string]bool{}
	for _, call := range c.Calls {
		low := strings.ToLower(call)
		cands := s.FindSymbol(call)
		if len(cands) == 0 {
			continue
		}
		// Prefer same-package definition.
		pick := cands[0]
		for _, cand := range cands {
			if cand.Package == c.Package {
				pick = cand
				break
			}
		}
		_ = low
		if !seen[pick.ID] {
			seen[pick.ID] = true
			out = append(out, pick)
		}
	}
	return out
}

// SameFile returns the other chunks in the same file, in line order.
func (s *Searcher) SameFile(c Chunk) []Chunk {
	var out []Chunk
	for _, x := range s.ix.Chunks {
		if x.Path == c.Path && x.ID != c.ID {
			out = append(out, x)
		}
	}
	return out
}
