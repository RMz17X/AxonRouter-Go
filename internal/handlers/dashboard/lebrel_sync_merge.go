package dashboard

import (
	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/models"
)

// lebrelMergeAccountCounters folds one account's chat and picture counters over
// the stored row and the live pool.
//
// The two allowances are merged independently, because the upstream meters
// them independently: a source that only knows the chat counter must not drag
// the picture counter backwards, and the reverse. Both follow the same rule —
// the newest day wins, and on that day the highest count wins — so a source
// with no reading of one allowance (an empty day, zero used) never overrides a
// day the gateway has actually spent.
func lebrelMergeAccountCounters(account lebrel.Account, stored, live *lebrel.Account) lebrel.Account {
	chat := []lebrelCounter{{day: account.Day, used: account.TurnsUsed}}
	pictures := []lebrelCounter{{day: account.ImageDay, used: account.ImagesUsed}}
	if stored != nil {
		chat = append(chat, lebrelCounter{day: stored.Day, used: stored.TurnsUsed})
		pictures = append(pictures, lebrelCounter{day: stored.ImageDay, used: stored.ImagesUsed})
	}
	if live != nil {
		chat = append(chat, lebrelCounter{day: live.Day, used: live.TurnsUsed})
		pictures = append(pictures, lebrelCounter{day: live.ImageDay, used: live.ImagesUsed})
	}
	account.Day, account.TurnsUsed = lebrelCounterMax(chat)
	account.ImageDay, account.ImagesUsed = lebrelCounterMax(pictures)
	return account
}

// lebrelSyncMergeSession folds the session and the death mark of one
// account.
//
// The session that was issued last wins, and the death mark is decided
// against that session: an account marked dead comes back only when the
// winning session was issued after it died.
//
// The candidates are the incoming account, the stored row's account and
// the live pool's account. The live pool is the gateway's own truth — it
// holds the cookie the gateway renewed a moment ago, which the row has
// not caught up with yet — so it is folded in the same way as the row.
func lebrelSyncMergeSession(account lebrel.Account, stored, live map[string]lebrel.Account) lebrel.Account {
	// The dead mark travels with the account it describes, so the newest
	// mark wins: the gateway marks an account dead at the moment it saw
	// the refusal, and a sync that never heard of the refusal carries no
	// mark at all.
	deadAt := account.DeadAt
	if prior, ok := stored[account.Email]; ok && prior.DeadAt != "" {
		deadAt = lebrelNewerMark(deadAt, prior.DeadAt)
	}
	if prior, ok := live[account.Email]; ok && prior.DeadAt != "" {
		deadAt = lebrelNewerMark(deadAt, prior.DeadAt)
	}

	// The session that was issued last wins.
	winner := account
	if prior, ok := stored[account.Email]; ok {
		winner = lebrel.MergeSession(winner, prior)
	}
	if prior, ok := live[account.Email]; ok {
		winner = lebrel.MergeSession(winner, prior)
	}
	winner.DeadAt = deadAt

	// The death mark is the verdict against the winning session: the
	// account comes back only when the session it now holds was issued
	// after the account died.
	if winner.DeadAt != "" {
		dead := lebrel.MarkerTime(winner.DeadAt)
		fresh := lebrel.MarkerTime(winner.SessionUpdatedAt)
		if !dead.IsZero() && fresh.After(dead) {
			winner.DeadAt = ""
		}
	}
	return winner
}

// lebrelNewerMark returns the newer of two markers.
//
// An empty marker is the oldest of all: it says "nothing was marked here",
// not "marked at the epoch".
func lebrelNewerMark(a, b string) string {
	if b == "" {
		return a
	}
	if a == "" {
		return b
	}
	return lebrel.NewerMarker(a, b)
}

// lebrelCounter is one account's turn counter and the day it belongs to.
type lebrelCounter struct {
	// day is the UTC day (YYYY-MM-DD) the counter belongs to.
	day string
	// used is how many turns were spent on that day.
	used int
}

// lebrelCounterMax folds counters into the one that counts.
//
// The newest day wins, and on that day the highest count wins. The day
// strings are YYYY-MM-DD, so their order is their chronology. An empty day
// is the oldest of all: it means "no day was recorded", not "day zero".
func lebrelCounterMax(counters []lebrelCounter) (string, int) {
	best := lebrelCounter{}
	for _, counter := range counters {
		if counter.day > best.day || (counter.day == best.day && counter.used > best.used) {
			best = counter
		}
	}
	return best.day, best.used
}

// lebrelSyncMergeAccounts merges the incoming accounts into the stored ones.
//
// The rule the sync has to honour: the turn counter is the free allowance,
// and it must never move BACKWARDS. The gateway spends turns the source
// never sees, so an incoming counter of 3 against a stored counter of 7
// means "3 of the 7 turns are accounted for", not "the account spent 3".
//
// The counters are therefore folded over the days they belong to:
//
//   - same day: the higher count wins.
//   - a different day: the NEWER day wins outright. The older day's
//     counter is spent allowance of a day that is over, and the upstream
//     resets the allowance at 00:00 UTC, exactly like the gateway's own
//     Account.RollDay.
//
// Three sources are folded: the stored row, the live in-memory pool (the
// gateway's own spend, which is ahead of the row by at most the turn that
// is in flight), and the incoming payload.
//
// The SESSION is merged by freshness, and the DEATH MARK with it:
//
//   - the session that was issued LAST wins. The gateway renews a stale
//     cookie itself and times it; the Collector refreshes the same
//     accounts on its own schedule and times them. Without this rule the
//     sync would roll a cookie the gateway just renewed back to the
//     Collector's older one — the exact failure the persistence exists to
//     prevent.
//   - a dead account stays dead unless the incoming session is FRESHER
//     than its death mark. A sync that carries the same stale cookie
//     cannot bring the account back, and a sync that carries a fresher one
//     means somebody actually re-signed the account in.
func (h *DashboardHandler) lebrelSyncMergeAccounts(existing *models.ProviderConnection,
	incoming []lebrel.Account, stored, live map[string]lebrel.Account) ([]lebrel.Account, bool) {
	merged := make([]lebrel.Account, 0, len(incoming))
	for _, account := range incoming {
		prior, hasStored := stored[account.Email]
		liveAccount, hasLive := live[account.Email]
		var storedPtr, livePtr *lebrel.Account
		if hasStored {
			storedPtr = &prior
		}
		if hasLive {
			livePtr = &liveAccount
		}
		// The counters and the session are merged separately: a counter
		// never moves backwards, and a cookie never moves backwards
		// either. Both read the same three sources.
		account = lebrelMergeAccountCounters(account, storedPtr, livePtr)
		merged = append(merged, lebrelSyncMergeSession(account, stored, live))
	}
	return merged, existing != nil
}
