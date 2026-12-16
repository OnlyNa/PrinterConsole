package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"printer-console/internal/config"
	"printer-console/internal/security"
)

type bearerTransport struct {
	base     http.RoundTripper
	token    string
	clientID string
}

func (t *bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if t.token != "" {
		clone.Header.Set("Authorization", "Bearer "+t.token)
	}
	if t.clientID != "" {
		clone.Header.Set("X-MCP-Client-ID", t.clientID)
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func main() {
	var (
		endpoint = flag.String("url", "http://127.0.0.1:8080/mcp", "Running Printer Console MCP Streamable HTTP endpoint")
		token    = flag.String("token", os.Getenv("PRINTER_CONSOLE_MCP_TOKEN"), "MCP Bearer token (falls back to encrypted local secret store)")
		dataDir  = flag.String("data-dir", config.DefaultDataDir(), "Data directory containing secrets.enc if -token is omitted")
		clientID = flag.String("client-id", "stdio-adapter", "Client identifier sent in X-MCP-Client-ID")
	)
	flag.Parse()

	tok := *token
	if tok == "" {
		if ss, err := security.NewSecretStore(*dataDir); err == nil {
			if saved, err := ss.Get("mcp:token"); err == nil {
				tok = saved
			}
		}
	}
	if tok == "" {
		fmt.Fprintln(os.Stderr, "Error: MCP Bearer token required via -token, PRINTER_CONSOLE_MCP_TOKEN, or local secrets.enc")
		os.Exit(1)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	client := mcp.NewClient(&mcp.Implementation{Name: "printer-console-stdio-adapter", Version: "0.1.0"}, nil)
	httpClient := &http.Client{
		Transport: &bearerTransport{
			token:    tok,
			clientID: *clientID,
		},
	}
	remoteSess, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   *endpoint,
		HTTPClient: httpClient,
	}, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error connecting to Printer Console MCP endpoint %s: %v\n", *endpoint, err)
		os.Exit(1)
	}
	defer remoteSess.Close()

	toolsRes, err := remoteSess.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error listing remote tools: %v\n", err)
		os.Exit(1)
	}

	localSrv := mcp.NewServer(&mcp.Implementation{Name: "printer-console", Version: "0.1.0"}, nil)
	for _, t := range toolsRes.Tools {
		toolCopy := *t
		toolName := toolCopy.Name
		localSrv.AddTool(&toolCopy, func(callCtx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return remoteSess.CallTool(callCtx, &mcp.CallToolParams{
				Name:      toolName,
				Arguments: req.Params.Arguments,
			})
		})
	}

	if err := localSrv.Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "MCP stdio adapter error: %v\n", err)
		os.Exit(1)
	}
}
