package provider

import (
	"context"
	"io"
	"net/http"
	"net/url"

	"github.com/gorilla/websocket"
)

// MediaProvider is the optional native OpenAI media transport. The API handler
// supplies an allowlisted path and a body with the selected deployment's model.
type MediaProvider interface {
	ForwardMedia(ctx context.Context, path, contentType string, body io.Reader, headers http.Header) (*http.Response, error)
	ConnectRealtime(ctx context.Context, path string, query url.Values, headers http.Header) (*websocket.Conn, error)
}

// AudioRealtimeProvider opens an audio WebSocket with the deployment credential.
// Path is below the API base and built by the handler from validated parts.
type AudioRealtimeProvider interface {
	ConnectAudio(ctx context.Context, path string, query url.Values) (*websocket.Conn, error)
}

// AudioResponse is the kind of successful response an audio request expects.
type AudioResponse int

const (
	AudioBinary     AudioResponse = iota // audio/* or application/octet-stream
	AudioJSON                            // application/json
	AudioJSONStream                      // JSON chunks: application/json, application/x-ndjson or text/event-stream
)

// AudioRequest is one upstream call to an audio-only API. The handler builds
// Path (below the API base) from validated parts and allowlists Query.
type AudioRequest struct {
	Path        string
	Query       url.Values
	ContentType string
	Body        io.Reader
	Expect      AudioResponse
}

// CreditAccountProvider names the billing account behind a deployment's
// credential with a stable fingerprint that cannot reveal the key (ADR 027).
type CreditAccountProvider interface {
	CreditAccount() string
}

// AudioGenerationProvider is an audio-only provider with dedicated, non-chat APIs.
type AudioGenerationProvider interface {
	GenerateAudio(ctx context.Context, req AudioRequest) (*http.Response, error)
}
