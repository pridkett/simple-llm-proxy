package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/rs/zerolog/log"

	"github.com/pwagstro/simple_llm_proxy/internal/api"
	"github.com/pwagstro/simple_llm_proxy/internal/auth"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/costmap"
	"github.com/pwagstro/simple_llm_proxy/internal/keystore"
	"github.com/pwagstro/simple_llm_proxy/internal/logger"
	"github.com/pwagstro/simple_llm_proxy/internal/openapi"
	proxyotel "github.com/pwagstro/simple_llm_proxy/internal/otel"
	"github.com/pwagstro/simple_llm_proxy/internal/provider/openrouter"
	"github.com/pwagstro/simple_llm_proxy/internal/responses"
	"github.com/pwagstro/simple_llm_proxy/internal/router"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
	"github.com/pwagstro/simple_llm_proxy/internal/storage/database"
	"github.com/pwagstro/simple_llm_proxy/internal/webhook"
	"go.opentelemetry.io/otel/trace"

	// Register providers — blank imports trigger init() to self-register with the provider registry.
	_ "github.com/pwagstro/simple_llm_proxy/internal/provider/anthropic"
	_ "github.com/pwagstro/simple_llm_proxy/internal/provider/elevenlabs"
	_ "github.com/pwagstro/simple_llm_proxy/internal/provider/gemini"
	_ "github.com/pwagstro/simple_llm_proxy/internal/provider/minimax"
	_ "github.com/pwagstro/simple_llm_proxy/internal/provider/ollama"
	_ "github.com/pwagstro/simple_llm_proxy/internal/provider/openai"
	// openrouter is imported above (non-blank) for model discovery; init() still runs.
	_ "github.com/pwagstro/simple_llm_proxy/internal/provider/vllm"
)

func main() {
	configPath := flag.String("config", "config.yaml", "path to config file")
	flag.Parse()

	startTime := time.Now()

	// Load configuration — use fmt+os.Exit here because the logger isn't initialized yet.
	reloader, err := config.NewReloader(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load config: %v\n", err)
		os.Exit(1)
	}
	cfg := reloader.Config()

	// Initialize structured logger before any other operations.
	logger.Init(cfg.LogSettings)

	// Register OpenRouter model discovery for wildcard expansion.
	// When the config contains "openrouter/*", all available models are
	// fetched from the OpenRouter API and registered as individual deployments.
	reloader.SetDiscoveryProviders([]config.DiscoveryProvider{
		{
			Prefix:     "openrouter",
			IsWildcard: openrouter.IsWildcard,
			Discover:   openrouter.DiscoverModels,
		},
	})

	// Expand wildcard entries (e.g., openrouter/*) before router creation.
	{
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		if err := reloader.ExpandWildcardsOnConfig(ctx); err != nil {
			log.Warn().Err(err).Msg("failed to expand wildcard model entries; continuing with static config")
		}
		cancel()
		cfg = reloader.Config() // refresh cfg pointer after expansion
	}

	// Initialize storage (before router, so sticky sessions can use it)
	storageCtx, cancelStorage := context.WithTimeout(context.Background(), 30*time.Second)
	store, sessionStore, err := database.Open(storageCtx, cfg.GeneralSettings.DatabaseURL)
	cancelStorage()
	if err != nil {
		log.Fatal().Err(err).Msg("failed to initialize storage")
	}
	if store != nil {
		defer store.Close()
	}

	otelProvider, err := proxyotel.NewProvider(cfg.OTelSettings)
	if err != nil {
		log.Fatal().Err(err).Msg("failed to initialize tracing")
	}
	var otelTracer trace.Tracer
	if otelProvider.Enabled() {
		otelTracer = otelProvider.Tracer()
	}

	// Initialize router with storage for sticky session persistence
	r, err := router.New(cfg, store)
	if err != nil {
		log.Fatal().Err(err).Msg("failed to initialize router")
	}
	r.Start(context.Background())
	defer r.Close()

	// Create SCS session manager backed by the selected database.
	// Cookie attributes are set explicitly per ADR 003 §4.
	sm := scs.New()
	if sessionStore != nil {
		sm.Store = sessionStore
	}
	sm.Lifetime = 24 * time.Hour
	// IdleTimeout is disabled (zero value) so SCS does not slide the session
	// expiry on every authenticated request.  When IdleTimeout > 0, SCS calls
	// CommitCtx on every request to push the expiry window forward — even when
	// no session data has changed — which causes unnecessary SQLite writes and
	// was the root cause of SQLITE_BUSY errors before serialization was added
	// in #21.  With IdleTimeout = 0, sessions live for their full Lifetime
	// (24 h) regardless of activity and CommitCtx is only called when data
	// actually changes (login, logout, etc.).
	// See: https://github.com/pridkett/simple-llm-proxy/issues/26
	sm.IdleTimeout = 0
	sm.Cookie.Name = "proxy_session"
	sm.Cookie.HttpOnly = true
	sm.Cookie.Secure = !cfg.OIDCSettings.DevMode // true in production, false in local HTTP dev
	sm.Cookie.SameSite = http.SameSiteLaxMode    // SameSite=Lax: CSRF protection for admin mutations
	sm.Cookie.Path = "/"

	// Initialize OIDC provider (returns nil without error when IssuerURL is empty).
	oidcProvider, err := auth.NewOIDCProvider(
		context.Background(),
		cfg.OIDCSettings.IssuerURL,
		cfg.OIDCSettings.ClientID,
		cfg.OIDCSettings.ClientSecret,
		cfg.OIDCSettings.RedirectURL,
		cfg.OIDCSettings.AdminGroup,
	)
	if err != nil {
		log.Fatal().Err(err).Msg("failed to initialize OIDC provider")
	}
	if cfg.MCP.Management.OAuth || cfg.MCP.GatewayOAuth {
		oidcProvider.MCP, err = auth.NewMCPOAuth(context.Background(), oidcProvider.Provider,
			cfg.OIDCSettings.IssuerURL, cfg.OIDCSettings.RedirectURL)
		if err != nil {
			log.Fatal().Err(err).Msg("failed to initialize MCP OAuth")
		}
	}
	if oidcProvider != nil {
		log.Info().Str("issuer", cfg.OIDCSettings.IssuerURL).Msg("OIDC provider initialized")
	} else if cfg.LocalAdmin.Enabled {
		log.Warn().Msg("local admin enabled: loopback UI requests have administrator access without signing in")
	} else {
		log.Info().Msg("OIDC not configured — /auth/* endpoints will return 503")
	}

	// Start background goroutine for expired session cleanup (runs hourly per ADR 003 §11).
	if store != nil {
		go func() {
			ticker := time.NewTicker(1 * time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					if err := store.CleanExpiredSessions(context.Background()); err != nil {
						log.Warn().Err(err).Msg("failed to clean expired sessions")
					}
				}
			}
		}()
	}

	if mocks, ok := store.(storage.MockStore); ok {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			ticker := time.NewTicker(time.Hour)
			defer ticker.Stop()
			for {
				if err := mocks.PurgeMocks(ctx); err != nil && ctx.Err() == nil {
					log.Warn().Err(err).Msg("mock retention cleanup failed")
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
		defer func() { cancel(); <-done }()
	}

	// Start background goroutine for usage_log retention cleanup (runs every 6h).
	// D-02: skip goroutine entirely when LogRetentionDays is 0 (retain indefinitely).
	if store != nil && cfg.GeneralSettings.LogRetentionDays > 0 {
		go func() {
			// D-03: run one pass immediately to catch logs that aged out while proxy was offline.
			cutoff := time.Now().AddDate(0, 0, -cfg.GeneralSettings.LogRetentionDays)
			if n, err := store.DeleteOldRequestLogs(context.Background(), cutoff); err != nil {
				log.Warn().Err(err).Msg("retention cleanup initial pass failed")
			} else if n > 0 {
				log.Info().Int64("deleted", n).Msg("retention cleanup initial pass")
			}

			// D-01: fire-and-forget — runs on 6h interval until process exit.
			ticker := time.NewTicker(6 * time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					cutoff := time.Now().AddDate(0, 0, -cfg.GeneralSettings.LogRetentionDays)
					if n, err := store.DeleteOldRequestLogs(context.Background(), cutoff); err != nil {
						log.Warn().Err(err).Msg("retention cleanup failed")
					} else if n > 0 {
						log.Info().Int64("deleted", n).Msg("retention cleanup completed")
					}
				}
			}
		}()
	}

	// Build OpenAPI spec
	spec := openapi.New()
	if err := spec.Build(); err != nil {
		log.Fatal().Err(err).Msg("failed to build OpenAPI spec")
	}

	// Initialize cost map manager (non-fatal: proxy starts even if CDN is unreachable)
	cm := costmap.New()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if err := cm.Load(ctx); err != nil {
			log.Warn().Err(err).Msg("failed to load initial cost map")
		}
	}()

	// Seed cost overrides from SQLite into the costmap Manager.
	// This restores user-defined mappings across server restarts.
	// Done before the HTTP server starts so all routes see consistent state.
	if store != nil {
		seedCostOverrides(context.Background(), store, cm)
	}

	// Initialize keystore (in-memory enforcement engine for per-app API keys)
	cache := keystore.New(60 * time.Second) // 60s TTL per D-07
	rl := keystore.NewRateLimiter()
	sa := keystore.NewSpendAccumulator()

	// Initialize spend accumulator from historical usage_logs (D-09).
	// Non-fatal: accumulator starts at 0 if DB query fails.
	if store != nil {
		initCtx, initCancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := sa.InitFromStorage(initCtx, store); err != nil {
			log.Warn().Err(err).Msg("spend accumulator init failed: starting at 0")
		}
		initCancel()
	}

	// Initialize pool budget manager from stored state (BUDGET-05).
	// Non-fatal: budget manager starts at 0 if DB query fails.
	if store != nil {
		initCtx, initCancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := r.BudgetManager().InitFromStorage(initCtx, store); err != nil {
			log.Warn().Err(err).Msg("pool budget init failed: starting at 0")
		}
		initCancel()
	}

	// Initialize webhook dispatcher for outbound event delivery (Phase 9).
	// YAML webhooks from config; DB webhooks loaded at dispatch time.
	var dispatcher *webhook.WebhookDispatcher
	if store != nil {
		dispatcher = webhook.New(store, cfg.Webhooks)
		dispatcher.Start(context.Background())
		defer dispatcher.Close()
	}

	// Start the Responses API background job worker (ADR 010 D-04). It resumes
	// any jobs left in flight from a prior run, then polls on an interval until
	// responsesWorkerCancel fires during shutdown.
	var responsesWorkerCancel context.CancelFunc
	responsesWorkerDone := make(chan struct{})
	if store != nil {
		var workerCtx context.Context
		workerCtx, responsesWorkerCancel = context.WithCancel(context.Background())
		worker := responses.NewWorker(r, store, cm, sa)
		go func() {
			defer close(responsesWorkerDone)
			worker.Run(workerCtx)
		}()
	} else {
		close(responsesWorkerDone)
	}

	// Create HTTP router
	httpRouter := api.NewRouter(r, store, reloader, cm, startTime, spec, sm, oidcProvider, cache, rl, sa, dispatcher, otelTracer)

	// Create server
	host := ""
	if cfg.LocalAdmin.Enabled {
		host = "127.0.0.1"
	}
	addr := fmt.Sprintf("%s:%d", host, cfg.GeneralSettings.Port)
	server := &http.Server{
		Addr:         addr,
		Handler:      httpRouter,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: cfg.GeneralSettings.WriteTimeout,
		IdleTimeout:  120 * time.Second,
	}

	// Flush loop — persists in-memory spend totals and pool budget state every 30s.
	// On shutdown, a final flush is performed before process exit.
	flushDone := make(chan struct{})
	shutdownFlush := make(chan struct{})
	if store != nil {
		go func() {
			defer close(flushDone)
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					flushCtx, flushCancel := context.WithTimeout(context.Background(), 10*time.Second)
					// Pool budget flush (BUDGET-05)
					if err := r.BudgetManager().FlushToStorage(flushCtx, store); err != nil {
						log.Warn().Err(err).Msg("pool budget flush failed")
					}
					if err := sa.FlushToStorage(flushCtx, store); err != nil {
						log.Warn().Err(err).Msg("spend flush failed")
					}
					flushCancel()
				case <-shutdownFlush:
					flushCtx, flushCancel := context.WithTimeout(context.Background(), 10*time.Second)
					// Pool budget flush (BUDGET-05)
					if err := r.BudgetManager().FlushToStorage(flushCtx, store); err != nil {
						log.Warn().Err(err).Msg("pool budget final flush on shutdown failed")
					}
					if err := sa.FlushToStorage(flushCtx, store); err != nil {
						log.Warn().Err(err).Msg("spend final flush on shutdown failed")
					}
					flushCancel()
					return
				}
			}
		}()
	} else {
		close(flushDone)
	}

	// Start server in goroutine
	go func() {
		log.Info().Str("addr", addr).Msg("starting server")
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal().Err(err).Msg("server error")
		}
	}()

	// Wait for interrupt signal
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Info().Msg("shutting down server")

	// Stop the Responses API background worker; in-flight polls are allowed to
	// finish since the ResponsesJob row is the source of truth a restarted
	// worker will pick back up regardless (ADR 010 D-04).
	if responsesWorkerCancel != nil {
		responsesWorkerCancel()
	}
	<-responsesWorkerDone

	// Signal spend flush loop to perform final flush and stop
	close(shutdownFlush)
	<-flushDone

	// Graceful shutdown with timeout
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := server.Shutdown(ctx); err != nil {
		log.Error().Err(err).Msg("server forced to shutdown")
	}
	if err := otelProvider.Shutdown(); err != nil {
		log.Error().Err(err).Msg("failed to flush traces on shutdown")
	}

	log.Info().Msg("server exited")
}

// seedCostOverrides reads persisted cost overrides from storage and loads them into the
// costmap Manager's in-memory state. Called once at startup before serving requests.
func seedCostOverrides(ctx context.Context, store storage.Storage, cm *costmap.Manager) {
	overrides, err := store.ListCostOverrides(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("failed to load cost overrides from storage")
		return
	}
	for _, ov := range overrides {
		if ov.CostMapKey != nil {
			cm.SetOverrideKey(ov.ModelName, *ov.CostMapKey)
		} else if ov.CustomSpec != nil {
			var spec costmap.ModelSpec
			if err := json.Unmarshal([]byte(*ov.CustomSpec), &spec); err != nil {
				log.Warn().Err(err).Str("model", ov.ModelName).Msg("failed to decode custom cost spec")
				continue
			}
			cm.SetCustomSpec(ov.ModelName, spec)
		}
	}
	if len(overrides) > 0 {
		log.Info().Int("count", len(overrides)).Msg("loaded cost overrides from storage")
	}
}
