package app

import (
	"axonrouter/proxy/internal/handlerutil"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.uber.org/fx"

	"axonrouter/proxy/internal/config"
	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/handlers/chat"
	"axonrouter/proxy/internal/handlers/dashboard"
	applog "axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/middleware"
	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/proxy/executor"
	"axonrouter/proxy/internal/proxy/oauth"
	"axonrouter/proxy/internal/proxy/smart"
	"axonrouter/proxy/internal/schedule"
	"axonrouter/proxy/internal/shutdown"
	"axonrouter/proxy/internal/updater"
	"axonrouter/proxy/internal/uptime"
)

// ServerModule provides *http.Server and manages its lifecycle and background tasks.
var ServerModule = fx.Module("server",
	fx.Provide(
		dashboard.NewMiniMaxClaimLease,
		ProvideServer,
	),
	fx.Invoke(
		func(*http.Server) {},
	),
)

// ServerParams defines inputs for constructing the HTTP server and lifecycle hooks.
type ServerParams struct {
	fx.In

	Lifecycle fx.Lifecycle
	Config    *config.Config
	Repo      *db.Repo
	Handler   http.Handler
	CLIParams CLIParams
	// ChatHandler is the engine's chat handler. The auto-ping scheduler sends
	// its pings through it, so a ping uses the same credential resolution and
	// the same provider executors as real traffic. It is optional: a server
	// built without one (the tests) simply runs no ping loop.
	//
	// It is the SAME instance the routes are mounted on — the one
	// handlers.SetupServerRouter returns — not a second one built here. A second
	// chat handler is a second PersistentStore over the same database with
	// its own in-memory LRU, so the dashboard would report zero entries while
	// the engine served hits.
	ChatHandler *chat.ChatHandler `optional:"true"`

	// ClaimLease serialises the daily MiniMax auto-claim sweep across
	// replicas that share this database, so a two-replica stack does not
	// read upstream for every account twice and race the same claim call.
	// Provided by this module (dashboard.NewMiniMaxClaimLease).
	ClaimLease *dashboard.MiniMaxClaimLease
}

// Server timeouts are fixed rather than configurable on purpose: the values
// below bound how long one client can hold one connection, so making them
// tunable would put a Slowloris knob in reach of anyone who edits .env.
const (
	// serverReadHeaderTimeout caps how long a client may take to finish
	// sending request headers. Same value as the OAuth callback listener in
	// internal/proxy/oauth/codex_proxy.go.
	serverReadHeaderTimeout = 10 * time.Second
	// serverIdleTimeout closes keep-alive connections with no request in
	// flight. It does not apply while a request is being served, so SSE and
	// WebSocket streams run to their natural end.
	serverIdleTimeout = 120 * time.Second
	// serverMaxHeaderBytes states the header limit the gateway intends.
	// It does not close a hole: net/http falls back to
	// http.DefaultMaxHeaderBytes (1 MiB) when this is zero, so the enforced
	// value is the same either way. Pinning it keeps the limit a decision
	// here rather than a stdlib default this repo never reviewed.
	serverMaxHeaderBytes = 1 << 20
)

// shutdownGraceSeconds is the drain window on SIGTERM/SIGINT (P3,
// cluster readiness): how long the shutdown hook waits for in-flight
// requests — above all SSE streams — to finish before the server is
// force-closed. The sequence inside the window: shutdown.Cancel()
// signals every stream to end after its current chunk (handlers emit a
// final [DONE]), keep-alives are refused so idle connections leave at
// once, and http.Server.Shutdown then waits only for what is genuinely
// still running — an idle process exits immediately, the window is a
// ceiling, not a pause. A stream or request still alive at the ceiling
// is cut. 30 s covers a long generation's tail; the compose stacks
// (P5) set their stop grace period to match. SHUTDOWN_GRACE_SECONDS
// overrides for operators whose longest requests run longer.
const defaultShutdownGraceSeconds = 30

func shutdownGrace() time.Duration {
	if raw := os.Getenv("SHUTDOWN_GRACE_SECONDS"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return defaultShutdownGraceSeconds * time.Second
}

// StopBudget is the total time the process gives fxApp.Stop to drain:
// the server's own shutdown grace plus headroom for the remaining
// lifecycle hooks (usage flush, database close). The stop context in
// main must never be SHORTER than the server grace — at 20s against a
// 30s grace, every stop under streaming load burned the whole budget,
// fx reported context deadline exceeded, and main exited 1 on an
// intentional shutdown, making a planned stop look like a crash.
func StopBudget() time.Duration {
	return shutdownGrace() + 15*time.Second
}

// ProvideServer creates *http.Server and registers lifecycle hooks.
func ProvideServer(p ServerParams) *http.Server {
	var addr string
	if p.Config.Host != "" {
		addr = net.JoinHostPort(p.Config.Host, strconv.Itoa(p.Config.Port))
	} else {
		addr = fmt.Sprintf(":%d", p.Config.Port)
	}
	server := &http.Server{
		Addr:    addr,
		Handler: p.Handler,
		// WriteTimeout stays unset on purpose: internal/proxy/stall.go lets an
		// SSE stream idle for DefaultStallTimeout (6 minutes), and a write
		// deadline would sever those streams mid-response.
		ReadHeaderTimeout: serverReadHeaderTimeout,
		IdleTimeout:       serverIdleTimeout,
		MaxHeaderBytes:    serverMaxHeaderBytes,
	}

	p.Lifecycle.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			autoUpdate := p.CLIParams.AutoUpdate
			if !autoUpdate && p.Repo != nil {
				if settings, sErr := p.Repo.GetSettings(); sErr == nil && settings != nil {
					autoUpdate = settings.AutoUpdate
				}
			}
			// Durable routing log (operator request, 2026-11-06): mirror
			// log output into a rotating file under the data dir so a
			// routing incident can be analysed from disk afterwards
			// instead of relying on the in-memory console ring.
			// AXONROUTER_LOG_FILE overrides the path; "off" disables.
			if logFile := os.Getenv("AXONROUTER_LOG_FILE"); logFile != "off" {
				if logFile == "" {
					logFile = filepath.Join(config.ResolveDataDir(), "logs", "routing.log")
				}
				if err := applog.EnableFileLog(logFile); err != nil {
					log.Printf("[log] file logging disabled: %v", err)
				} else {
					log.Printf("[log] routing log file: %s", logFile)
				}
				// The console ring is memory-only and shallow (200
				// lines), so the structured console entries get their
				// own file beside the routing log: same 4 MiB
				// rotation, rehydrated into the ring at boot and
				// searched by the console-logs handler, which makes a
				// request's trail readable long after the ring has
				// rolled past it.
				consoleFile := filepath.Join(filepath.Dir(logFile), "console.jsonl")
				if err := applog.EnableConsoleFileLog(consoleFile); err != nil {
					log.Printf("[log] console file log disabled: %v", err)
				} else {
					log.Printf("[log] console log file: %s", consoleFile)
				}
			}

			updater.StartBackgroundCheck(shutdown.Context(), autoUpdate)
			log.Printf("[config] auto-update enabled=%v", autoUpdate)

			// Node-local file state, audited for P3: model-catalog.json is
			// a rebuildable CACHE, never a source of truth — the sync below
			// re-fetches it from the provider catalogs at boot and refreshes
			// it periodically, so a cluster node that starts with an empty
			// (or absent) file converges on the same catalog as every other
			// node on its own. It is therefore safe per-node in cluster
			// mode; a shared volume is an optimisation (one fetch instead
			// of N), not a correctness requirement, and P5's compose stacks
			// may mount one over this path if the fetch cost ever matters.
			catalogPath := filepath.Join(config.ResolveDataDir(), "model-catalog.json")
			providers.StartBackgroundCatalogSync(shutdown.Context(), nil, catalogPath)
			oauth.StartBackgroundRefresh(shutdown.Context(), p.Repo)
			db.StartRetentionLoop(shutdown.Context(), p.Repo)
			startDetailRetention(shutdown.Context(), p.Repo)
			// The Gemini Web session cookie is renewed by the site every few
			// minutes, and the renewed value is what keeps a signed-in
			// account reaching the models it pays for. Without this loop the
			// credential has to be pasted again every few minutes.
			executor.StartGeminiWebRotation(shutdown.Context(), p.Repo)
			startAutoPingScheduler(shutdown.Context(), p.Repo, p.ChatHandler)
			startIdleProbe(shutdown.Context(), p.Repo, p.ChatHandler)
			startModelHealthScheduler(shutdown.Context(), p.Repo, p.ChatHandler)
			startUptimeHeartbeat(shutdown.Context(), p.Repo)
			startMiniMaxAutoClaimScheduler(shutdown.Context(), p.Repo, p.ClaimLease)
			if p.Repo != nil {
				smart.NewCanaryWorker(p.Repo, nil).Start(shutdown.Context())
			}

			handlerutil.SetSelfListenerAddr(addr)
			log.Printf("AxonRouter-Go Proxy (%s) starting on port %d", updater.CurrentVersion, p.Config.Port)

			go func() {
				if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
					log.Fatalf("Server failed: %v", err)
				}
			}()

			fmt.Fprintf(os.Stdout, "\n  🚀 AxonRouter-Go Proxy (%s) on %s\n\n", updater.CurrentVersion, addr)
			log.Printf("Server is ready to handle requests at %s", addr)
			return nil
		},
		OnStop: func(ctx context.Context) error {
			fmt.Fprintln(os.Stdout, "\n  Shutting down...")

			// Signal in-flight SSE streams to end promptly: the stall reader closes each
			// upstream body, handlers emit a final [DONE], and Shutdown completes well
			// within its deadline instead of waiting out the full timeout.
			shutdown.Cancel()

			// Refuse NEW keep-alive reuse immediately: idle browser/dashboard
			// connections otherwise hold Shutdown for the full deadline even
			// when zero requests are in flight (the "shutdown takes forever"
			// complaint). In-flight requests still drain gracefully below,
			// inside the window shutdownGrace() documents.
			server.SetKeepAlivesEnabled(false)

			shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace())
			defer cancel()
			if err := server.Shutdown(shutdownCtx); err != nil {
				log.Printf("Server shutdown did not complete in time: %v", err)
			} else {
				log.Println("Server stopped gracefully")
			}
			// Responses are all done by now, so every usage write they enqueued
			// is in the queue: drain it so the last turns are not billed into
			// nothing by the exit.
			if !chat.FlushUsageWrites(3 * time.Second) {
				log.Printf("Usage write queue did not fully drain before exit")
			}
			// The api-key usage accounting accumulates in memory (review
			// F1); land its final interval before the process goes.
			middleware.FlushApiKeyUsage()
			return nil
		},
	})

	return server
}

// startAutoPingScheduler starts the quota auto-ping loop.
//
// The loop ticks once a minute and pings the connections whose anchored slot
// has come due, so a provider's 5h window starts on time instead of at the
// first real request. Upstream runs the same loop
// (src/shared/services/quotaAutoPing.js:318-322, started from
// initializeApp.js:112).
//
// The configuration is read from the settings row on EVERY tick, never
// cached, so a schedule saved in the dashboard takes effect on the next tick
// without a restart.
//
// The loop is a no-op without a chat handler or a repository: there is
// nothing to ping without a connection to ping. It is bound to the shutdown
// context, so it stops with the other background loops.
func startAutoPingScheduler(ctx context.Context, repo *db.Repo, chatH *chat.ChatHandler) {
	if repo == nil || chatH == nil {
		return
	}

	sched := schedule.NewScheduler(
		schedule.ConfigSourceFromSettings(func() (map[string]any, error) {
			return repo.GetSettingsRaw()
		}),
		schedule.PingFuncFromChat(chatH),
	)

	go sched.Run(ctx)
	log.Println("[autoping] scheduler started")
}

// startIdleProbe starts fragment 979's idle-account generation prober.
//
// Fragment 973's ToS-disable detection classifies generation responses,
// so an Antigravity account disabled while idle stays invisible until
// its next real request. The prober sweeps accounts that have been
// quiet past the configured threshold and sends one tiny generation
// request through the chat lane, so the verdict lands on a background
// tick. Its settings live in providerStrategies (one home, resolved per
// sweep inside the prober), and it is a no-op without a repo or a chat
// handler.
func startIdleProbe(ctx context.Context, repo *db.Repo, chatH *chat.ChatHandler) {
	if repo == nil || chatH == nil {
		return
	}
	go schedule.NewIdleProber(repo, chatH).Run(ctx)
	log.Println("[idleprobe] prober started")
}

// startUptimeHeartbeat starts the Uptime Kuma push loop.
//
// The loop ticks on the operator's configured interval and pushes a heartbeat
// to the push URL saved in settings, so a monitor learns the gateway is down
// from the missing heartbeat rather than an operator learning it from a CLI
// tool that stopped answering.
//
// The configuration is read from the settings row on EVERY tick, never cached,
// so a URL saved in the dashboard takes effect on the next heartbeat without a
// restart. A tick with no configuration is a no-op rather than an error: an
// operator who never set a push URL must not produce a failure log a minute.
//
// The loop is bound to the shutdown context, so it stops with the other
// background loops. A failed push is logged and dropped — the monitor marks
// the gateway down when the next push does not arrive either, and retrying
// inside the tick would stall the loop on a monitor that is already gone.
func startUptimeHeartbeat(ctx context.Context, repo *db.Repo) {
	if repo == nil {
		return
	}
	loop := uptime.NewLoop(
		func() uptime.Config {
			s, err := repo.GetSettings()
			if err != nil || s == nil {
				return uptime.Config{}
			}
			return uptime.Config{
				Enabled:         s.UptimeKumaEnabled,
				PushURL:         s.UptimeKumaPushURL,
				IntervalSeconds: s.UptimeKumaInterval,
			}
		},
		func() uptime.Pusher {
			s, err := repo.GetSettings()
			if err != nil || s == nil {
				return nil
			}
			return &uptime.HTTPPusher{URL: s.UptimeKumaPushURL}
		},
	)
	go loop.Run(ctx)
	log.Println("[uptime] heartbeat loop started")
}

// startMiniMaxAutoClaimScheduler periodically claims daily check-in rewards
// for all active MiniMax Code Global / China accounts.
//
// It runs per process, so in a multi-replica stack every replica would run the
// same sweep. lease is the cross-replica guard that keeps exactly one of them
// doing the upstream work; a nil lease (a caller without the fx provider)
// sweeps unguarded rather than not at all.
func startMiniMaxAutoClaimScheduler(ctx context.Context, repo *db.Repo, lease *dashboard.MiniMaxClaimLease) {
	if repo == nil {
		return
	}
	intervalStr := strings.TrimSpace(os.Getenv("MINIMAX_AUTO_CLAIM_INTERVAL"))
	if intervalStr == "off" || intervalStr == "0" {
		log.Println("[minimax-claim] auto-claim scheduler disabled by MINIMAX_AUTO_CLAIM_INTERVAL")
		return
	}
	interval := 12 * time.Hour
	if d, err := time.ParseDuration(intervalStr); err == nil && d > 0 {
		interval = d
	}
	leaseTTL := dashboard.MiniMaxClaimLeaseTTL(interval)

	go func() {
		log.Printf("[minimax-claim] scheduler started (interval: %v, lease ttl: %v, initial delay: 1m)", interval, leaseTTL)
		select {
		case <-ctx.Done():
			return
		case <-time.After(1 * time.Minute):
		}

		log.Println("[minimax-claim] running initial scheduled claim sweep...")
		sweepMiniMaxClaim(ctx, repo, lease, leaseTTL)

		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				log.Println("[minimax-claim] running periodic scheduled claim sweep...")
				sweepMiniMaxClaim(ctx, repo, lease, leaseTTL)
			}
		}
	}()
}

// sweepMiniMaxClaim runs one claim sweep and logs both the failure path and
// the summary. Swallowing the error here made a dead scheduler invisible:
// the log showed "running sweep" and nothing else, so the only way to tell
// whether the nightly check-in actually happened was to grep DB rows.
//
// Whether the lease survives the call depends on the outcome, and each branch
// is deliberate:
//
//   - not acquired: another instance is sweeping, so this call does nothing.
//   - acquired, then a claim run was already in flight in this process: keep
//     the lease. That run is doing the day's work, and letting a second replica
//     sweep alongside it is the duplicate upstream traffic this guard exists to
//     remove.
//   - acquired, then the sweep finished: keep it. The day is claimed, and a
//     replica restarting inside the TTL then skips a fleet-wide re-read.
//   - acquired, then the sweep failed or its context ended: release it, so the
//     instance that takes over can reach the accounts this one did not.
func sweepMiniMaxClaim(ctx context.Context, repo *db.Repo, lease *dashboard.MiniMaxClaimLease, leaseTTL time.Duration) {
	if !lease.TryAcquire(time.Now(), leaseTTL) {
		return
	}
	summary, _, err := dashboard.ClaimAllMiniMaxConnections(ctx, repo)
	if err != nil {
		if errors.Is(err, dashboard.ErrMiniMaxClaimRunning) {
			log.Println("[minimax-claim] sweep skipped: a claim run in this process is still in progress, and it covers the lease")
			return
		}
		lease.Release(time.Now())
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			log.Println("[minimax-claim] sweep ended early with the context; lease released for the next instance")
			return
		}
		log.Printf("[minimax-claim] scheduled sweep failed: %v", err)
		return
	}
	log.Printf("[minimax-claim] scheduled sweep done: %d total, %d newly claimed (%d pts), %d already claimed, %d errors, %d skipped",
		summary.Total, summary.Claimed, summary.TotalPoints, summary.AlreadyClaimed, summary.Errors, summary.Skipped)
}
