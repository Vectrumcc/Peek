// Command stdiofake is a tiny stdio MCP server used by the mcpgw tests.
//
// Tools: echo {text}, add {a,b}, getenv {name}, grow (adds tool "extra",
// which makes the server send notifications/tools/list_changed).
//
// Environment knobs:
//
//	STDIOFAKE_CRASH_AFTER=N  exit (code 3) on the call after N successful calls
//	STDIOFAKE_HANG_LIST=1    never answer tools/list
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type echoIn struct {
	Text string `json:"text"`
}
type addIn struct {
	A int `json:"a"`
	B int `json:"b"`
}
type envIn struct {
	Name string `json:"name"`
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func main() {
	crashAfter := -1
	if v := os.Getenv("STDIOFAKE_CRASH_AFTER"); v != "" {
		crashAfter, _ = strconv.Atoi(v)
	}
	var calls atomic.Int64
	count := func() {
		if n := calls.Add(1); crashAfter >= 0 && n > int64(crashAfter) {
			fmt.Fprintln(os.Stderr, "stdiofake: crashing on purpose")
			os.Exit(3)
		}
	}

	s := mcp.NewServer(&mcp.Implementation{Name: "stdiofake", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "echo", Description: "Echo text back"},
		func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
			count()
			return text(in.Text), nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "add", Description: "Add two integers"},
		func(_ context.Context, _ *mcp.CallToolRequest, in addIn) (*mcp.CallToolResult, any, error) {
			count()
			return text(strconv.Itoa(in.A + in.B)), nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "getenv", Description: "Read an environment variable"},
		func(_ context.Context, _ *mcp.CallToolRequest, in envIn) (*mcp.CallToolResult, any, error) {
			count()
			return text(os.Getenv(in.Name)), nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "grow", Description: "Add the tool 'extra'"},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			count()
			mcp.AddTool(s, &mcp.Tool{Name: "extra", Description: "Added at runtime"},
				func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
					return text("extra"), nil, nil
				})
			return text("grown"), nil, nil
		})
	if os.Getenv("STDIOFAKE_HANG_LIST") == "1" {
		s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				if method == "tools/list" {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return next(ctx, method, req)
			}
		})
	}
	if err := s.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatal(err)
	}
}
