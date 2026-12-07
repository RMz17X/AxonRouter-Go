package tokensaver

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// The `go test -json` stream: `go test` in JSON mode writes one JSON object
// per line, each carrying an Action ("run", "output", "pass", "fail", "skip",
// "build-output", "build-fail"), the package it belongs to, the test name when
// the event is about a test, and the raw output line.
//
// The generic json-output filter is the wrong filter for it. That filter keeps
// the lines that mention "status", "error" or "message", so the event stream
// came through as a handful of JSON fragments with the timestamps and the
// "run" events dropped, and the failure output — the one part a model needs —
// was whatever happened to sit on a line with a named key.
//
// Upstream ships a dedicated filter for this shape
// (open-sse/rtk/filters/goTest.js). The port keeps its two rules:
//
//  1. A failure's output is never truncated and never dropped. Upstream caps
//     it at five lines per failure; this port keeps every line, because the
//     trace is what the model needs to fix the failure.
//  2. A passing test's output is dropped. It is the bulk of a green run and
//     none of it is actionable.
//
// The summary is rebuilt as prose, the way upstream does: one header line with
// the counts, then one block per failed package.

// goTestActions are the event actions the filter understands. An event with an
// action outside this set is not a test event.
var goTestActions = map[string]bool{
	"run":          true,
	"pause":        true,
	"cont":         true,
	"pass":         true,
	"bench":        true,
	"fail":         true,
	"output":       true,
	"skip":         true,
	"start":        true,
	"build-output": true,
	"build-fail":   true,
}

// goTestEvent is one line of the `go test -json` stream.
//
// The fields are the ones the filter reads. test2json writes more (Time,
// Elapsed, and so on); a struct with only these fields ignores the rest, which
// is what keeps the parse cheap and the allocation count low.
type goTestEvent struct {
	Action      string `json:"Action"`
	Package     string `json:"Package"`
	Test        string `json:"Test"`
	Output      string `json:"Output"`
	FailedBuild string `json:"FailedBuild"`
}

// goTestPackage is the per-package state the summary is built from.
type goTestPackage struct {
	name         string
	pass         int
	fail         int
	skip         int
	failedTests  []string
	packageOut   []string
	buildErrs    []string
	buildFailed  bool
	buildImport  string
	packageFail  bool
	failedOutput map[string][]string
}

// isGoTestJSON reports whether text is a `go test -json` stream.
//
// Only a leading event stream counts. JSON quoted inside other text must not
// match, so the check requires at least one line that parses as a test event
// and rejects the stream as soon as a non-event line appears where an event
// is expected. A `go: downloading` line is skipped: the module download
// happens before the events start.
func isGoTestJSON(text string) bool {
	for _, raw := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "go: downloading ") {
			continue
		}
		event, ok := parseGoTestEvent(trimmed)
		if !ok || !goTestActions[event.Action] {
			return false
		}
		if event.Package != "" || event.Test != "" || event.Output != "" {
			return true
		}
	}
	return false
}

// parseGoTestEvent parses one event line.
//
// test2json may prefix the first record with a UTF-8 BOM, so the line is
// trimmed of it before the parse. A line that does not parse is not an event.
func parseGoTestEvent(line string) (goTestEvent, bool) {
	line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
	if !strings.HasPrefix(line, "{") {
		return goTestEvent{}, false
	}
	var event goTestEvent
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		return goTestEvent{}, false
	}
	if event.Action == "" {
		return goTestEvent{}, false
	}
	return event, true
}

// compressGoTestJSON rewrites a `go test -json` stream into a failure report.
//
// A stream that is not a test stream, and a stream with nothing to summarise,
// are returned unchanged: replacing a green run with a summary would be a
// rewrite the agent did not ask for.
func compressGoTestJSON(input string) string {
	if !isGoTestJSON(input) {
		return input
	}
	packages := make(map[string]*goTestPackage)
	order := make([]string, 0, 8)
	residual := make([]string, 0, 4)

	for _, raw := range strings.Split(input, "\n") {
		event, ok := parseGoTestEvent(raw)
		if !ok || !goTestActions[event.Action] {
			if strings.TrimSpace(raw) != "" {
				residual = append(residual, raw)
			}
			continue
		}
		pkg := goTestPackageFor(packages, &order, event.Package)
		switch event.Action {
		case "build-output":
			if event.FailedBuild != "" && event.Output != "" {
				pkg.buildErrs = append(pkg.buildErrs, strings.TrimRight(event.Output, "\r\n"))
			}
			continue
		case "build-fail":
			continue
		case "output":
			if event.Output == "" {
				continue
			}
			line := strings.TrimRight(event.Output, "\r\n")
			if event.Test != "" {
				key := event.Package + "\x00" + event.Test
				pkg.failedOutput[key] = append(pkg.failedOutput[key], line)
			} else if strings.TrimSpace(line) != "" {
				pkg.packageOut = append(pkg.packageOut, line)
			}
			continue
		case "pass":
			if event.Test != "" {
				pkg.pass++
			}
			continue
		case "skip":
			if event.Test != "" {
				pkg.skip++
			}
			continue
		case "fail":
			if event.Test != "" {
				pkg.fail++
				pkg.failedTests = append(pkg.failedTests, event.Test)
			} else if event.FailedBuild != "" {
				pkg.buildFailed = true
				pkg.buildImport = event.FailedBuild
			} else {
				pkg.packageFail = true
			}
			continue
		}
	}

	totalPass, totalFail, totalSkip := 0, 0, 0
	buildFails, pkgFails := 0, 0
	for _, name := range order {
		pkg := packages[name]
		totalPass += pkg.pass
		totalFail += pkg.fail
		totalSkip += pkg.skip
		if pkg.buildFailed {
			buildFails++
		}
		// A package-level fail after a test failure is test2json's cascade, not
		// a second failure.
		if pkg.packageFail && pkg.fail == 0 && !pkg.buildFailed {
			pkgFails++
		}
	}
	if totalPass == 0 && totalFail == 0 && buildFails == 0 && pkgFails == 0 {
		// Nothing to summarise: keep the stream rather than replace it.
		return input
	}

	out := make([]string, 0, 32)
	header := "Go test: " + strconv.Itoa(totalPass) + " passed, " +
		strconv.Itoa(totalFail+buildFails+pkgFails) + " failed"
	if totalSkip > 0 {
		header += ", " + strconv.Itoa(totalSkip) + " skipped"
	}
	out = append(out, header+" in "+strconv.Itoa(len(packages))+" packages")

	for _, name := range order {
		pkg := packages[name]
		if !pkg.packageFail || pkg.fail > 0 || pkg.buildFailed {
			continue
		}
		out = append(out, "", compactGoPackageName(name)+" [FAIL]")
		for _, line := range pkg.packageOut {
			out = append(out, "  "+line)
		}
	}
	for _, name := range order {
		pkg := packages[name]
		if !pkg.buildFailed {
			continue
		}
		out = append(out, "", compactGoPackageName(name)+" [build failed]")
		for _, line := range pkg.buildErrs {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			out = append(out, "  "+trimmed)
		}
	}
	for _, name := range order {
		pkg := packages[name]
		if pkg.fail == 0 {
			continue
		}
		out = append(out, "", fmtGoPackageCounts(name, pkg))
		for _, test := range pkg.failedTests {
			out = append(out, "  [FAIL] "+test)
			for _, line := range pkg.failedOutput[name+"\x00"+test] {
				out = append(out, "     "+strings.TrimSpace(line))
			}
		}
	}
	if len(residual) > 0 {
		out = append(out, "", strings.Join(residual, "\n"))
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}

// goTestJSONResult builds the compression result for a rewritten event stream.
//
// The counts are the same shape every other result carries, so the dashboard
// shows the filter's saving the way it shows the others.
func goTestJSONResult(origLen int, report string) RTKCompressResult {
	origTokens := (origLen + 3) / 4
	tokens := (len(report) + 3) / 4
	saved := origTokens - tokens
	if saved < 0 {
		saved = 0
	}
	pct := 0.0
	if origTokens > 0 && saved > 0 {
		pct = math.Round((float64(saved)/float64(origTokens)*100.0)*10) / 10
	}
	return RTKCompressResult{
		OriginalTokens:   origTokens,
		CompressedTokens: tokens,
		SavedTokens:      saved,
		SavedPct:         pct,
		Text:             report,
		DetectedCategory: "test",
		TechniquesUsed:   []string{"go-test-json-filter"},
	}
}

// goTestPackageFor returns the state for a package, creating it on first use.
// The order slice keeps the package order stable, so the report reads the way
// the stream did.
func goTestPackageFor(packages map[string]*goTestPackage, order *[]string, name string) *goTestPackage {
	key := name
	if key == "" {
		key = "unknown"
	}
	pkg, ok := packages[key]
	if !ok {
		pkg = &goTestPackage{name: key, failedOutput: make(map[string][]string)}
		packages[key] = pkg
		*order = append(*order, key)
	}
	return pkg
}

// fmtGoPackageCounts renders a package's pass/fail counts.
func fmtGoPackageCounts(name string, pkg *goTestPackage) string {
	return compactGoPackageName(name) + " (" + strconv.Itoa(pkg.pass) +
		" passed, " + strconv.Itoa(pkg.fail) + " failed)"
}

// compactGoPackageName shortens an import path to its last element, the way
// `go test` prints it.
func compactGoPackageName(name string) string {
	if name == "" {
		return "unknown"
	}
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		return name[idx+1:]
	}
	return name
}
