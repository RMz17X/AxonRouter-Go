//go:build minimaxlive

package dashboard

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"fmt"
	"os"
	"testing"
	"time"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Live proof that the claim lane renews an expired access token.
//
// The test takes the real MiniMax Code connection, ages its access token so
// upstream refuses it, and then runs the claim authenticator: the refusal
// must be answered with a refresh, the rotated token must land on the row,
// and the row must carry an expiry again.
//
// It runs against the REAL database on purpose: the refresh token rotates,
// so the renewed material has to land on the row the gateway itself reads.
// A throwaway schema would leave the live row holding a spent refresh token.
//
// It is behind the `minimaxlive` build tag and needs
// MINIMAX_LIVE_CONNECTION_ID plus a reachable PostgreSQL. It is not part of
// the ordinary suite: it spends a real single-use refresh token.
func TestLiveMiniMaxClaimRenewsExpiredToken(t *testing.T) {
	connID := os.Getenv("MINIMAX_LIVE_CONNECTION_ID")
	if connID == "" {
		t.Skip("MINIMAX_LIVE_CONNECTION_ID is not set")
	}

	dsn, err := dbtest.BaseDSN()
	if err != nil {
		t.Fatalf("resolve the database DSN: %v", err)
	}
	handle, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	t.Cleanup(func() { _ = handle.Close() })
	repo := db.NewRepo(handle)

	row, err := repo.GetProviderConnectionByID(connID)
	if err != nil || row == nil {
		t.Fatalf("read live connection %s: %v", connID, err)
	}

	raw := map[string]any{}
	if err := json.Unmarshal([]byte(row.Data), &raw); err != nil {
		t.Fatalf("decode live data: %v", err)
	}
	original, _ := raw["refreshToken"].(string)
	if original == "" {
		t.Skip("the live connection carries no refresh token")
	}

	// Age the access token so upstream refuses it, and stamp an expiry in
	// the past: that is the state the nightly sweep found every time.
	raw["accessToken"] = "aged-out-access-token"
	raw["expiresAt"] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	aged, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("encode aged data: %v", err)
	}
	if err := repo.UpdateConnectionData(connID, string(aged)); err != nil {
		t.Fatalf("age the access token: %v", err)
	}

	stored, err := repo.GetProviderConnectionByID(connID)
	if err != nil || stored == nil {
		t.Fatalf("re-read connection: %v", err)
	}

	auth := newMiniMaxClaimAuth(repo, stored)
	auth.prepare(context.Background())

	if auth.accessToken() == "aged-out-access-token" {
		t.Fatal("the aged access token was still presented to upstream")
	}

	after, err := repo.GetProviderConnectionByID(connID)
	if err != nil || after == nil {
		t.Fatalf("re-read connection: %v", err)
	}
	afterRaw := map[string]any{}
	if err := json.Unmarshal([]byte(after.Data), &afterRaw); err != nil {
		t.Fatalf("decode stored data: %v", err)
	}
	if got, _ := afterRaw["accessToken"].(string); got == "aged-out-access-token" {
		t.Error("the aged access token is still on the row")
	}
	if got, _ := afterRaw["expiresAt"].(string); got == "" {
		t.Error("the refresh wrote no expiry: the background refresher would skip this row forever")
	}
	fmt.Printf("renewed: expiresAt=%v expiresIn=%v\n", afterRaw["expiresAt"], afterRaw["expiresIn"])
}
