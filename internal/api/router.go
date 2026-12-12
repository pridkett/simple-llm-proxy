package api

import (
	"net/http"
	"os"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/go-chi/chi/v5"

	"github.com/pwagstro/simple_llm_proxy/internal/api/handler"
	"github.com/pwagstro/simple_llm_proxy/internal/api/middleware"
	"github.com/pwagstro/simple_llm_proxy/internal/auth"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/costmap"
	"github.com/pwagstro/simple_llm_proxy/internal/keystore"
	"github.com/pwagstro/simple_llm_proxy/internal/mcp"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/openapi"
	"github.com/pwagstro/simple_llm_proxy/internal/otel/content"
	"github.com/pwagstro/simple_llm_proxy/internal/router"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
	"github.com/pwagstro/simple_llm_proxy/internal/webhook"
	"go.opentelemetry.io/otel/trace"
)

// NewRouter creates a new HTTP router with all routes configured.
// sm is the SCS session manager (must not be nil).
// oidcProvider may be nil when OIDC is not configured — auth routes will return 503.
// cache, rl, sa are the keystore enforcement objects created at startup.
func NewRouter(r *router.Router, store storage.Storage, reloader *config.Reloader, cm *costmap.Manager, startTime time.Time, spec *openapi.Spec, sm *scs.SessionManager, oidcProvider *auth.OIDCProvider, cache *keystore.Cache, rl *keystore.RateLimiter, sa *keystore.SpendAccumulator, dispatcher *webhook.WebhookDispatcher, tracers ...trace.Tracer) *chi.Mux {
	mux := chi.NewRouter()
	var tracer trace.Tracer
	if len(tracers) > 0 {
		tracer = tracers[0]
	}

	// Global middleware
	mux.Use(middleware.Recovery())
	mux.Use(middleware.RequestID())
	mux.Use(middleware.ClientUser())
	mux.Use(middleware.Logging())
	mux.Use(middleware.CORS([]string{
		"http://localhost:5173",
		"http://localhost:5174",
		"http://127.0.0.1:5173",
		"http://127.0.0.1:5174",
	}))

	// Only model calls are traced; health checks, model listings, the admin UI,
	// and other housekeeping routes stay out of the trace backend.
	otelSettings := reloader.Config().OTelSettings
	traced := middleware.OTel(tracer, middleware.OTelOptions{
		TrustedPeers: otelSettings.TrustedTraceparentCIDRs,
		Langfuse:     otelSettings.LangfuseCompat,
	})

	// Public routes — no auth required
	mux.Get("/health", handler.Health())
	mux.Get("/openapi.json", handler.OpenAPI(spec))
	handler.RegisterKeyIssuanceRoutes(mux, store, reloader.Config)

	// OIDC auth routes — public (no session required; login initiates the flow)
	// These are wrapped in sm.LoadAndSave so session cookies are processed on callback.
	mux.Group(func(mux chi.Router) {
		mux.Use(sm.LoadAndSave)
		mux.Get("/auth/login", handler.AuthLogin(oidcProvider))
		mux.Get("/auth/callback", handler.AuthCallback(oidcProvider, store, sm))
		mux.Post("/auth/logout", handler.AuthLogout(sm))
	})

	mockRequests := handler.MockRequests(store, func() int64 { return reloader.Config().GeneralSettings.MockRetentionMinutes })

	// Group 1: /v1/* — machine clients, KeyAuth replaces old Auth() middleware.
	// KeyAuth accepts both master key (bypass) and per-app keys (enforcement).
	mux.Group(func(mux chi.Router) {
		mux.Use(middleware.KeyAuth(reloader.Config().GeneralSettings.MasterKey, store, cache, rl, sa))
		mux.Use(mockRequests)
		mux.Use(middleware.BodyCapture(func() int {
			return reloader.Config().GeneralSettings.BodySnippetLimit
		}, handler.VoiceDesignPath)) // Phase 14: capture req body snippet before json.NewDecoder; reload-aware getter

		captureSettings := func() config.OTelMessageCapture { return reloader.Config().OTelSettings.MessageCapture }
		for _, protocol := range []content.Protocol{content.Decisions, content.SystemOne} {
			format := string(protocol)
			h := handler.Decisions(r, store, sa, dispatcher, func() config.GeneralSettings { return reloader.Config().GeneralSettings }, format, tracer)
			mux.With(traced, middleware.CaptureMessages(protocol, captureSettings)).Post("/v1/"+format, h)
			mux.With(traced, middleware.CaptureMessages(protocol, captureSettings)).Post("/"+format, h)
		}

		mux.With(traced, middleware.CaptureMessages(content.Chat, captureSettings)).
			Post("/v1/chat/completions", handler.ChatCompletions(r, store, sa, cm, dispatcher, reloader.Config().GeneralSettings, tracer))
		mux.With(traced, middleware.CaptureMessages(content.Messages, captureSettings)).
			Post("/v1/messages", handler.Messages(r, store, sa, cm, dispatcher, reloader.Config().GeneralSettings, tracer))
		mux.Post("/v1/completions", handler.Completions())
		mux.With(traced).Post("/v1/embeddings", handler.Embeddings(r, store, sa, cm, dispatcher, tracer))

		media := handler.Media{Router: r, Store: store, Spend: sa, CostMap: cm, Webhooks: dispatcher, Tracer: tracer}
		mux.Route("/v1beta", func(g chi.Router) {
			g.Get("/models", media.GeminiModels)
			g.Get("/models/{model}", media.Gemini("getModel"))
			for _, method := range []string{"generateContent", "streamGenerateContent", "countTokens", "embedContent", "batchEmbedContents"} {
				g.With(traced).Post("/models/{model}:"+method, media.Gemini(method))
			}
			g.With(traced).Post("/interactions", media.Gemini("createInteraction"))
			g.Get("/interactions/{id}", media.Gemini("getInteraction"))
			g.Delete("/interactions/{id}", media.Gemini("deleteInteraction"))
			g.Post("/interactions/{id}/cancel", media.Gemini("cancelInteraction"))
			g.NotFound(func(w http.ResponseWriter, req *http.Request) {
				model.WriteGeminiError(w, model.ErrNotFound("unknown Gemini endpoint"))
			})
		})
		for _, path := range []string{
			"/images/generations", "/images/edits",
			"/audio/speech", "/audio/transcriptions", "/audio/translations",
			"/realtime/calls", "/realtime/client_secrets",
		} {
			mux.With(traced).Post("/v1"+path, media.HTTP(path))
		}
		mux.With(traced).Post("/v1"+config.ElevenLabsSoundPath, media.ElevenLabs(config.ElevenLabsSoundPath))
		mux.With(traced).Post("/v1"+config.ElevenLabsMusicPath, media.ElevenLabs(config.ElevenLabsMusicPath))
		mux.With(traced).Post("/v1/speech-to-text", media.SpeechToText)
		mux.With(traced).Post(handler.VoiceDesignPath, media.DesignVoice)
		mux.With(traced).Post("/v1/text-to-voice", media.CreateVoice)
		for _, variant := range handler.VoiceChangerVariants {
			mux.With(traced).Post("/v1/voice-changer/{voice_id}"+variant, media.VoiceChanger(variant))
		}
		for _, variant := range handler.TextToSpeechVariants {
			mux.With(traced).Post("/v1/text-to-speech/{voice_id}"+variant, media.TextToSpeech(variant))
		}
		mux.With(traced).Get("/v1/realtime", media.Realtime("/realtime"))
		mux.With(traced).Get("/v1/speech-to-text/realtime", media.SpeechToTextRealtime)
		mux.With(traced).Get("/v1/text-to-speech/{voice_id}/stream-input", media.TextToSpeechRealtime)
		mux.With(traced).Get("/v1/realtime/translations", media.Realtime("/realtime/translations"))

		// OpenAI Responses API (ADR 010): sync, streaming, and background create + poll + cancel.
		mux.With(traced, middleware.CaptureMessages(content.Responses, captureSettings)).
			Post("/v1/responses", handler.Responses(r, store, sa, cm, dispatcher, reloader.Config().GeneralSettings, tracer))
		mux.Get("/v1/responses/{id}", handler.GetResponseJob(store))
		mux.Delete("/v1/responses/{id}", handler.CancelResponseJob(r, store, sa))
		mux.Get(handler.VoicesPath, media.Voices)
		mux.Get("/v1/models", handler.Models(r))
		mux.Get("/v1/models/{model}", handler.ModelDetail(r, cm))
		mux.With(middleware.RejectIssuedKeys).Patch("/v1/models/{model}/cost_map_key", handler.PatchModelMapping(cm, store))
		mux.With(middleware.RejectIssuedKeys).Patch("/v1/models/{model}/costs", handler.PatchModelCosts(cm, store))
		mux.With(middleware.RejectIssuedKeys).Delete("/v1/models/{model}/costs", handler.DeleteModelCosts(cm, store))
	})

	// Accounting reads remain accessible after generation limits have been exhausted.
	mux.Group(func(mux chi.Router) {
		mux.Use(middleware.KeyAuthReadOnly(reloader.Config().GeneralSettings.MasterKey, store, cache))
		handler.RegisterMockManagement(mux, store, false)
		mux.Get("/v1/accounting/{id}", handler.AccountingDetail(store, false))
	})

	// Group 2: /admin/* — browser clients
	localAdmin := reloader.Config().LocalAdmin
	mux.Group(func(mux chi.Router) {
		mux.Use(middleware.BrowserAuth(store, sm, localAdmin)...)

		mux.Get("/admin/me", handler.AdminMe(localAdmin.Enabled))
		handler.RegisterMockManagement(mux, store, true)
		mux.Get("/admin/accounting/{id}", handler.AccountingDetail(store, true))
		mux.Get("/admin/status", handler.AdminStatus(r, startTime))
		mux.Get("/admin/elevenlabs/credits", handler.AdminElevenLabsCredits(r, store, reloader.Config))
		mux.Get("/admin/config", handler.AdminConfig(reloader.Config))
		mux.Post("/admin/reload", handler.AdminReload(reloader, r))
		mux.Get("/admin/logs", handler.AdminLogs(store))
		mux.Get("/admin/logs/meta", handler.AdminLogsMeta(store))         // D-09: literal route MUST be before wildcard
		mux.Get("/admin/logs/{requestID}", handler.AdminLogDetail(store)) // wildcard — registered second

		// Cost map endpoints
		mux.Get("/admin/costmap", handler.AdminCostMapStatus(cm))
		mux.Get("/admin/costmap/models", handler.AdminCostMapModels(cm))
		mux.Post("/admin/costmap/reload", handler.AdminCostMapReload(cm))
		mux.Put("/admin/costmap/url", handler.AdminCostMapSetURL(cm))

		// Model endpoints mirrored for session-auth browser clients
		mux.Get("/admin/models", handler.Models(r))
		mux.Get("/admin/models/{model}", handler.ModelDetail(r, cm))
		mux.Patch("/admin/models/{model}/cost_map_key", handler.PatchModelMapping(cm, store))
		mux.Patch("/admin/models/{model}/costs", handler.PatchModelCosts(cm, store))
		mux.Delete("/admin/models/{model}/costs", handler.DeleteModelCosts(cm, store))
		mux.With(mockRequests, traced).Post("/admin/chat/completions", handler.ChatCompletions(r, store, sa, cm, dispatcher, reloader.Config().GeneralSettings, tracer))
		mux.With(traced).Post("/admin/embeddings", handler.Embeddings(r, store, sa, cm, dispatcher, tracer))

		// Identity and key management CRUD routes
		handler.RegisterAdminRoutes(mux, store, cache, reloader.Config)
	})

	handler.RegisterManagementMCP(mux, store, reloader.Config, oidcProvider)
	mcp.Register(mux, reloader.Config(), store, sm, rl, oidcProvider)

	// SPA static serving (production / Docker): serve the built frontend at "/"
	// when a dist directory is available. Explicit config wins; otherwise fall
	// back to ./frontend/dist if present. Dev keeps using Vite on :5173.
	frontendDir := reloader.Config().GeneralSettings.FrontendDir
	if frontendDir == "" {
		frontendDir = "./frontend/dist"
	}
	if info, err := os.Stat(frontendDir); err == nil && info.IsDir() {
		mux.NotFound(handler.SPA(frontendDir))
	}

	return mux
}
