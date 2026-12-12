package dashboard

import (
	"strings"

	"encoding/json/jsontext"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/models"
)

// lebrelSyncParseAccounts reads the account pool out of the payload.
//
// Two shapes are accepted: an array of account objects (what the sync job
// sends) and the bridge's JSONL text (what the operator's import takes).
// The array form is read through lebrel.AccountFromMap, so the field
// spellings are the ones the connection rows already use (email, password,
// cookies, apiKey/api_key, turnsUsed/turns_used, day).
//
// An entry that is not an account — no email, or a shape the reader cannot
// read — is skipped rather than fatal: the pool is the operator's asset and
// one bad entry must not cost the other ninety.
func lebrelSyncParseAccounts(value jsontext.Value) ([]lebrel.Account, int) {
	if len(value) == 0 {
		return nil, 0
	}
	trimmed := strings.TrimSpace(string(value))
	if trimmed == "" || trimmed == "null" {
		return nil, 0
	}
	// The JSONL form: a string holding one JSON object per line.
	if strings.HasPrefix(trimmed, "\"") {
		var text string
		if err := json.Unmarshal(value, &text); err == nil {
			parsed, err := lebrel.ParseAccountsJSONL([]byte(text))
			if err != nil {
				return nil, 0
			}
			return parsed, 0
		}
		return nil, 0
	}
	var items []any
	if err := json.Unmarshal(value, &items); err != nil {
		return nil, 0
	}
	accounts := make([]lebrel.Account, 0, len(items))
	invalid := 0
	for _, item := range items {
		account, ok := lebrel.AccountFromMap(item)
		if !ok {
			invalid++
			continue
		}
		accounts = append(accounts, account)
	}
	return accounts, invalid
}

// lebrelSyncStoredAccounts reads the accounts out of a stored connection row.
//
// It reads every shape the field has ever held: a per-account row's
// single-element array, the pool row's whole array, and the bridge's
// account file as plain text.
func lebrelSyncStoredAccounts(conn *models.ProviderConnection) []lebrel.Account {
	if conn == nil || conn.Data == "" {
		return nil
	}
	psd := dataMap(connDataMap(conn), "providerSpecificData")
	if psd == nil {
		return nil
	}
	accounts, err := lebrel.PoolAccountsFromConnData(psd)
	if err != nil {
		return nil
	}
	return accounts
}
