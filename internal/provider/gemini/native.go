package gemini

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/pwagstro/simple_llm_proxy/internal/provider"
)

// ForwardGemini sends a native REST request to this deployment's versioned API base.
// The handler constructs path from a registered operation and escaped resource name.
func (p *Provider) ForwardGemini(ctx context.Context, method, path string, query url.Values, headers http.Header, body io.Reader) (*http.Response, error) {
	target := p.baseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"Accept", "Api-Revision", "Last-Event-ID", "X-Goog-Api-Client"} {
		if v := headers.Get(k); v != "" {
			req.Header.Set(k, v)
		}
	}
	for k, v := range p.extraHeaders {
		req.Header.Set(k, v)
	}
	req.Header.Set("x-goog-api-key", p.apiKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := *p.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	// Polls and resumed streams can carry historical cost headers. Their
	// terminal usage is accounted once by the interaction owner.
	var resp *http.Response
	if strings.HasPrefix(path, "/interactions/") {
		resp, err = client.Do(req)
	} else {
		resp, err = provider.Do(&client, req)
	}
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, provider.NewHTTPError(p.Name(), resp.StatusCode, resp.Header, data)
	}
	return resp, nil
}
