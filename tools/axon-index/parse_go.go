package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// parseGoFile parses one .go file into chunks: one per func/method/type,
// plus const/var groups. Calls are the callee names seen in each body.
func parseGoFile(root, rel string, src []byte) ([]Chunk, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", rel, err)
	}
	lines := strings.Split(string(src), "\n")
	textOf := func(start, end token.Pos) string {
		s, e := fset.Position(start), fset.Position(end)
		if s.Line < 1 || e.Line > len(lines) || s.Line > e.Line {
			return ""
		}
		return capText(strings.Join(lines[s.Line-1:e.Line], "\n"), 6000)
	}
	imports := []string{}
	for _, imp := range f.Imports {
		imports = append(imports, strings.Trim(imp.Path.Value, `"`))
	}
	tags := []string{}
	for _, m := range apiPath.FindAllString(string(src), -1) {
		t := strings.Trim(m, `"`)
		if !contains(tags, t) {
			tags = append(tags, t)
		}
	}
	sort.Strings(tags)

	var chunks []Chunk
	add := func(kind, name, sig string, start, end token.Pos, calls []string) {
		s, e := fset.Position(start), fset.Position(end)
		chunks = append(chunks, Chunk{
			ID: chunkID(rel, kind, name, s.Line), Path: rel, Kind: kind,
			Name: name, Package: f.Name.Name, Signature: sig,
			Start: s.Line, End: e.Line, Text: textOf(start, end),
			Calls: dedup(calls), Imports: imports, Tags: tags,
		})
	}
	// callsIn collects callee names inside a node.
	callsIn := func(n ast.Node) []string {
		var calls []string
		ast.Inspect(n, func(x ast.Node) bool {
			call, ok := x.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				calls = append(calls, fun.Name)
			case *ast.SelectorExpr:
				calls = append(calls, fun.Sel.Name)
			}
			return true
		})
		return calls
	}
	recvName := func(fd *ast.FuncDecl) string {
		if fd.Recv == nil || len(fd.Recv.List) == 0 {
			return ""
		}
		switch t := fd.Recv.List[0].Type.(type) {
		case *ast.StarExpr:
			if id, ok := t.X.(*ast.Ident); ok {
				return id.Name
			}
		case *ast.Ident:
			return t.Name
		}
		return ""
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			kind, name := "func", d.Name.Name
			if recv := recvName(d); recv != "" {
				kind, name = "method", recv+"."+d.Name.Name
			}
			if d.Type.Params != nil {
				// Signature: name(params) as written, single line.
				sig := name + srcSig(src, fset, d.Type)
				add(kind, name, sig, d.Pos(), d.End(), callsIn(d.Body))
			} else {
				add(kind, name, name+"()", d.Pos(), d.End(), callsIn(d.Body))
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				kind := "type"
				if _, isStruct := ts.Type.(*ast.StructType); isStruct {
					kind = "struct"
				} else if _, isIface := ts.Type.(*ast.InterfaceType); isIface {
					kind = "interface"
				}
				add(kind, ts.Name.Name, ts.Name.Name, ts.Pos(), ts.End(), nil)
			}
			// Const/var groups: one chunk per group, named after first item.
			if d.Tok.String() == "const" || d.Tok.String() == "var" {
				var names []string
				for _, spec := range d.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						for _, n := range vs.Names {
							names = append(names, n.Name)
						}
					}
				}
				if len(names) > 0 {
					add(d.Tok.String(), strings.Join(names, ","), strings.Join(names, ", "),
						d.Pos(), d.End(), nil)
				}
			}
		}
	}
	return chunks, nil
}

// srcSig renders a func type's parameter list from source bytes.
func srcSig(src []byte, fset *token.FileSet, ft *ast.FuncType) string {
	if ft.Params == nil {
		return "()"
	}
	s, e := fset.Position(ft.Params.Pos()), fset.Position(ft.Params.End())
	off := fset.File(ft.Params.Pos()).Offset(ft.Params.Pos())
	end := fset.File(ft.Params.End()).Offset(ft.Params.End())
	_ = s
	_ = e
	if off < 0 || end > len(src) || off >= end {
		return "(...)"
	}
	return string(src[off:end])
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func dedup(s []string) []string {
	seen := map[string]bool{}
	out := s[:0]
	for _, v := range s {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func isGoFile(path string) bool {
	return filepath.Ext(path) == ".go" && !strings.HasSuffix(path, ".pb.go")
}

func readFile(root, rel string) ([]byte, error) {
	return os.ReadFile(filepath.Join(root, rel))
}
