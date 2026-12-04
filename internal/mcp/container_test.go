package mcp

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
)

// The subprocess speaks real stdio MCP. The shell wrapper replaces only the
// Docker CLI, so these tests also run on builders without a container engine.
func TestManagedStdioHelper(t *testing.T) {
	if os.Getenv("MCP_STDIO_FIXTURE") != "1" {
		return
	}
	s := sdk.NewServer(&sdk.Implementation{Name: "fixture", Version: "1"}, nil)
	sdk.AddTool(s, &sdk.Tool{Name: "account"}, func(ctx context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
		if os.Getenv(credentialEnv) == "hang" {
			if err := os.WriteFile(filepath.Join(os.Getenv("MCP_TEST_DIR"), "running"), nil, 0600); err != nil {
				return nil, nil, err
			}
			<-ctx.Done()
			return nil, nil, ctx.Err()
		}
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: digest(os.Getenv(credentialEnv))}}}, nil, nil
	})
	if s.Run(context.Background(), &sdk.StdioTransport{}) != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestIsolatedContainerCalls(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	must(t, err)
	t.Setenv("MCP_TEST_BINARY", exe)
	t.Setenv("MCP_TEST_DIR", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := `#!/bin/sh
case "$1" in
run)
  case "$*" in *alice-secret*|*bob-secret*) exit 1;; esac
  touch "$MCP_TEST_DIR/$3.started"
  export MCP_STDIO_FIXTURE=1
  exec "$MCP_TEST_BINARY" -test.run='^TestManagedStdioHelper$'
  ;;
rm) touch "$MCP_TEST_DIR/$4.removed";;
esac
`
	must(t, os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700))
	spec := &config.MCPContainer{Image: "sha256:" + strings.Repeat("a", 64), Command: []string{"/fixture"}}
	call := func(ctx context.Context, key string) error {
		res, err := runContainerTool(ctx, spec, key, "tools/call", &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{Name: "account"}})
		if err != nil {
			return err
		}
		got := res.(*sdk.CallToolResult).Content[0].(*sdk.TextContent).Text
		if got != digest(key) {
			return fmt.Errorf("incorrect account for call")
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	results := make(chan error, 2)
	for _, key := range []string{"alice-secret", "bob-secret"} {
		go func() { results <- call(ctx, key) }()
	}
	for range 2 {
		must(t, <-results)
	}
	child, stop := context.WithCancel(ctx)
	defer stop()
	go func() { results <- call(child, "hang") }()
	for {
		if _, err := os.Stat(filepath.Join(dir, "running")); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("child failed to start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	stop()
	if err := <-results; err == nil {
		t.Fatal("cancelled child returned success")
	}
	starts, err := filepath.Glob(filepath.Join(dir, "*.started"))
	must(t, err)
	if len(starts) != 3 {
		t.Fatalf("started %d distinct containers", len(starts))
	}
	for _, name := range starts {
		_, err := os.Stat(strings.TrimSuffix(name, ".started") + ".removed")
		must(t, err)
	}
}

func TestContainerCapacity(t *testing.T) {
	g := gateway{managedSlots: make(chan struct{}, 1)}
	g.managedSlots <- struct{}{}
	r := httptest.NewRequest("POST", "/mcp/time", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	g.serveContainer(w, r, "time", &config.MCPContainer{}, "")
	if !strings.Contains(w.Body.String(), "managed MCP runtime is busy") {
		t.Fatalf("expected capacity error, got %d %s", w.Code, w.Body)
	}
}
