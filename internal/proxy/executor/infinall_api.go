package executor

import (
	"bytes"
	"context"
	"encoding/base64"
	json "encoding/json/v2"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/proxy"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"
)

const infinallMaxCacheEntries = 1024

type infinallTokenState struct {
	accessToken  string
	refreshToken string
	expiresAt    int64
}

var (
	infinallCacheMu      sync.RWMutex
	infinallTokenCache   = make(map[string]infinallTokenState)
	infinallAliasCache   = make(map[string]string)
	infinallRefreshGroup singleflight.Group
)

func infinallTokenKey(req *Request, cred infinallCred) string {
	if req != nil && req.ConnectionID != "" {
		return "conn:" + req.ConnectionID
	}
	return "rt:" + cred.refreshToken
}

func infinallStoreCacheLocked(key string, state infinallTokenState, oldRT string) {
	if len(infinallTokenCache) >= infinallMaxCacheEntries {
		now := time.Now().Unix()
		for k, v := range infinallTokenCache {
			if v.expiresAt <= now {
				delete(infinallTokenCache, k)
			}
		}
		if len(infinallTokenCache) >= infinallMaxCacheEntries {
			clear(infinallTokenCache)
			clear(infinallAliasCache)
		}
	}
	infinallTokenCache[key] = state
	if oldRT != "" && state.refreshToken != "" && state.refreshToken != oldRT {
		if len(infinallAliasCache) >= infinallMaxCacheEntries {
			clear(infinallAliasCache)
		}
		infinallAliasCache[oldRT] = state.refreshToken
	}
}

// RecordInfinallRefresh records a rotated refresh token and minted access token
// into the in-process cache (used by validation probes before a connection is saved).
func RecordInfinallRefresh(oldRT, newRT, accessToken string, expiresAt int64) {
	if oldRT == "" || accessToken == "" {
		return
	}
	if newRT == "" {
		newRT = oldRT
	}
	state := infinallTokenState{
		accessToken:  accessToken,
		refreshToken: newRT,
		expiresAt:    expiresAt,
	}
	infinallCacheMu.Lock()
	defer infinallCacheMu.Unlock()
	infinallStoreCacheLocked("rt:"+oldRT, state, oldRT)
	if newRT != oldRT {
		infinallStoreCacheLocked("rt:"+newRT, state, "")
	}
}

// InfinallJWTExp extracts the exp claim from a JWT without verifying its signature.
func InfinallJWTExp(token string) int64 {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return 0
	}
	raw := parts[1]
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		if m := len(raw) % 4; m != 0 {
			raw += strings.Repeat("=", 4-m)
		}
		decoded, err = base64.URLEncoding.DecodeString(raw)
		if err != nil {
			return 0
		}
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(decoded, &claims); err != nil {
		return 0
	}
	return claims.Exp
}

func infinallAccessToken(ctx context.Context, client *http.Client, baseURL string, req *Request, cred infinallCred, force bool) (string, error) {
	key := infinallTokenKey(req, cred)
	now := time.Now().Unix()

	seed := infinallLoadSeedState(key, cred)
	if !force && seed.accessToken != "" && seed.expiresAt-now > 120 {
		if seed.refreshToken != "" && cred.refreshToken != "" && seed.refreshToken != cred.refreshToken &&
			req != nil && req.ConnUpdater != nil && req.ConnectionID != "" {
			infinallPersistRotatedToken(req.ConnUpdater, req.ConnectionID, seed)
		}
		return seed.accessToken, nil
	}

	// Per-key singleflight collapses concurrent refreshes on the same account
	// without blocking unrelated Infinall accounts.
	sfKey := key
	if force {
		sfKey += ":force"
	}
	res, err, _ := infinallRefreshGroup.Do(sfKey, func() (any, error) {
		fresh := infinallLoadSeedState(key, cred)
		if !force && fresh.accessToken != "" && fresh.expiresAt-time.Now().Unix() > 120 {
			return fresh.accessToken, nil
		}
		rt := fresh.refreshToken
		if rt == "" {
			rt = cred.refreshToken
		}

		access, newRT, exp, err := infinallRefreshRequest(ctx, client, baseURL, cred.userAgent, rt)
		if err != nil {
			return "", err
		}
		if newRT == "" {
			newRT = rt
		}
		state := infinallTokenState{
			accessToken:  access,
			refreshToken: newRT,
			expiresAt:    exp,
		}
		infinallCacheMu.Lock()
		infinallStoreCacheLocked(key, state, cred.refreshToken)
		infinallCacheMu.Unlock()

		if newRT != rt && req != nil && req.ConnUpdater != nil && req.ConnectionID != "" {
			infinallPersistRotatedToken(req.ConnUpdater, req.ConnectionID, state)
		}
		return state.accessToken, nil
	})
	if err != nil {
		return "", err
	}
	return res.(string), nil
}

func infinallLoadSeedState(key string, cred infinallCred) infinallTokenState {
	infinallCacheMu.RLock()
	if s, ok := infinallTokenCache[key]; ok && s.refreshToken != "" {
		infinallCacheMu.RUnlock()
		return s
	}
	if s, ok := infinallTokenCache["rt:"+cred.refreshToken]; ok && s.refreshToken != "" {
		infinallCacheMu.RUnlock()
		infinallCacheMu.Lock()
		infinallStoreCacheLocked(key, s, "")
		infinallCacheMu.Unlock()
		return s
	}
	rt := cred.refreshToken
	if mapped, ok := infinallAliasCache[rt]; ok && mapped != "" {
		rt = mapped
	}
	infinallCacheMu.RUnlock()

	return infinallTokenState{
		accessToken:  cred.accessToken,
		refreshToken: rt,
		expiresAt:    cred.tokenExpiresAt,
	}
}

func infinallRefreshRequest(ctx context.Context, client *http.Client, baseURL, ua, refreshToken string) (accessToken, newRefreshToken string, exp int64, err error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/auth/refresh", nil)
	if err != nil {
		return "", "", 0, proxy.UpstreamFailure(http.StatusInternalServerError, "infinall: build refresh request: "+err.Error())
	}
	httpReq.Header.Set("User-Agent", ua)
	httpReq.Header.Set("Cookie", "refresh_token="+refreshToken)

	resp, err := client.Do(httpReq)
	if err != nil {
		return "", "", 0, proxy.UpstreamFailure(http.StatusBadGateway, "infinall: token refresh failed: "+err.Error())
	}
	defer func() { _ = resp.Body.Close() }()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", "", 0, infinallStatusFailure(resp.StatusCode, string(body))
	}

	var parsed struct {
		Data struct {
			AccessToken string `json:"accessToken"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || parsed.Data.AccessToken == "" {
		return "", "", 0, proxy.UpstreamFailure(http.StatusBadGateway, "infinall: token refresh returned no accessToken")
	}

	for _, c := range resp.Cookies() {
		if c.Name == "refresh_token" && strings.TrimSpace(c.Value) != "" {
			newRefreshToken = strings.TrimSpace(c.Value)
			break
		}
	}
	exp = InfinallJWTExp(parsed.Data.AccessToken)
	if exp <= 0 {
		exp = time.Now().Unix() + 900
	}
	return parsed.Data.AccessToken, newRefreshToken, exp, nil
}

func infinallPersistRotatedToken(updater ConnectionUpdater, connID string, state infinallTokenState) {
	conn, err := updater.GetProviderConnectionByID(connID)
	if err != nil || conn == nil {
		return
	}
	raw := map[string]any{}
	if conn.Data != "" {
		if err := json.Unmarshal([]byte(conn.Data), &raw); err != nil {
			return
		}
	}
	raw["apiKey"] = state.refreshToken
	psd, _ := raw["providerSpecificData"].(map[string]any)
	if psd == nil {
		psd = map[string]any{}
	}
	psd["refreshToken"] = state.refreshToken
	psd["accessToken"] = state.accessToken
	psd["tokenExpiresAt"] = state.expiresAt
	raw["providerSpecificData"] = psd

	encoded, err := json.Marshal(raw)
	if err != nil {
		return
	}
	if err := updater.UpdateConnectionData(connID, string(encoded)); err != nil {
		log.Warn("infinall", "failed to persist rotated refresh_token", "conn", connID, "error", err)
	}
}

func infinallDoChat(ctx context.Context, client *http.Client, baseURL string, req *Request, cred infinallCred, model, message string, history []infinallMessage, userSeq int, title string) (*http.Response, error) {
	token, err := infinallAccessToken(ctx, client, baseURL, req, cred, false)
	if err != nil {
		return nil, err
	}
	resp, status, err := infinallRunChat(ctx, client, baseURL, cred.userAgent, token, model, message, history, userSeq, title)
	if err != nil && status == http.StatusUnauthorized {
		token, err = infinallAccessToken(ctx, client, baseURL, req, cred, true)
		if err != nil {
			return nil, err
		}
		resp, _, err = infinallRunChat(ctx, client, baseURL, cred.userAgent, token, model, message, history, userSeq, title)
	}
	return resp, err
}

func infinallRunChat(ctx context.Context, client *http.Client, baseURL, ua, token, model, message string, history []infinallMessage, userSeq int, title string) (*http.Response, int, error) {
	historyJSON, err := json.Marshal(history)
	if err != nil {
		return nil, http.StatusInternalServerError, proxy.UpstreamFailure(http.StatusInternalServerError, "infinall: marshal history: "+err.Error())
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fields := [][2]string{
		{"message", message},
		{"conversation_id", "conversation-" + uuid.NewString()},
		{"model", model},
		{"history", string(historyJSON)},
		{"doc_ids", "[]"},
		{"user_seq", strconv.Itoa(userSeq)},
		{"brand_id", ""},
		{"web_search", "false"},
		{"title", title},
		{"time_zone", "Asia/Jakarta"},
	}
	for _, f := range fields {
		if err := mw.WriteField(f[0], f[1]); err != nil {
			return nil, http.StatusInternalServerError, proxy.UpstreamFailure(http.StatusInternalServerError, "infinall: build multipart: "+err.Error())
		}
	}
	if err := mw.Close(); err != nil {
		return nil, http.StatusInternalServerError, proxy.UpstreamFailure(http.StatusInternalServerError, "infinall: close multipart: "+err.Error())
	}

	chatCtx, cancel := context.WithTimeout(ctx, infinallChatTimeout)
	defer cancel()

	chatReq, err := http.NewRequestWithContext(chatCtx, http.MethodPost, baseURL+"/chat/api/chat", &buf)
	if err != nil {
		return nil, http.StatusInternalServerError, proxy.UpstreamFailure(http.StatusInternalServerError, "infinall: build chat request: "+err.Error())
	}
	chatReq.Header.Set("User-Agent", ua)
	chatReq.Header.Set("Authorization", "Bearer "+token)
	chatReq.Header.Set("Content-Type", mw.FormDataContentType())

	chatResp, err := client.Do(chatReq)
	if err != nil {
		return nil, http.StatusBadGateway, proxy.UpstreamFailure(http.StatusBadGateway, "infinall: chat request failed: "+err.Error())
	}
	chatBody, _ := io.ReadAll(io.LimitReader(chatResp.Body, 1<<20))
	_ = chatResp.Body.Close()

	if chatResp.StatusCode != http.StatusOK {
		return nil, chatResp.StatusCode, infinallStatusFailure(chatResp.StatusCode, string(chatBody))
	}

	var parsed struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(chatBody, &parsed); err != nil || parsed.RunID == "" {
		return nil, http.StatusBadGateway, proxy.UpstreamFailure(http.StatusBadGateway, "infinall: no run_id in response")
	}

	evReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/chat/api/runs/"+parsed.RunID+"/events?after=0", nil)
	if err != nil {
		return nil, http.StatusInternalServerError, proxy.UpstreamFailure(http.StatusInternalServerError, "infinall: build events request: "+err.Error())
	}
	evReq.Header.Set("User-Agent", ua)
	evReq.Header.Set("Authorization", "Bearer "+token)

	evResp, err := client.Do(evReq)
	if err != nil {
		return nil, http.StatusBadGateway, proxy.UpstreamFailure(http.StatusBadGateway, "infinall: events request failed: "+err.Error())
	}
	if evResp.StatusCode != http.StatusOK {
		evBody, _ := io.ReadAll(io.LimitReader(evResp.Body, 4096))
		_ = evResp.Body.Close()
		return nil, evResp.StatusCode, infinallStatusFailure(evResp.StatusCode, string(evBody))
	}
	return evResp, http.StatusOK, nil
}

func infinallStatusFailure(status int, body string) error {
	snippet := strings.TrimSpace(body)
	if len(snippet) > 300 {
		snippet = snippet[:300]
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return proxy.UpstreamFailure(status, "infinall auth failed — refresh_token may be expired or rotated: "+snippet)
	case http.StatusTooManyRequests:
		return proxy.UpstreamFailure(status, "infinall rate limited: "+snippet)
	default:
		return proxy.UpstreamFailure(status, fmt.Sprintf("infinall upstream HTTP %d: %s", status, snippet))
	}
}
