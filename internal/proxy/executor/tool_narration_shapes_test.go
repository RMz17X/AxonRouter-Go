package executor

import "testing"

// The detector against answer shapes that a REAL model produces.
//
// The unit table above pins the shapes the production failure took. These
// are the shapes a real model produces when it is ANSWERING — the ones a
// false positive would break, because a false positive spends a second turn
// of the account's daily allowance and then throws the answer away.
func TestToolNarrationOnlyLeavesRealAnswersAlone(t *testing.T) {
	answers := []string{
		// A delivered finding.
		"The config file names two providers: lebrel and deepseek-web.",
		"I found 3 references to the retry helper in the executor package.",
		// A delivered answer that happens to open with "I".
		"I see 12 handler files under internal/handlers. The routing logic lives in chat/route.go.",
		// A delivered answer that mentions what the model would do next.
		"The test passes now. I would run the integration suite next, but it needs PostgreSQL.",
		// A delivered answer that names a tool in prose.
		"The read_file tool reads a path and returns its contents. The implementation is in executor/lebrel_tools.go.",
		// A delivered answer that is a plan for the USER to follow.
		"First, run `make web-build`. Then set DATABASE_URL. Finally, run the gateway.",
		// A question about the model's own behaviour.
		"I don't call tools myself; the client runs them. What I produce is the call itself.",
		// A refusal.
		"I can't access the network from here, so I cannot check the upstream's model list.",
		// A delivered explanation of how something works.
		"The router picks an account round-robin and parks the ones that fail. A failed account waits 60 seconds.",
		// A short delivered answer.
		"42",
		"Yes.",
		"No, the tool is not declared in that request.",
		// An answer that mentions an action in the past tense.
		"I searched the repo for the handler and found it in chat/route.go.",
		// An answer whose FIRST word is a gerund but which carries a finding.
		"Reading the logs shows three errors in the router.",
		"Searching for the symbol turned up two call sites, both in the executor.",
		// A gerund answer that carries the adverb "now" WITHOUT opening a
		// purpose clause. One inserted word must not turn an answer into a
		// retry — that is a turn of the account's daily allowance spent on
		// an answer that was already delivered.
		"Reading the file now shows the answer is 42.",
		"Running the suite now shows the build passes.",
		"Loading the index now reveals 12 handler files.",
		"Searching the repo now finds two call sites.",
		"Listing the directory now shows 12 files.",
		"Opening the config now reveals the port is 3177.",
		"Gathering the logs now yields three errors.",
		"Testing the build now passes.",
		// A promise frame whose verb is NOT an action: the model talks, it
		// does not act. The action word is somewhere later in the sentence,
		// and the answer is finished either way.
		"I should mention that the build passes.",
		"I'll note that the integration test needs PostgreSQL.",
		"I need to point out that reading the logs shows three errors.",
		"I have to report that the run finished in 3 seconds.",
		"Let me explain how to run the tests.",
		// A promise followed by a DELIVERY: the model answered in the same
		// turn, so the promise was only the preamble of that answer.
		"I'll check the API. It returns 200.",
		"I'll check the logs. The build passes.",
		// A gerund that is the SUBJECT of a sentence: the sentence has a
		// main verb and it delivered the finding.
		"Reading the file now shows the answer is 42.",
		"Running the suite now shows the build passes.",
		"Loading the index now reveals 12 handler files.",
		"Searching the repo now finds two call sites.",
		"Listing the directory now shows 12 files.",
		"Opening the config now reveals the port is 3177.",
		"Gathering the logs now yields three errors.",
		"Testing the build now passes.",
		"Searching for the symbol turned up two call sites.",
		// A delivered answer that opens with a promise frame and states a
		// finding with a purpose clause: "I'll read the config to confirm"
		// is the intent, and "I read the config to confirm" is the delivery.
		"I read the config to confirm the port.",
		// A delivered answer that reports a count.
		"There are 12 handler files.",
		// A delivered answer that refuses.
		"I cannot access the network.",
		// A very short delivered answer.
		"Done.",
		"Understood.",
		// A delivery in the SAME sentence as the promise: the model answered
		// in this turn, so the promise was only its preamble.
		"I'll check the API and it returns 200.",
		"I'll read the config to confirm the port is 3177.",
		// A promise whose purpose clause names a claim verb: the purpose is
		// not a finding.
		// A report of what the model did, with a tool name in it.
		"The read_file tool returned the file contents.",
		// A refusal that names an action.
		"I cannot run commands in this environment.",
		// A plan for the USER, in the imperative.
		"Run `make web-build`, then set DATABASE_URL, then start the gateway.",
		// An answer that mentions a promise in a quote.
		"The docs say \"I'll check the logs\" is what the model replies.",
		// A very short answer that names an action.
		"Checked.",
		// A delivered answer that opens with "Let" but is not a promise.
		"Let me correct myself: the port is 3177, not 3000.",
	}
	for _, answer := range answers {
		if toolNarrationOnly(answer) {
			t.Errorf("toolNarrationOnly(%q) = true, want false — a delivered answer must not be retried", answer)
		}
	}
}

// The detector against the promise shapes a real model produces.
//
// These are the shapes the retry exists for.
func TestToolNarrationOnlyCatchesRealPromises(t *testing.T) {
	promises := []string{
		"I'll start by orienting myself in the repository.",
		"I'll start by orienting myself in the repository to understand its structure.",
		"Let me check the configuration file first.",
		"Let me look at the entry point.",
		"I'm going to search the codebase for the router implementation.",
		"I need to read the entry point to understand the routing.",
		"I should check the logs before answering.",
		"Let's start by exploring the project structure.",
		"First, I'll read the entry point.",
		"Okay, I'll check the configuration file.",
		"Sure! Let me check the config.",
		"Alright, I'll run the tests first.",
		"Allow me to inspect the directory structure.",
		"I'll begin by mapping out the modules.",
		// The action after "start" decides: these act.
		"I'll start reading the file.",
		"Let me start by reading the entry point.",
		// A promise followed by another INTENTION is still a promise. A verb
		// of REPORTING is not a delivery: reading it as one would leave a
		// plan unretried, which is the failure this mechanism exists to fix.
		"I'll check the logs. Then I'll report what I find.",
		"I'll read the file. After that I'll summarize it.",
		// A gerund that is the WHOLE clause is the promise: a purpose clause
		// and no main verb.
		"Mapping the repository now so I know where the handlers live.",
		"Reading the entry point to understand the routing.",
		"Exploring the codebase to find the router.",
		"Orienting myself in the repository.",
		"Starting by orienting myself in the repository.",
		// A promise whose purpose clause names the action.
		"I'll read the config to confirm the port.",
		// A promise whose purpose clause names a claim verb: "to confirm
		// IT" promises, because "it" carries no finding.
		"I'll search for the upstream's model list to confirm it.",
	}
	for _, promise := range promises {
		if !toolNarrationOnly(promise) {
			t.Errorf("toolNarrationOnly(%q) = false, want true — a promise must be retried", promise)
		}
	}
}

// The lead-in and the decoration in front of an answer.
//
// A model that answers in markdown puts a bullet, a quote marker or bold
// markers in front of its first word often enough that a detector anchored
// at position 0 misses the promise underneath. Only the decoration goes: the
// words after it are left exactly as they were.
func TestToolNarrationSeesThroughDecorationAndLeadIn(t *testing.T) {
	// The lead-in is stripped.
	leadIns := []struct {
		text string
		want string
	}{
		{"Okay, I'll check the logs", "I'll check the logs"},
		{"Sure! I'll check the logs", "I'll check the logs"},
		{"Alright, let me check", "let me check"},
		{"OK, I'll check", "I'll check"},
		// A word that merely STARTS with a lead-in is not one.
		{"Software licenses are checked at build time", "Software licenses are checked at build time"},
	}
	for _, c := range leadIns {
		if got := toolNarrationStripLeadIn(c.text); got != c.want {
			t.Errorf("toolNarrationStripLeadIn(%q) = %q, want %q", c.text, got, c.want)
		}
	}

	// The decoration does not hide the promise.
	promises := []string{
		"- I'll read the entry point.",
		"* I'll read the entry point.",
		"1. I'll read the entry point.",
		"**I'll read the entry point.**",
		"> I'll read the entry point.",
	}
	for _, promise := range promises {
		if !toolNarrationOnly(promise) {
			t.Errorf("toolNarrationOnly(%q) = false, want true — the decoration hid the promise", promise)
		}
	}
}
