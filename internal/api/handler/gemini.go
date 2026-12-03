package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/pwagstro/simple_llm_proxy/internal/api/middleware"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

type geminiProvider interface {
	ForwardGemini(context.Context, string, string, url.Values, http.Header, io.Reader) (*http.Response, error)
}

type geminiCall struct {
	operation  string
	alias      string
	selector   string // model or agent on an Interactions create
	id         string // resource ID on get, cancel or delete
	previous   string
	session    string
	owner      int64
	fields     map[string]json.RawMessage
	query      url.Values
	binding    *storage.GeminiInteraction
	db         storage.GeminiInteractions
	deployment *provider.Deployment
	store      bool
	stream     bool
	estimate   int
}

func (c *geminiCall) resolveInteraction(ctx context.Context, store storage.Storage) *model.ProxyError {
	var ok bool
	c.db, ok = store.(storage.GeminiInteractions)
	if !ok {
		return model.ErrInternal("interaction storage unavailable")
	}
	id := c.id
	if id == "" {
		id = c.previous
	}
	if id == "" {
		return nil
	}
	binding, err := c.db.GetGeminiInteraction(ctx, c.owner, id)
	if err != nil {
		return model.ErrInternal("could not read interaction")
	}
	if binding == nil {
		return model.ErrNotFound("interaction not found")
	}
	key := middleware.APIKeyFromContext(ctx)
	if key != nil && len(key.AllowedModels) > 0 && !slices.Contains(key.AllowedModels, binding.Alias) {
		return model.ErrForbidden("model not allowed: " + binding.Alias)
	}
	c.binding = binding
	if c.alias == "" {
		c.alias = binding.Alias
	}
	return nil
}

func (h Media) Gemini(operation string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		c := geminiCall{operation: operation, store: true, alias: chi.URLParam(req, "model"), id: chi.URLParam(req, "id")}
		if ck := middleware.APIKeyFromContext(req.Context()); ck != nil {
			c.owner = ck.Key.ID
		}
		if err := c.prepare(w, req); err != nil {
			model.WriteGeminiError(w, err)
			return
		}
		if c.isInteraction() {
			if err := c.resolveInteraction(req.Context(), h.Store); err != nil {
				model.WriteGeminiError(w, err)
				return
			}
		}
		var response *http.Response
		route := mediaRoute{
			providerName:        "gemini",
			operation:           "gemini." + operation,
			stopOnUpstreamError: true,
			estimatedTokens:     c.estimate,
			stream:              c.stream,
			eligible: func(d *provider.Deployment) bool {
				_, ok := d.Provider.(geminiProvider)
				return ok && d.Decision == nil && d.ModelName == c.alias && c.canServe(d)
			}}
		h.route(w, req, c.alias, c.session, route, func(ctx context.Context, d *provider.Deployment) error {
			c.deployment = d
			path, body, err := c.upstream(d.ActualModel)
			if err != nil {
				return err
			}
			response, err = d.Provider.(geminiProvider).ForwardGemini(ctx, req.Method, path, c.query, req.Header, body)
			return err
		}, func(ctx context.Context, _ string) (int, bool, error) {
			return c.deliver(ctx, w, response)
		})
	}
}

func (c *geminiCall) canServe(d *provider.Deployment) bool {
	// A continuation may switch models within the same Google project.
	if c.binding == nil {
		return true
	}
	return c.binding.Credential == geminiCredential(d) && (c.alias != c.binding.Alias || c.binding.Model == d.ActualModel)
}

func geminiCredential(d *provider.Deployment) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimRight(d.APIBase, "/")+"\x00"+d.APIKey)))
}

func (c *geminiCall) isInteraction() bool { return strings.HasSuffix(c.operation, "Interaction") }

func (c *geminiCall) prepare(w http.ResponseWriter, req *http.Request) *model.ProxyError {
	q, err := url.ParseQuery(req.URL.RawQuery)
	if err != nil {
		return model.ErrBadRequest("invalid Gemini query string")
	}
	// Only forward supported protocol options. In particular, query credentials
	// and Google routing overrides must never reach the deployment.
	c.query = url.Values{}
	for k, values := range q {
		switch k {
		case "key":
			continue
		case "alt", "stream", "last_event_id", "include_input":
			if len(values) != 1 {
				return model.ErrBadRequest("duplicate query parameter: " + k)
			}
			c.query[k] = values
		default:
			return model.ErrBadRequest("unsupported query parameter: " + k)
		}
	}
	c.stream = c.operation == "streamGenerateContent" || c.query.Get("stream") == "true" || c.query.Get("alt") == "sse"
	c.session = req.Header.Get("X-Session-ID")
	if c.id != "" && !geminiResourceID(c.id) {
		return model.ErrBadRequest("invalid interaction ID")
	}
	if req.Method != http.MethodPost || c.operation == "cancelInteraction" {
		return nil
	}
	req.Body = http.MaxBytesReader(w, req.Body, 100<<20)
	c.session, err = decodeSessionRequest(req, &c.fields, true)
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			return &model.ProxyError{StatusCode: 413, Message: "Gemini request exceeds 100 MiB"}
		}
		return model.ErrBadRequest(err.Error())
	}
	c.estimate = 1
	for _, v := range c.fields {
		c.estimate += len(v)
	}
	if c.operation == "createInteraction" {
		c.selector = "model"
		if c.fields["agent"] != nil {
			if c.fields["model"] != nil {
				return model.ErrBadRequest("specify one of model or agent")
			}
			c.selector = "agent"
		}
		c.alias, err = mediaModel(c.fields[c.selector])
		if err != nil {
			return model.ErrBadRequest(c.selector + " must be a configured Gemini alias")
		}
		if v := c.fields["previousInteractionId"]; v != nil {
			return model.ErrBadRequest("use previous_interaction_id")
		}
		if v := c.fields["previous_interaction_id"]; v != nil && json.Unmarshal(v, &c.previous) != nil {
			return model.ErrBadRequest("invalid previous_interaction_id")
		}
		if c.previous != "" && !geminiResourceID(c.previous) {
			return model.ErrBadRequest("invalid previous_interaction_id")
		}
		if v := c.fields["store"]; v != nil && json.Unmarshal(v, &c.store) != nil {
			return model.ErrBadRequest("store must be a boolean")
		}
		if v := c.fields["stream"]; v != nil && json.Unmarshal(v, &c.stream) != nil {
			return model.ErrBadRequest("stream must be a boolean")
		}
	}
	return nil
}

func geminiResourceID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\%?#:")
}

func (c *geminiCall) upstream(actual string) (string, io.Reader, error) {
	path := "/interactions"
	if c.id != "" {
		path += "/" + url.PathEscape(c.id)
		if c.operation == "cancelInteraction" {
			path += "/cancel"
		}
		return path, nil, nil
	}
	if c.selector != "" {
		c.fields[c.selector], _ = json.Marshal(actual)
	} else {
		actual = strings.TrimPrefix(actual, "models/")
		if !geminiResourceID(actual) {
			return "", nil, model.ErrBadRequest("invalid configured Gemini model name")
		}
		path = "/models/" + url.PathEscape(actual)
		if c.operation == "getModel" {
			return path, nil, nil
		}
		path += ":" + c.operation
		if err := c.rewriteModelReferences(actual); err != nil {
			return "", nil, model.ErrBadRequest(err.Error())
		}
	}
	body, err := json.Marshal(c.fields)
	return path, bytes.NewReader(body), err
}

// Google repeats the URL's model in embedding requests and the full form of
// countTokens. Keep nested selectors within the authorized model deployment.
func (c *geminiCall) rewriteModelReferences(actual string) error {
	rewrite := func(obj map[string]json.RawMessage, required bool) error {
		if obj == nil {
			return fmt.Errorf("expected a model request object")
		}
		if v := obj["model"]; v != nil {
			var name string
			if json.Unmarshal(v, &name) != nil || !slices.Contains([]string{c.alias, actual}, strings.TrimPrefix(name, "models/")) {
				return fmt.Errorf("body model must match the model in the URL")
			}
		} else if !required {
			return nil
		}
		obj["model"], _ = json.Marshal("models/" + actual)
		return nil
	}
	if err := rewrite(c.fields, false); err != nil {
		return err
	}
	switch c.operation {
	case "batchEmbedContents":
		var batch []map[string]json.RawMessage
		if json.Unmarshal(c.fields["requests"], &batch) != nil {
			return fmt.Errorf("requests must be an array of embedding requests")
		}
		for _, item := range batch {
			if err := rewrite(item, true); err != nil {
				return err
			}
		}
		c.fields["requests"], _ = json.Marshal(batch)
	case "countTokens":
		for _, key := range []string{"generateContentRequest", "generate_content_request"} {
			if v := c.fields[key]; v != nil {
				var nested map[string]json.RawMessage
				if json.Unmarshal(v, &nested) != nil {
					return fmt.Errorf("invalid %s", key)
				}
				if err := rewrite(nested, true); err != nil {
					return err
				}
				c.fields[key], _ = json.Marshal(nested)
			}
		}
	}
	return nil
}
