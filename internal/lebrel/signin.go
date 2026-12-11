package lebrel

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// AccountFromMap reads one account out of a decoded JSON value.
//
// The dashboard and the connection rows carry the accounts as plain JSON,
// so the shape can be anything a JSON decoder produces. Only the fields the
// free path needs are read: the email, the password, the session cookies
// and the turn counters.
func AccountFromMap(value any) (Account, bool) {
	switch typed := value.(type) {
	case Account:
		return typed, true
	case map[string]any:
		account := Account{}
		account.Email, _ = typed["email"].(string)
		account.Password, _ = typed["password"].(string)
		account.APIKey, _ = typed["apiKey"].(string)
		if account.APIKey == "" {
			account.APIKey, _ = typed["api_key"].(string)
		}
		if cookies, ok := typed["cookies"].(map[string]any); ok {
			account.Cookies = map[string]string{}
			for name, cookie := range cookies {
				text, ok := cookie.(string)
				if !ok || text == "" {
					continue
				}
				account.Cookies[name] = text
			}
		}
		if turns, ok := typed["turnsUsed"].(int); ok {
			account.TurnsUsed = turns
		}
		if turns, ok := typed["turns_used"].(int); ok {
			account.TurnsUsed = turns
		}
		if day, ok := typed["day"].(string); ok {
			account.Day = day
		}
		if account.Email == "" {
			return Account{}, false
		}
		return account, true
	case string:
		// The operator pasted the bridge's account file.
		accounts, err := ParseAccountsJSONL([]byte(typed))
		if err != nil || len(accounts) == 0 {
			return Account{}, false
		}
		return accounts[0], true
	}
	return Account{}, false
}

// SignIn signs an account in and returns its fresh session cookies.
//
// This is the re-login path: a session cookie that went stale is not a dead
// account, it is a dead cookie, and the account's password buys a new one.
//
// The upstream's identity API is the one the web client uses. A human check
// is NOT solved here: the upstream asks for one on some accounts, and this
// path answers that refusal rather than trying to defeat the check.
func SignIn(ctx context.Context, client *http.Client, email, password string) (map[string]string, error) {
	if email == "" || password == "" {
		return nil, fmt.Errorf("lebrel: signing in needs an email and a password")
	}
	if client == nil {
		client = &http.Client{}
	}
	payload, err := json.Marshal(map[string]any{
		"email":      email,
		"password":   password,
		"rememberMe": true,
	})
	if err != nil {
		return nil, fmt.Errorf("lebrel: encode the sign-in request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, BaseURL+IdentityPath+"/sign-in/email", strings.NewReader(string(payload)))
	if err != nil {
		return nil, fmt.Errorf("lebrel: build the sign-in request: %w", err)
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lebrel: send the sign-in request: %w", err)
	}
	defer resp.Body.Close()
	cookies := map[string]string{}
	for _, cookie := range resp.Cookies() {
		if cookie.Value == "" {
			continue
		}
		cookies[cookie.Name] = cookie.Value
	}
	if resp.StatusCode != http.StatusOK {
		code, message := extractError(readAllCapped(resp))
		return nil, &UpstreamError{StatusCode: resp.StatusCode, Code: code, Message: message}
	}
	if sessionCookieValue(cookies) == "" {
		return nil, fmt.Errorf("lebrel: the sign-in returned no session cookie")
	}
	return cookies, nil
}

// readAllCapped reads a response body, capped.
func readAllCapped(resp *http.Response) []byte {
	if resp == nil || resp.Body == nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil
	}
	return body
}
