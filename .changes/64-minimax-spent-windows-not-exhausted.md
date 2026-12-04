### Fixed

- **MiniMax spent M Plan windows no longer flag the account exhausted.** M Plan windows are 0–100 rate windows whose `remaining` hits exactly 0 when spent, so a spent window put a "Quota Exhausted (0%)" badge on accounts whose credits balance was healthy. On MiniMax Code providers only the credit row (`isCreditBalance`) may flag exhaustion now; windows keep their own reset countdown. The quota tracker's empty state also stops accusing unread accounts: it says the quota hasn't been read yet, or shows the read error.
