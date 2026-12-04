package mcp

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os/exec"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/rs/zerolog/log"
)

const credentialEnv = "MCP_UPSTREAM_CREDENTIAL"

// Protocol errors and upstream stderr can contain credentials.
var managedProtocolLogger = slog.New(slog.DiscardHandler)

// serveContainer advertises only tools. Each tool operation starts its own
// stdio session so even simultaneous calls cannot share process credentials.
func (g *gateway) serveContainer(w http.ResponseWriter, r *http.Request, name string, spec *config.MCPContainer, credential string) {
	server := sdk.NewServer(&sdk.Implementation{Name: name, Version: "1"}, &sdk.ServerOptions{
		Capabilities: &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{}},
		Logger:       managedProtocolLogger,
	})
	server.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			if method != "tools/list" && method != "tools/call" {
				return next(ctx, method, req)
			}
			select {
			case g.managedSlots <- struct{}{}:
				defer func() { <-g.managedSlots }()
			default:
				return nil, errors.New("managed MCP runtime is busy")
			}
			// Bound the child by both the SDK operation and the admitted HTTP request.
			runCtx, cancel := context.WithCancel(r.Context())
			defer cancel()
			stop := context.AfterFunc(ctx, cancel)
			defer stop()
			return runContainerTool(runCtx, spec, credential, method, req)
		}
	})
	w.Header().Set("Cache-Control", "no-store")
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		MaxRequestBodyBytes:        2 << 20,
		DisableLocalhostProtection: true, // The gateway checks Origin and caller grants.
		Logger:                     managedProtocolLogger,
	})
	handler.ServeHTTP(w, r)
}

func containerCommand(ctx context.Context, name string, spec *config.MCPContainer, credential string) *exec.Cmd {
	args := []string{"run", "--name", name, "--pull=never", "--rm", "--interactive", "--init",
		"--network=none", "--no-healthcheck", "--ulimit=core=0", "--read-only", "--user=65534:65534", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", "--pids-limit=32", "--memory=128m", "--memory-swap=128m",
		"--cpus=0.5", "--log-driver=none", "--tmpfs=/tmp:rw,nosuid,nodev,noexec,size=16m",
		"--entrypoint=/usr/bin/timeout"}
	// Override proxy credentials that Docker CLI configuration may otherwise
	// inject into every new container, even one with networking disabled.
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "FTP_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "ftp_proxy", "all_proxy", "no_proxy"} {
		args = append(args, "--env", key+"=")
	}
	args = append(args, "--env", credentialEnv)
	// The in-container watchdog survives a lost Docker client or proxy crash.
	args = append(args, spec.Image, "-s", "KILL", "115")
	args = append(args, spec.Command...)
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = append(cmd.Environ(), credentialEnv+"="+credential)
	return cmd
}

func runContainerTool(ctx context.Context, spec *config.MCPContainer, credential, method string, req sdk.Request) (sdk.Result, error) {
	name := "simple-llm-mcp-" + uuid.NewString()
	cmd := containerCommand(ctx, name, spec, credential)
	defer func() {
		// --rm handles normal exit. Force removal also handles cancellation
		// while the CLI is attached to a child that ignores EOF.
		if cmd.Process != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := exec.CommandContext(cleanup, "docker", "rm", "--force", "--volumes", name).Run(); err != nil {
				log.Warn().Str("container", name).Msg("could not confirm managed MCP container removal")
			}
		}
	}()
	client := sdk.NewClient(&sdk.Implementation{Name: "simple-llm-proxy", Version: "1"}, &sdk.ClientOptions{
		Capabilities: &sdk.ClientCapabilities{}, Logger: managedProtocolLogger,
	})
	session, err := client.Connect(ctx, &sdk.CommandTransport{Command: cmd, TerminateDuration: time.Second}, &sdk.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		return nil, errors.New("could not start managed MCP server")
	}
	defer session.Close()
	var result sdk.Result
	if method == "tools/list" {
		result, err = session.ListTools(ctx, req.(*sdk.ListToolsRequest).Params)
	} else {
		p := req.(*sdk.CallToolRequest).Params
		result, err = session.CallTool(ctx, &sdk.CallToolParams{Name: p.Name, Arguments: p.Arguments, InputResponses: p.InputResponses, RequestState: p.RequestState})
	}
	if err != nil {
		return nil, errors.New("managed MCP operation failed")
	}
	return result, nil
}
