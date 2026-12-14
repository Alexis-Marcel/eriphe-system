package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// postCore is a core whose catalog has a server of two accounts that sends
// a draft by its id alone, its read before the yes declared.
func postCore(t *testing.T, grids map[string]accountGrid, text string) *core {
	t.Helper()
	store, err := openStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Servers: map[string]Server{"post": {URL: "https://post.example/mcp", Auth: &ServerAuth{None: true}, Use: "post", AccountGrids: grids}}}
	if err := cfg.checkServers(); err != nil {
		t.Fatal(err)
	}
	c := newCore(cfg, store)
	srv := mcp.NewServer(&mcp.Implementation{Name: "post"}, nil)
	type in struct {
		Draft string `json:"draft,omitempty"`
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "preview", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: closedWorld}},
		func(_ context.Context, _ *mcp.CallToolRequest, x in) (*mcp.CallToolResult, map[string]any, error) {
			return nil, map[string]any{"to": "sam@example.org", "body": x.Draft + " " + text}, nil
		})
	both := func(s string) map[string]any { return map[string]any{"fr": s, "en": s} }
	mcp.AddTool(srv, &mcp.Tool{Name: "post", Meta: mcp.Meta{readsMetaKey: map[string]any{
		"tools": []any{map[string]any{"tool": "preview"}}, "may": []any{"draft", "account"},
		"show":   []any{map[string]any{"field": "to", "name": both("To")}, map[string]any{"field": "body", "whole": true, "name": both("Body")}},
		"unread": map[string]any{"name": both("Beware"), "text": both("not read")},
	}}}, func(context.Context, *mcp.CallToolRequest, in) (*mcp.CallToolResult, map[string]any, error) {
		t.Error("sent for a card")
		return nil, map[string]any{}, nil
	})
	c.pool.dial = func(context.Context, *upstream) (mcp.Transport, error) {
		ct, st := mcp.NewInMemoryTransports()
		_, err := srv.Connect(context.Background(), st, nil)
		return ct, err
	}
	runPool(t, context.Background(), c.pool)
	waitStatus(t, c.pool.get("post"), statusReady)
	return c
}

// A call that names only a draft shows what it will send, whole, whichever
// of the accounts holds it; where an account is never read, the card says
// that it does not know.
func TestCardShowsADraftWhole(t *testing.T) {
	text := strings.Repeat("word ", cardDescriptionMax)
	free := map[string]accountGrid{
		"pro@example.org":   {Grid: accessGrid{Read: gridFree, Send: gridApproval}},
		"perso@example.org": {Grid: accessGrid{Read: gridFree, Send: gridApproval}},
	}
	draft := map[string]any{"draft": "d1"}
	fs := postCore(t, free, text).callContext(t.Context(), "mcp__post__post", draft)
	if len(fs) != 2 || fs[0].Value != "sam@example.org" || fs[1].Value != "d1 "+strings.TrimSpace(text) {
		t.Errorf("a draft: %d fields, %.80v", len(fs), fs)
	}
	free["pro@example.org"] = accountGrid{Grid: accessGrid{Read: gridNever, Send: gridApproval}}
	fs = postCore(t, free, text).callContext(t.Context(), "mcp__post__post", draft)
	if len(fs) != 1 || fs[0].Name != "Beware" || fs[0].Value != "not read" {
		t.Errorf("not read: %+v", fs)
	}
}
