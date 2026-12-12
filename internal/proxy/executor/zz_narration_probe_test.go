package executor

import (
	"fmt"
	"testing"
)

func TestZZDirect(t *testing.T) {
	for _, s := range []string{
		"I'll check the logs and they show three errors.",
		"I'll read the config; it names two providers.",
		"Reading the file has 42 lines.",
	} {
		h, r := toolNarrationSplitFirstSentence(s)
		fmt.Printf("only=%-5v head=%-30q rest=%-20q claim=%v\n",
			toolNarrationOnly(s), h, r, toolNarrationClaim.MatchString(r))
	}
}
