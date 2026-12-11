package executor

import (
	"testing"
	"time"

	"axonrouter/proxy/internal/lebrel"
)

// A connection without accounts is a bridge connection: the plain OpenAI
// forwarder serves it, exactly as before the native lane existed.
func TestNativeLebrelEnabled(t *testing.T) {
	tests := []struct {
		name     string
		connData map[string]any
		want     bool
	}{
		{name: "no provider data at all", connData: nil, want: false},
		{name: "an empty map", connData: map[string]any{}, want: false},
		{name: "no accounts field", connData: map[string]any{"baseUrl": "http://127.0.0.1:8897"}, want: false},
		{name: "a nil accounts field", connData: map[string]any{LebrelAccountsKey: nil}, want: false},
		{name: "an empty account list", connData: map[string]any{LebrelAccountsKey: []any{}}, want: false},
		{name: "one account", connData: map[string]any{LebrelAccountsKey: []any{
			map[string]any{"email": "a@example.com"},
		}}, want: true},
		{name: "a pasted account file", connData: map[string]any{
			LebrelAccountsKey: "{\"email\":\"a@example.com\"}\n",
		}, want: true},
		{name: "a typed account list", connData: map[string]any{
			LebrelAccountsKey: []lebrel.Account{{Email: "a@example.com"}},
		}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NativeLebrelEnabled(tt.connData); got != tt.want {
				t.Errorf("NativeLebrelEnabled() = %v, want %v", got, tt.want)
			}
		})
	}
}

// The account pool is read out of the connection's provider-specific data.
func TestLebrelAccountsFromConnData(t *testing.T) {
	tests := []struct {
		name     string
		connData map[string]any
		want     int
		wantErr  bool
	}{
		{name: "no provider data", connData: nil, want: 0},
		{name: "no accounts field", connData: map[string]any{"baseUrl": "x"}, want: 0},
		{
			name: "decoded accounts",
			connData: map[string]any{LebrelAccountsKey: []any{
				map[string]any{
					"email":    "a@example.com",
					"password": "pw",
					"cookies":  map[string]any{"__Secure-lebrel_identity.session_token": "tok"},
				},
			}},
			want: 1,
		},
		{
			name: "an account without an email is skipped",
			connData: map[string]any{LebrelAccountsKey: []any{
				map[string]any{"password": "pw"},
			}},
			want: 0,
		},
		{
			name:     "a pasted account file",
			connData: map[string]any{LebrelAccountsKey: "{\"email\":\"a@example.com\",\"cookies\":{\"__Secure-lebrel_identity.session_token\":\"tok\"}}\n"},
			want:     1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			accounts, err := LebrelAccountsFromConnData(tt.connData)
			if (err != nil) != tt.wantErr {
				t.Fatalf("LebrelAccountsFromConnData() error = %v, wantErr %v", err, tt.wantErr)
			}
			if len(accounts) != tt.want {
				t.Fatalf("LebrelAccountsFromConnData() returned %d accounts, want %d", len(accounts), tt.want)
			}
		})
	}
}

// The pool is kept per connection, so two connections never share a
// rotation state, and a connection whose accounts changed gets a fresh one.
func TestLebrelPoolForIsPerConnection(t *testing.T) {
	accountsA := []lebrel.Account{{
		Email:   "a@example.com",
		Cookies: map[string]string{"__Secure-lebrel_identity.session_token": "tok-a"},
	}}
	accountsB := []lebrel.Account{{
		Email:   "b@example.com",
		Cookies: map[string]string{"__Secure-lebrel_identity.session_token": "tok-b"},
	}}
	defer ForgetLebrelPool("conn-a")
	defer ForgetLebrelPool("conn-b")

	poolA := lebrelPoolFor("conn-a", accountsA)
	poolB := lebrelPoolFor("conn-b", accountsB)
	if poolA == poolB {
		t.Fatalf("two connections share one pool")
	}
	// The same connection with the same accounts keeps its pool: the turn
	// counters must survive a request.
	if again := lebrelPoolFor("conn-a", accountsA); again != poolA {
		t.Fatalf("the pool was rebuilt for an unchanged connection")
	}
	// A changed account list gets a fresh pool.
	changed := []lebrel.Account{{
		Email:   "a@example.com",
		Cookies: map[string]string{"__Secure-lebrel_identity.session_token": "tok-a2"},
	}}
	if fresh := lebrelPoolFor("conn-a", changed); fresh == poolA {
		t.Fatalf("the pool was kept for a changed account list")
	}
}

// The pool's rotation state survives a request, so the same account is not
// handed out twice.
func TestLebrelPoolKeepsItsRotationState(t *testing.T) {
	accounts := []lebrel.Account{{
		Email:   "a@example.com",
		Cookies: map[string]string{"__Secure-lebrel_identity.session_token": "tok-a"},
	}}
	defer ForgetLebrelPool("conn-rotation")
	pool := lebrelPoolFor("conn-rotation", accounts)
	first := pool.Candidates(time.Now())
	if len(first) != 1 {
		t.Fatalf("Candidates() returned %d accounts, want 1", len(first))
	}
	pool.NoteTurn(first[0].Email, time.Now())
	again := lebrelPoolFor("conn-rotation", accounts)
	if again != pool {
		t.Fatalf("the pool was rebuilt, so the turn counter was lost")
	}
	snapshot := again.Snapshot()
	if snapshot[0].TurnsUsed != 1 {
		t.Errorf("turns used = %d, want 1", snapshot[0].TurnsUsed)
	}
}
