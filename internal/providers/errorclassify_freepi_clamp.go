package providers

// freePiUnparsedCooldownSeconds is the seat cooldown for a free-pi failure whose
// body carried no refusal envelope — an edge 403 HTML page, a proxy 502, a
// plain-text 404.
//
// Calling such a failure "unknown" and handing it to the generic rules is what
// parked whole accounts: 403 answers an account-wide lock, and 404 lands in the
// banned-account class, whose durable lock survives the 24h cooldown. free-pi's
// contract is closed and every verdict it defines is about one seat, so the
// unparsed case degrades to the safest seat-scoped verdict instead.
//
// The values stay short on purpose: the seat is parked for a couple of minutes,
// the rest of the catalogue keeps serving, and a service that keeps answering
// unparseable errors still surfaces through the dashboard Check.
func freePiUnparsedCooldownSeconds(statusCode int) int {
	switch {
	case statusCode == 429:
		// The service is throttling; the seat is the cheapest thing to park.
		return 120
	case statusCode == 401 || statusCode == 403:
		// Could be a lapsed session token. Never deactivate the key for it — the
		// Check button is what reports a dead token — but let the chain move on.
		return 300
	case statusCode == 404:
		// Generic rules read 404 as "the account is banned" (24h, durable). For
		// free-pi a 404 is an edge or path answer, not a ban.
		return 300
	case statusCode >= 500:
		return 60
	default:
		return 60
	}
}

// freePiUnparsedVerdict is the classification used when no envelope parsed.
func freePiUnparsedVerdict(statusCode, backoffLevel int) ErrorClassification {
	return ErrorClassification{
		ShouldFallback:  true,
		ModelScoped:     true,
		CooldownMs:      freePiUnparsedCooldownSeconds(statusCode) * 1000,
		NewBackoffLevel: backoffLevel,
	}
}
