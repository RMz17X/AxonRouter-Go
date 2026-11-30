package media

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"axonrouter/proxy/internal/handlers/chat"
	"axonrouter/proxy/internal/handlerutil"
	"axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/models"
)

const (
	miniMaxGlobalSearchURL = "https://api.minimax.io/v1/coding_plan/search"
	miniMaxCNSearchURL     = "https://api.minimaxi.com/v1/coding_plan/search"
)

// miniMaxSearchEndpointOverride allows unit tests to point MiniMax search at an httptest server.
var miniMaxSearchEndpointOverride string

func isMiniMaxSearchProvider(provider string) bool {
	switch provider {
	case "minimax", "minimax-cn", "minimax-code", "minimax-code-global":
		return true
	default:
		return false
	}
}

func miniMaxSearchURL(provider string) string {
	if miniMaxSearchEndpointOverride != "" {
		return miniMaxSearchEndpointOverride
	}
	switch provider {
	case "minimax-cn", "minimax-code":
		return miniMaxCNSearchURL
	default:
		return miniMaxGlobalSearchURL
	}
}

type miniMaxSearchResponse struct {
	Organic []struct {
		Title   string `json:"title"`
		Link    string `json:"link"`
		Snippet string `json:"snippet"`
		Date    string `json:"date"`
	} `json:"organic"`
	BaseResp *struct {
		StatusCode int    `json:"status_code"`
		StatusMsg  string `json:"status_msg"`
	} `json:"base_resp"`
}

func (h *MediaHandler) handleMiniMaxSearch(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo) error {
	var reqBody struct {
		Query      string `json:"query"`
		Prompt     string `json:"prompt"`
		MaxResults int    `json:"max_results"`
	}
	_ = json.Unmarshal(body, &reqBody)
	query := sanitizeSearchQuery(reqBody.Query)
	if query == "" {
		query = sanitizeSearchQuery(reqBody.Prompt)
	}
	if query == "" {
		return searchError(http.StatusBadRequest, "missing query in search request")
	}
	limit := reqBody.MaxResults
	if limit <= 0 {
		limit = defaultSearchMaxResults
	}
	if limit > maxSearchMaxResults {
		limit = maxSearchMaxResults
	}

	excludeIDs := []string{}
	usePinned := modelInfo.ConnectionID != ""
	var lastErr *searchUpstreamError
	for {
		conn, connData, err := h.ChatH.GetBestConnectionWithContext(r.Context(), modelInfo.Provider, modelInfo.ConnectionID, excludeIDs, modelInfo.Model)
		if err != nil || conn == nil {
			if lastErr != nil {
				return searchError(lastErr.Status, fmt.Sprintf("all %s accounts failed, last error: %s", modelInfo.Provider, lastErr.Message))
			}
			return searchError(http.StatusBadRequest, fmt.Sprintf("no active connection for %s: %v", modelInfo.Provider, err))
		}

		attemptErr := h.tryMiniMaxSearchConn(w, r, modelInfo.Provider, query, limit, conn, connData)
		if attemptErr == nil {
			return nil
		}
		lastErr = attemptErr
		if usePinned || !attemptErr.Retryable {
			return lastErr
		}
		excludeIDs = append(excludeIDs, conn.ID)
	}
}

func (h *MediaHandler) tryMiniMaxSearchConn(w http.ResponseWriter, r *http.Request, provider, query string, maxResults int, conn *models.ProviderConnection, connData *chat.ConnectionData) *searchUpstreamError {
	startTime := time.Now()

	token := strings.TrimSpace(chat.ExtractAPIKey(connData))
	if token == "" {
		return &searchUpstreamError{Status: http.StatusUnauthorized, Message: "missing MiniMax API key or access token", Retryable: true}
	}

	client, err := h.ChatH.GetClientForConnection(connData)
	if err != nil {
		return &searchUpstreamError{Status: http.StatusBadGateway, Message: err.Error(), Retryable: true}
	}
	if client == nil {
		client = http.DefaultClient
	}

	payload, err := json.Marshal(map[string]string{"q": query})
	if err != nil {
		return &searchUpstreamError{Status: http.StatusInternalServerError, Message: err.Error(), Retryable: false}
	}

	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, miniMaxSearchURL(provider), bytes.NewReader(payload))
	if err != nil {
		return &searchUpstreamError{Status: http.StatusInternalServerError, Message: err.Error(), Retryable: false}
	}
	upReq.Header.Set("Authorization", "Bearer "+token)
	upReq.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(upReq)
	if err != nil {
		return &searchUpstreamError{Status: http.StatusBadGateway, Message: "minimax search request failed: " + err.Error(), Retryable: true}
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode != http.StatusOK {
		retryable := resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusUnprocessableEntity
		return &searchUpstreamError{
			Status:    resp.StatusCode,
			Message:   fmt.Sprintf("minimax search HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody))),
			Retryable: retryable,
		}
	}

	var parsed miniMaxSearchResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return &searchUpstreamError{Status: http.StatusBadGateway, Message: "invalid minimax search JSON: " + err.Error(), Retryable: true}
	}
	if parsed.BaseResp != nil && parsed.BaseResp.StatusCode != 0 {
		status := http.StatusBadGateway
		if parsed.BaseResp.StatusCode == 1004 {
			status = http.StatusUnauthorized
		}
		return &searchUpstreamError{
			Status:    status,
			Message:   fmt.Sprintf("minimax search error %d: %s", parsed.BaseResp.StatusCode, parsed.BaseResp.StatusMsg),
			Retryable: true,
		}
	}

	if h.Repo != nil {
		h.Repo.UpdateConnectionLastUsed(conn.ID)
	}

	retrievedAt := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	count := min(len(parsed.Organic), maxResults)
	results := make([]SearchResult, 0, count)
	for i := 0; i < count; i++ {
		item := parsed.Organic[i]
		var publishedAt any
		if item.Date != "" {
			publishedAt = item.Date
		}
		results = append(results, SearchResult{
			Title:       item.Title,
			URL:         item.Link,
			Snippet:     item.Snippet,
			Position:    i + 1,
			PublishedAt: publishedAt,
			Content:     item.Snippet,
			Metadata:    map[string]any{},
			Citation: SearchCitation{
				Provider:    provider,
				RetrievedAt: retrievedAt,
				Rank:        i + 1,
			},
		})
	}

	responseTimeMs := time.Since(startTime).Milliseconds()
	log.Info("request", "POST /v1/search", "provider", provider, "query", query, "results", len(results), "conn", conn.ID[:min(8, len(conn.ID))])
	handlerutil.WriteJSON(w, http.StatusOK, SearchResponse{
		Provider: provider,
		Query:    query,
		Results:  results,
		Usage: SearchUsage{
			QueriesUsed: 1,
		},
		Metrics: SearchMetrics{
			ResponseTimeMS:    responseTimeMs,
			UpstreamLatencyMS: responseTimeMs,
		},
		Errors: []any{},
	})
	return nil
}
