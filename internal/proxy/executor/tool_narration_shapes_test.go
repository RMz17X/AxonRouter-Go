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
	}
	for _, promise := range promises {
		if !toolNarrationOnly(promise) {
			t.Errorf("toolNarrationOnly(%q) = false, want true — a promise must be retried", promise)
		}
	}
}
