package main

import (
	"regexp"
	"sort"
	"strings"
)

var (
	tsFunc    = regexp.MustCompile(`(?m)^export\s+(?:async\s+)?function\s+([A-Za-z_$][\w$]*)\s*\(`)
	tsConstFn = regexp.MustCompile(`(?m)^export\s+const\s+([A-Za-z_$][\w$]*)\s*[:=]`)
	tsClass   = regexp.MustCompile(`(?m)^export\s+(?:default\s+)?class\s+([A-Za-z_$][\w$]*)`)
	tsIface   = regexp.MustCompile(`(?m)^export\s+(?:interface|type)\s+([A-Za-z_$][\w$]*)`)
	tsLocalFn = regexp.MustCompile(`(?m)^(?:async\s+)?function\s+([A-Za-z_$][\w$]*)\s*\(`)
	fetchCall = regexp.MustCompile("(?:fetch|api\\.(?:get|post|put|patch|del|delete))\\s*\\(\\s*['\"](/(?:v1|api)/[^'\"`]+)['\"]")
	mdHeading = regexp.MustCompile(`(?m)^(#{1,3})\s+(.+)$`)
)

// parseFrontFile parses .ts/.js/.svelte into one chunk per exported symbol.
// A Svelte file also gets a component chunk named after the file.
func parseFrontFile(rel string, src []byte) []Chunk {
	text := string(src)
	lines := strings.Split(text, "\n")
	// Strip the Svelte template/style: only the <script> block is code.
	if strings.HasSuffix(rel, ".svelte") {
		text = scriptBlock(text)
		lines = strings.Split(text, "\n")
	}
	tags := []string{}
	for _, m := range fetchCall.FindAllStringSubmatch(text, -1) {
		if !contains(tags, m[1]) {
			tags = append(tags, m[1])
		}
	}
	for _, m := range apiPath.FindAllString(text, -1) {
		t := strings.Trim(m, `"`)
		if !contains(tags, t) {
			tags = append(tags, t)
		}
	}
	sort.Strings(tags)

	type hit struct {
		name, kind string
		line       int
	}
	var hits []hit
	for _, re := range []*regexp.Regexp{tsFunc, tsConstFn, tsClass, tsIface} {
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			line := 1 + strings.Count(text[:m[0]], "\n")
			kind := "export"
			if re == tsClass {
				kind = "class"
			} else if re == tsIface {
				kind = "type"
			}
			hits = append(hits, hit{text[m[2]:m[3]], kind, line})
		}
	}
	// Unexported top-level functions are still useful landmarks.
	if len(hits) == 0 {
		for _, m := range tsLocalFn.FindAllStringSubmatchIndex(text, -1) {
			line := 1 + strings.Count(text[:m[0]], "\n")
			hits = append(hits, hit{text[m[2]:m[3]], "func", line})
		}
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].line < hits[j].line })
	// De-duplicate by name, keep first occurrence.
	seen := map[string]bool{}
	uniq := hits[:0]
	for _, h := range hits {
		if !seen[h.name] {
			seen[h.name] = true
			uniq = append(uniq, h)
		}
	}
	hits = uniq

	var chunks []Chunk
	nameOf := func(rel string) string {
		base := rel
		if i := strings.LastIndex(base, "/"); i >= 0 {
			base = base[i+1:]
		}
		return strings.TrimSuffix(strings.TrimSuffix(base, ".svelte"), ".ts")
	}
	if len(hits) == 0 {
		// No exports: one file-level chunk, capped.
		chunks = append(chunks, Chunk{
			ID: chunkID(rel, "file", nameOf(rel), 1), Path: rel, Kind: "file",
			Name: nameOf(rel), Package: dirOf(rel), Signature: nameOf(rel),
			Start: 1, End: len(lines), Text: capText(text, 4000), Tags: tags,
		})
		return chunks
	}
	for i, h := range hits {
		end := len(lines)
		if i+1 < len(hits) {
			end = hits[i+1].line - 1
		}
		body := ""
		if h.line-1 < len(lines) && end <= len(lines) && h.line <= end {
			body = strings.Join(lines[h.line-1:end], "\n")
		}
		chunks = append(chunks, Chunk{
			ID: chunkID(rel, h.kind, h.name, h.line), Path: rel, Kind: h.kind,
			Name: h.name, Package: dirOf(rel), Signature: h.name,
			Start: h.line, End: end, Text: capText(body, 6000), Tags: tags,
		})
	}
	if strings.HasSuffix(rel, ".svelte") {
		chunks = append(chunks, Chunk{
			ID: chunkID(rel, "component", nameOf(rel), 1), Path: rel,
			Kind: "component", Name: nameOf(rel), Package: dirOf(rel),
			Signature: nameOf(rel), Start: 1, End: len(lines),
			Text: capText(text, 2000), Tags: tags,
		})
	}
	return chunks
}

func scriptBlock(text string) string {
	start := strings.Index(text, "<script")
	if start < 0 {
		return text
	}
	gt := strings.Index(text[start:], ">")
	if gt < 0 {
		return text
	}
	body := text[start+gt+1:]
	end := strings.Index(body, "</script>")
	if end < 0 {
		return body
	}
	return body[:end]
}

func dirOf(rel string) string {
	if i := strings.LastIndex(rel, "/"); i >= 0 {
		return rel[:i]
	}
	return "."
}

// parseDocFile splits Markdown into one chunk per H1-H3 section.
func parseDocFile(rel string, src []byte) []Chunk {
	text := string(src)
	locs := mdHeading.FindAllStringSubmatchIndex(text, -1)
	if len(locs) == 0 {
		return []Chunk{{
			ID: chunkID(rel, "doc", rel, 1), Path: rel, Kind: "doc",
			Name: rel, Package: dirOf(rel), Signature: rel,
			Start: 1, End: len(strings.Split(text, "\n")),
			Text: capText(text, 4000),
		}}
	}
	lines := strings.Split(text, "\n")
	var chunks []Chunk
	for i, m := range locs {
		heading := text[m[4]:m[5]]
		line := 1 + strings.Count(text[:m[0]], "\n")
		end := len(lines)
		if i+1 < len(locs) {
			end = 1 + strings.Count(text[:locs[i+1][0]], "\n") - 1
		}
		body := ""
		if line-1 < len(lines) && end <= len(lines) && line <= end {
			body = strings.Join(lines[line-1:end], "\n")
		}
		chunks = append(chunks, Chunk{
			ID: chunkID(rel, "doc", heading, line), Path: rel, Kind: "doc",
			Name: heading, Package: dirOf(rel), Signature: heading,
			Start: line, End: end, Text: capText(body, 4000),
		})
	}
	return chunks
}
