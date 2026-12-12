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
	runProbe(t, "P1 claim lexicon missing common delivery verbs (sentence 2)", []pcase{
		{false, "I'll check the logs. Three errors found."},
		{false, "I'll check the logs. I found three errors."},
		{false, "I'll check the API. Confirmed 200 OK."},
		{false, "I'll read the config. Reported two providers."},
		{false, "I'll run the tests. All passed."},
		{false, "I'll search the repo. Turned up two call sites."},
		{false, "I'll run the build. It succeeded."},
		{false, "I'll check the logs. Discovered three errors."},
		{false, "I'll check the logs. Detected one failure."},
		{false, "I'll check the logs. Counted 12 handler files."},
		{false, "I'll check the logs. Verified the port is 3177."},
		{false, "I'll check the logs. It shows three errors."},
		{false, "I'll check the logs. The build passes."},
		{false, "I'll check the logs. There were 3 errors."},
	})

	runProbe(t, "P2 main-verb list lacks copulas (gerund subject delivery)", []pcase{
		{false, "Reading the file has 42 lines."},
		{false, "Reading the config is straightforward."},
		{false, "Listing the files includes 12 entries."},
		{false, "Searching the repo requires two passes."},
		{false, "Opening the config exposes the port."},
		{false, "Checking the logs gave 3 errors."},
		{false, "Running the suite failed with 2 errors."},
		{false, "Reading the file shows the answer is 42."},
	})

	runProbe(t, "P3 purpose clause short-circuits before the main-verb check", []pcase{
		{false, "Reading the file to understand the routing shows the answer is 42."},
		{false, "Searching for the symbol to find the router turned up two call sites."},
		{false, "Running the tests to verify the build passes."},
		{false, "Checking the logs to see what failed shows three errors."},
		{true, "Reading the file to understand the routing."},
	})

	runProbe(t, "P4 gerund + colon / dash delivery", []pcase{
		{false, "Listing the files: 12 handler files."},
		{false, "Reading the config: port 3177."},
		{false, "Searching the repo: two call sites."},
		{false, "Checking the logs: three errors."},
		{false, "Reading the file - 42 lines."},
	})

	runProbe(t, "P5 idiom traps: talking verbs that ARE in the action list", []pcase{
		{false, "I'll walk you through the setup."},
		{false, "I'll list three reasons."},
		{false, "Let me look at this from a different angle."},
		{false, "I'll run through the options."},
		{false, "I'll show you the setup."},
		{false, "I'll take a look at the config."},
	})

	runProbe(t, "P6 FN: adverb between frame and verb", []pcase{
		{true, "I'll now check the logs."},
		{true, "I'll quickly verify the build."},
		{true, "I'll first look at the entry point."},
		{true, "Let me now check the config."},
		{true, "I'll just check the logs."},
		{true, "I'll go ahead and check the logs."},
	})

	runProbe(t, "P7 FN: markdown / fence / quote prefix", []pcase{
		{true, "- I'll read the entry point."},
		{true, "**I'll read the entry point.**"},
		{true, "1. I'll read the entry point."},
		{true, "> I'll read the entry point."},
		{true, "```\nI'll read the entry point.\n```"},
		{true, "- I'll check the logs.\n- Then I'll report what I find."},
	})

	runProbe(t, "P8 FN: period-separated lead-in sentence", []pcase{
		{true, "Okay. I'll check the logs."},
		{true, "Sure. Let me look at the entry point."},
		{true, "Alright. I'll start by orienting myself in the repository."},
		{true, "Got it. I'll run the tests."},
	})

	runProbe(t, "P9 FN: action verbs missing from the list", []pcase{
		{true, "I'll execute the query."},
		{true, "I'll count the lines."},
		{true, "I'll compare the two files."},
		{true, "I'll analyze the output."},
		{true, "I'll print the config."},
		{true, "I'll deploy the gateway."},
		{true, "I'll compile the project."},
	})

	runProbe(t, "P10 FN: gerund list narrower than action list", []pcase{
		{true, "Parsing the config to understand the format."},
		{true, "Retrieving the record to see what it holds."},
	})

	runProbe(t, "P11 long narration (>320 chars) is never retried", []pcase{
		{true, "I'll start by orienting myself in the repository to understand its structure, then check the configuration files for the lebrel provider, and finally run the test suite to see whether the changes build cleanly."},
	})

	runProbe(t, "P12 unicode apostrophe + case", []pcase{
		{true, "I’ll check the logs."},
		{true, "I'LL CHECK THE LOGS."},
		{true, "i'll check the logs."},
		{false, "I checked the logs."},
		{false, "I Checked The Logs."},
	})

	runProbe(t, "P13 same-sentence delivery (claim check only sees rest)", []pcase{
		{false, "I'll check the logs and they show three errors."},
		{false, "I'll run the tests and they pass."},
		{false, "I'll read the config; it names two providers."},
		{false, "I'll check the API - it returns 200."},
	})
}
