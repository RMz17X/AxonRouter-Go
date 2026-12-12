package executor

import (
	"fmt"
	"testing"
)

type pcase struct {
	want bool
	text string
}

func runProbe(t *testing.T, label string, cases []pcase) {
	fmt.Printf("\n===== %s =====\n", label)
	fp, fn, ok := 0, 0, 0
	for _, c := range cases {
		got := toolNarrationOnly(c.text)
		mark := "   "
		switch {
		case got && !c.want:
			mark = "FP!"
			fp++
		case !got && c.want:
			mark = "FN!"
			fn++
		default:
			ok++
		}
		fmt.Printf("%s want=%-5v got=%-5v %q\n", mark, c.want, got, c.text)
	}
	fmt.Printf("--- %s: FP=%d FN=%d agree=%d of %d\n", label, fp, fn, ok, len(cases))
}

func TestZZProbe(t *testing.T) {
	runProbe(t, "A1 delivered answer: promise frame + action + purpose clause", []pcase{
		{false, "I'll read the config to confirm the port."},
		{false, "I'll check the logs to confirm the failure."},
		{false, "I'll look at the entry point to see how routing works."},
		{false, "I'll search the repo for the router to find where it lives."},
		{false, "I'll run the tests to verify the build."},
		{false, "I'll start by reading the config to confirm the port."},
		{false, "Let me check the logs to confirm three errors."},
		{true, "I'll read the file to understand the routing."},
	})

	runProbe(t, "A2 delivery inside ONE sentence (no '. ' split)", []pcase{
		{false, "I'll check the logs and they show three errors."},
		{false, "I'll check the API - it returns 200."},
		{false, "I'll check the API — it returns 200."},
		{false, "I'll read the config; it names two providers."},
		{false, "I'll open with the summary: 12 handler files."},
		{false, "I'll run the tests, and the build passes."},
		{false, "Going to check the logs, the build passes."},
		{false, "I'll verify the build and it passes."},
	})

	runProbe(t, "A3 delivery in sentence 2, verb NOT in toolNarrationClaim", []pcase{
		{false, "I'll check the logs. Three errors found."},
		{false, "I'll check the API. Confirmed 200 OK."},
		{false, "I'll read the config. Reported two providers."},
		{false, "I'll run the tests. All passed."},
		{false, "I'll search the repo. Turned up two call sites."},
		{false, "I'll run the build. It succeeded."},
		{false, "I'll check the logs. Three errors found."},
		{false, "I'll check the logs. It shows three errors."},
	})

	runProbe(t, "A4 gerund delivery with a colon", []pcase{
		{false, "Listing the files: 12 handler files."},
		{false, "Reading the config: port 3177."},
		{false, "Searching the repo: two call sites."},
		{false, "Checking the logs: three errors."},
	})

	runProbe(t, "A5 gerund + purpose clause AND a delivered finding (purpose short-circuits)", []pcase{
		{false, "Searching for the symbol to find the router turned up two call sites."},
		{false, "Checking the logs to see what failed shows three errors."},
		{false, "Running the tests to verify the build passes."},
		{false, "Reading the file to understand the routing shows the answer is 42."},
		{false, "Searching for the symbol turned up two call sites."},
	})

	runProbe(t, "A6 gerund + 'because of the'", []pcase{
		{false, "Reading the file because of the crash shows the answer is 42."},
		{false, "Reading the file because of the crash."},
	})

	runProbe(t, "A7 promise frame + non-action verb", []pcase{
		{false, "I'll explain the routing."},
		{false, "I'll summarize what I found."},
		{false, "I'll tell you about the router."},
		{false, "I'll discuss the trade-offs."},
		{false, "I'll go over the options."},
		{false, "I'll outline the steps."},
		{false, "I'll describe the architecture."},
		{false, "I'll answer that directly: the port is 3177."},
		{false, "I'll walk you through the setup."},
		{false, "I'll list three reasons."},
		{false, "Let me look at this from a different angle."},
		{false, "I'll consider the options."},
		{false, "I'll think about the approach."},
	})

	runProbe(t, "A8 plan for the USER", []pcase{
		{false, "First, run make. Then set DATABASE_URL."},
		{false, "First run make web-build, then set DATABASE_URL, then start the gateway."},
		{false, "Run `make test`. If it fails, set DATABASE_URL and retry."},
		{false, "Step 1: install the dependencies. Step 2: run the server."},
		{false, "To build it, run make cross. To run it, run make dev."},
		{false, "I would run the integration suite next, but that needs a database."},
	})

	runProbe(t, "A9 counts / results / refusals / short", []pcase{
		{false, "There are 12 handler files."},
		{false, "Counting the files gives 12."},
		{false, "I count 12 handler files in that directory."},
		{false, "42"},
		{false, "Done."},
		{false, "Understood."},
		{false, "OK."},
		{false, "Sure."},
		{false, "Correct."},
		{false, "I cannot access the network."},
		{false, "I can't access the network from here."},
		{false, "I don't have access to the repository."},
		{false, "I am unable to run commands here."},
	})

	runProbe(t, "A10 markdown / list prefixes (PROMISES must still be caught)", []pcase{
		{true, "- I'll read the entry point."},
		{true, "* I'll read the entry point."},
		{true, "1. I'll read the entry point."},
		{true, "**I'll read the entry point.**"},
		{true, "> I'll read the entry point."},
		{true, "- `I'll read the entry point.`"},
		{true, "```\nI'll read the entry point.\n```"},
		{true, "- Let me check the config."},
		{false, "- Reading the logs shows three errors."},
		{false, "# Heading\n\nThe build passes."},
		{false, "**Note:** the build passes."},
	})

	runProbe(t, "A11 trailing incomplete clause", []pcase{
		{false, "The build passes, and I'll"},
		{false, "I checked the logs and"},
		{false, "Reading the logs and"},
		{false, "The answer is 42 because the"},
		{false, "I'll check the logs and"},
	})

	runProbe(t, "A12 promise hidden behind a period-separated lead-in sentence", []pcase{
		{true, "Okay. I'll check the logs."},
		{true, "Alright. Let me check the config."},
		{true, "Sure thing. Let me look at the entry point."},
		{true, "Of course. I'll read the file."},
		{true, "First of all, I'll check the logs."},
		{true, "To do that, I'll check the logs."},
		{true, "Got it. I'll run the tests."},
		{true, "Understood. I'll read the config."},
	})

	runProbe(t, "A13 REAL promises that must be caught", []pcase{
		{true, "I'll read the config."},
		{true, "I'll check the logs."},
		{true, "I'll start by orienting myself in the repository."},
		{true, "Let me read the entry point."},
		{true, "I'm going to search the codebase for the router."},
		{true, "I'll run the tests first."},
		{true, "I'll grep for the symbol."},
		{true, "I'll list the files."},
		{true, "I'll open the config."},
		{true, "Mapping the repository now so I know where the handlers live."},
		{true, "Reading the entry point to understand the routing."},
		{true, "Orienting myself in the repository."},
		{true, "I'll start reading the file."},
		{true, "Allow me to inspect the directory structure."},
	})
}
