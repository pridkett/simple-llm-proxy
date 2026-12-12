package elevenlabs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/gorilla/websocket"

	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
)

type audioProvider struct {
	baseURL string
	apiKey  string
	account string
	client  *http.Client
}

func init() {
	provider.Register("elevenlabs", func(opts provider.ProviderOptions) provider.Provider {
		baseURL := strings.TrimRight(opts.APIBase, "/")
		if baseURL == "" {
			baseURL = "https://api.elevenlabs.io/v1"
		}
		return &audioProvider{
			baseURL: baseURL,
			apiKey:  opts.APIKey,
			account: accountFingerprint(baseURL, opts.APIKey),
			client: &http.Client{
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			},
		}
	})
}

func (*audioProvider) Name() string { return "elevenlabs" }

// CreditAccount identifies the ElevenLabs account that bills this deployment.
func (p *audioProvider) CreditAccount() string { return p.account }

// accountFingerprint hashes the effective API base and the key, so the same
// credential always maps to the same short ID and the ID cannot reveal the key.
func accountFingerprint(baseURL, apiKey string) string {
	sum := sha256.Sum256([]byte(baseURL + "\x00" + apiKey))
	return "el_" + hex.EncodeToString(sum[:6])
}

var errAudioOnly = errors.New("ElevenLabs deployment supports audio operations only")

func (*audioProvider) ChatCompletion(context.Context, *model.ChatCompletionRequest) (*model.ChatCompletionResponse, error) {
	return nil, errAudioOnly
}
func (*audioProvider) ChatCompletionStream(context.Context, *model.ChatCompletionRequest) (provider.Stream, error) {
	return nil, errAudioOnly
}
func (*audioProvider) Embeddings(context.Context, *model.EmbeddingsRequest) (*model.EmbeddingsResponse, error) {
	return nil, errAudioOnly
}
func (*audioProvider) SupportsEmbeddings() bool { return false }

// GenerateAudio sends one request with the deployment credential. The caller's
// body should not implement GetBody, so the transport cannot replay the POST.
func (p *audioProvider) GenerateAudio(ctx context.Context, ar provider.AudioRequest) (*http.Response, error) {
	if !strings.HasPrefix(ar.Path, "/") || strings.Contains(ar.Path, "..") || strings.ContainsAny(ar.Path, "?#") {
		return nil, errors.New("invalid ElevenLabs upstream path")
	}
	target := p.baseURL + ar.Path
	if len(ar.Query) > 0 {
		target += "?" + ar.Query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, ar.Body)
	if err != nil {
		return nil, errors.New("invalid ElevenLabs upstream URL")
	}
	contentType := ar.ContentType
	if contentType == "" {
		contentType = "application/json"
	}
	req.Header.Set("xi-api-key", p.apiKey)
	req.Header.Set("Content-Type", contentType)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, errors.New("ElevenLabs request failed")
	}

	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		switch {
		case resp.StatusCode >= 300 && resp.StatusCode < 400:
			return nil, errors.New("unexpected ElevenLabs redirect")
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			return nil, errors.New("ElevenLabs rejected the upstream credential or its permissions")
		default:
			return nil, provider.NewHTTPError(p.Name(), resp.StatusCode, resp.Header, nil,
				fmt.Errorf("ElevenLabs request returned HTTP %d", resp.StatusCode))
		}
	}
	if !expectedContentType(ar.Expect, resp.Header.Get("Content-Type")) {
		resp.Body.Close()
		return nil, errors.New("ElevenLabs returned an unexpected content type")
	}
	return resp, nil
}

func expectedContentType(expect provider.AudioResponse, header string) bool {
	contentType, _, _ := mime.ParseMediaType(header)
	switch expect {
	case provider.AudioJSON:
		return contentType == "application/json"
	case provider.AudioJSONStream:
		return contentType == "application/json" || contentType == "application/x-ndjson" || contentType == "text/event-stream"
	default:
		return strings.HasPrefix(contentType, "audio/") || contentType == "application/octet-stream"
	}
}

// ConnectAudio opens a realtime WebSocket (speech to text, or text to speech
// stream-input). The credential travels only in the upgrade request header.
func (p *audioProvider) ConnectAudio(ctx context.Context, path string, query url.Values) (*websocket.Conn, error) {
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "..") || strings.ContainsAny(path, "?#") {
		return nil, errors.New("invalid ElevenLabs upstream path")
	}
	target, err := url.Parse(p.baseURL + path)
	if err != nil {
		return nil, errors.New("invalid ElevenLabs upstream URL")
	}
	switch target.Scheme {
	case "http":
		target.Scheme = "ws"
	case "https":
		target.Scheme = "wss"
	default:
		return nil, errors.New("unsupported ElevenLabs realtime scheme")
	}
	target.RawQuery = query.Encode()
	header := http.Header{"xi-api-key": {p.apiKey}}
	conn, resp, err := websocket.DefaultDialer.DialContext(ctx, target.String(), header)
	if err == nil {
		return conn, nil
	}
	if resp == nil {
		return nil, errors.New("ElevenLabs realtime connection failed")
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, errors.New("unexpected ElevenLabs redirect")
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, errors.New("ElevenLabs rejected the upstream credential or its permissions")
	default:
		return nil, provider.NewHTTPError(p.Name(), resp.StatusCode, resp.Header, nil,
			fmt.Errorf("ElevenLabs realtime upgrade returned HTTP %d", resp.StatusCode))
	}
}
