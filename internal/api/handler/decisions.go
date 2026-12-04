package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/api/middleware"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/keystore"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
	decisionprovider "github.com/pwagstro/simple_llm_proxy/internal/provider/decision"
	"github.com/pwagstro/simple_llm_proxy/internal/router"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
	"github.com/pwagstro/simple_llm_proxy/internal/webhook"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Decisions serves both decision dialects. KeyAuth supplies rate/budget checks;
// this handler enforces the coarse permission plus the requested alias allowlist.
func Decisions(r *router.Router, store storage.Storage, sa *keystore.SpendAccumulator, dispatcher *webhook.WebhookDispatcher, getCfg func() config.GeneralSettings, format string, tracer trace.Tracer) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		ctx := req.Context()
		start := time.Now()
		ck := middleware.APIKeyFromContext(ctx)
		if ck != nil && !ck.Key.AllowDecisions {
			model.WriteError(w, model.ErrForbidden("decision models are not enabled for this API key"))
			return
		}
		req.Body = http.MaxBytesReader(w, req.Body, decisionprovider.MaxBodyBytes)
		var fields map[string]json.RawMessage
		sessionID, err := decodeSessionRequest(req, &fields, true)
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				model.WriteError(w, &model.ProxyError{StatusCode: http.StatusRequestEntityTooLarge, Message: "decision request exceeds size limit", Type: "invalid_request_error"})
				return
			}
			model.WriteError(w, model.ErrBadRequest("invalid request body: "+err.Error()))
			return
		}
		decisionReq, err := model.ParseDecisionRequest(fields, format)
		if err != nil {
			model.WriteError(w, model.ErrBadRequest(err.Error()))
			return
		}
		if ck != nil && len(ck.AllowedModels) > 0 && !slices.Contains(ck.AllowedModels, decisionReq.Model) {
			model.WriteError(w, model.ErrForbidden("model not allowed: "+decisionReq.Model))
			return
		}
		deployments, exists := r.DecisionDeployments(decisionReq.Model)
		if !exists {
			model.WriteError(w, model.ErrModelNotFound(decisionReq.Model))
			return
		}
		if len(deployments) == 0 {
			model.WriteError(w, model.ErrBadRequest("model is not declared as a decision model"))
			return
		}
		endpoint := "/v1/" + format
		var keyID *int64
		sticky := ""
		if ck != nil {
			id := ck.Key.ID
			keyID = &id
			sticky = ck.Key.KeyHash
		}
		var acc *callAccounting
		if mockFrom(ctx) != nil {
			ctx, acc = startAccounting(ctx, w, req, store, sa, nil, r, decisionReq.Model, endpoint, sessionID, keyID, false)
			// Decisions preserve the public protocol body, including provider extensions.
			acc.inline = false
			defer acc.close()
			if handleMock(w, req, acc, false) {
				return
			}
		}
		// Preflight candidates without consuming RPM or cooling down incompatible
		// providers. The same predicate is evaluated during routing after reloads.
		eligible := func(d *provider.Deployment) bool {
			if d.Decision == nil {
				return false
			}
			_, err := decisionprovider.Prepare(decisionReq, d.Decision, d.ActualModel)
			return err == nil
		}
		compatible := false
		var lastErr error
		for _, d := range deployments {
			if _, err := decisionprovider.Prepare(decisionReq, d.Decision, d.ActualModel); err == nil {
				compatible = true
				break
			} else {
				lastErr = err
			}
		}
		if !compatible {
			if acc != nil {
				acc.responseStatus = http.StatusBadRequest
				setAccountingHeaders(w, acc.complete())
			}
			model.WriteError(w, model.ErrBadRequest("no compatible decision deployment: "+lastErr.Error()))
			return
		}
		ctx, operation := beginOperation(ctx, tracer, "decision", decisionReq.Model, false, sessionID)
		defer operation.end()
		if operation != nil {
			operation.span.SetAttributes(attribute.String("llmproxy.decision.endpoint", endpoint))
		}
		options := router.RouteOptions{EstimatedTokens: decisionReq.EstimatedTokens(), Eligible: eligible}
		if acc != nil {
			options.BeforeAttempt = func(d *provider.Deployment, pool string) {
				acc.attemptCtx = acc.collector.Begin(ctx, d.ProviderName, d.ModelName, d.ActualModel, d.DeploymentKey(), pool, "estimate_only", nil)
			}
			options.AfterAttempt = func(_ *model.ChatCompletionResponse, err error) {
				accounting.EndAttempt(acc.attemptCtx, err)
			}
		}
		var response *model.DecisionResponse
		result := r.Route(ctx, decisionReq.Model, sticky, func(d *provider.Deployment) (*model.ChatCompletionResponse, provider.Stream, error) {
			p, ok := d.Provider.(provider.DecisionsProvider)
			if !ok {
				return nil, nil, fmt.Errorf("deployment lacks decision provider")
			}
			copy := *decisionReq
			copy.Model = d.ActualModel
			var err error
			response, err = p.Decide(ctx, &copy)
			if err != nil {
				operation.failedAttempt(d, err)
				return nil, nil, err
			}
			return &model.ChatCompletionResponse{Usage: response.Usage}, nil, nil
		}, options)
		requestID := middleware.RequestIDFromContext(ctx)
		emitRoutingEvents(dispatcher, r, result, decisionReq.Model, requestID)
		cfg := getCfg()
		var snippet *string
		if cfg.BodySnippetLimit > 0 {
			value := middleware.ReqBodySnippetFromContext(ctx)
			snippet = &value
		}
		writeLog := func(d *provider.Deployment, status int, usage *model.Usage, cost float64, responseSnippet string) {
			logged := *d
			logged.ModelName = decisionReq.Model
			params := logRequestParams{Store: store, Deployment: &logged, Endpoint: endpoint, APIKeyID: keyID, Usage: usage, TotalCost: cost, CostKnown: true, Status: status, StartTime: start, RequestID: requestID, SessionID: sessionID, ClientUserID: middleware.ClientUserIDFromContext(ctx), PoolName: result.PoolName, ReqBodySnippet: snippet, RespBodySnippet: responseSnippet}
			if acc != nil {
				acc.decisionLog = params.entry()
				acc.complete()
			} else if store != nil {
				logRequest(params)
			}
		}
		d := result.DeploymentUsed
		if d == nil && len(result.DeploymentsTried) > 0 {
			d = result.DeploymentsTried[len(result.DeploymentsTried)-1]
		}
		if result.Error != nil {
			operation.finish(result, nil, 0)
			operation.fail(result.Error)
			err := model.ErrProviderError("decision", result.Error)
			var proxyErr *model.ProxyError
			if errors.As(result.Error, &proxyErr) {
				err = proxyErr
			}
			for _, reason := range result.FailoverReasons {
				if reason == router.FailoverBudgetExhausted {
					err = model.ErrBudgetExceeded("budget exhausted for all available decision pools")
					break
				}
			}
			if d == nil {
				d = &provider.Deployment{ModelName: decisionReq.Model}
			}
			if acc != nil {
				acc.err = result.Error
			}
			writeLog(d, err.StatusCode, nil, 0, "")
			model.WriteError(w, err)
			return
		}
		r.ReportSuccess(d)
		cost, known := decisionCost(d.Decision.Pricing, response.Usage)
		operation.finish(result, response.Usage, cost)
		if operation != nil {
			operation.span.SetAttributes(attribute.String("llmproxy.decision.protocol", d.Decision.Protocol))
		}
		if acc != nil {
			// Accounting credits the key and pool when the mock's live call finalizes.
			accounting.ObserveDecision(acc.attemptCtx, response.Usage, response.Fields["usage"], cost, known)
		} else if cost > 0 {
			if keyID != nil && sa != nil {
				sa.Credit(*keyID, cost)
			}
			if result.PoolName != "" {
				r.BudgetManager().Credit(result.PoolName, cost)
			}
		}
		if store != nil {
			body, _ := json.Marshal(response.Fields)
			writeLog(d, http.StatusOK, response.Usage, cost, decisionSnippet(body, cfg.BodySnippetLimit))
		}
		router.SetRouteHeaders(w, result)
		if known {
			w.Header().Set("X-Request-Cost", strconv.FormatFloat(cost, 'g', -1, 64))
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(response.Fields); acc != nil {
			acc.err = err
		}
	}
}

func decisionCost(p *config.DecisionPricing, usage *model.Usage) (float64, bool) {
	cost := p.CostPerRequest
	read, write := p.InputCostPerToken, p.InputCostPerToken
	if p.CacheReadInputTokenCost != nil {
		read = *p.CacheReadInputTokenCost
	}
	if p.CacheCreationInputTokenCost != nil {
		write = *p.CacheCreationInputTokenCost
	}
	if usage == nil {
		return cost, p.InputCostPerToken == 0 && p.OutputCostPerToken == 0 && read == 0 && write == 0
	}
	return cost + float64(usage.PromptTokens)*p.InputCostPerToken + float64(usage.CompletionTokens)*p.OutputCostPerToken + float64(usage.CacheReadTokens)*read + float64(usage.CacheWriteTokens)*write, true
}

func decisionSnippet(body []byte, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(body) <= limit {
		return string(body)
	}
	for limit > 0 && !utf8.RuneStart(body[limit]) {
		limit--
	}
	return string(body[:limit])
}
