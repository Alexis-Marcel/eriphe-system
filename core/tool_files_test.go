package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeSink is a catalog server with a tool that takes a node's file
// (eriphe/files: document) and records what it was given.
type fakeSink struct {
	mu  sync.Mutex
	got []map[string]any
}

func (f *fakeSink) server() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "sink", Version: "1"}, nil)
	type in struct {
		Document string `json:"document" jsonschema:"the document"`
		Title    string `json:"title,omitempty"`
	}
	mcp.AddTool(s, &mcp.Tool{Name: "send", Description: "Send a document.", Meta: mcp.Meta{filesMetaKey: []string{"document"}}},
		func(_ context.Context, _ *mcp.CallToolRequest, v in) (*mcp.CallToolResult, map[string]any, error) {
			f.mu.Lock()
			f.got = append(f.got, map[string]any{"document": v.Document, "title": v.Title})
			f.mu.Unlock()
			return nil, map[string]any{"ok": true}, nil
		})
	return s
}

func (f *fakeSink) calls() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.got...)
}

// sinkCore is a core with a graph and the sink server in its catalog.
func sinkCore(t *testing.T) (*core, *fakeSink) {
	t.Helper()
	return sinkCoreAt(t, "")
}

// sinkCoreAt is sinkCore, the sink at that access level.
func sinkCoreAt(t *testing.T, access string) (*core, *fakeSink) {
	t.Helper()
	dir := t.TempDir()
	store, err := openStore(filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Servers: map[string]Server{"sink": {URL: "https://sink.example.org/mcp", Auth: &ServerAuth{None: true}, Use: "sends documents", Access: access}}}
	if err := cfg.checkServers(); err != nil {
		t.Fatal(err)
	}
	c := newCore(cfg, store)
	sink := &fakeSink{}
	c.pool.dial = func(ctx context.Context, u *upstream) (mcp.Transport, error) {
		ct, st := mcp.NewInMemoryTransports()
		if _, err := sink.server().Connect(context.Background(), st, nil); err != nil {
			return nil, err
		}
		return ct, nil
	}
	openGraph(t, c)
	runPool(t, context.Background(), c.pool)
	waitStatus(t, c.pool.get("sink"), statusReady)
	return c, sink
}

// A node's file goes to a tool that declares it takes one: the ticket,
// the card and the log keep its reference, the server gets its bytes.
func TestToolTakesNodeFile(t *testing.T) {
	c, sink := sinkCore(t)
	pdf := []byte("%PDF-1.4\n1 0 obj << >> endobj\ntrailer << >>\n%%EOF\n")
	d, err := c.nodes.CreateFile(nodestore.New{Title: "Recette", Author: byBrain}, bytes.NewReader(pdf), "pdf")
	if err != nil {
		t.Fatal(err)
	}
	id := d.Node.Meta.ID
	ref := id
	plain, err := c.nodes.Create(nodestore.New{Title: "Sans fichier", Author: byBrain})
	if err != nil {
		t.Fatal(err)
	}
	u := c.pool.get("sink")
	call := func(in map[string]any) *mcp.CallToolResult {
		t.Helper()
		raw, _ := json.Marshal(in)
		return c.proxyCall(context.Background(), "t-1", []string{"sink"}, u, "send", raw)
	}

	// The schema the task sees says how to give a file.
	cs := connectTo(t, c.taskServer("t-1", []string{"sink"}, "sink"))
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil || len(tools.Tools) != 1 {
		t.Fatalf("tools = %+v, %v", tools, err)
	}
	raw, _ := json.Marshal(tools.Tools[0].InputSchema)
	var schema struct {
		Properties map[string]struct{ Description string } `json:"properties"`
	}
	json.Unmarshal(raw, &schema)
	if d := schema.Properties["document"].Description; d != "the document. "+fileArgsNote {
		t.Errorf("document's description = %q", d)
	}
	if d := schema.Properties["title"].Description; d != "" {
		t.Errorf("title's description = %q", d)
	}

	// Without a ticket: refused, nothing read nor sent.
	in := map[string]any{"document": ref, "title": id}
	if res := call(in); !res.IsError || len(sink.calls()) != 0 {
		t.Fatalf("no ticket = %+v", res)
	}
	// The ticket is for the reference: the bytes go upstream.
	c.store.recordDecision("t-1", "p1", "mcp__sink__send", in, decideAllow, byUser, "")
	if res := call(in); res.IsError {
		t.Fatalf("allowed call = %s", resultText(res))
	}
	got := sink.calls()
	want := "data:application/pdf;base64," + base64.StdEncoding.EncodeToString(pdf)
	if len(got) != 1 || got[0]["document"] != want {
		t.Fatalf("sent = %+v", got)
	}
	if got[0]["title"] != in["title"] {
		t.Errorf("an argument not declared was changed: %v", got[0]["title"])
	}
	// The ticket is spent.
	if res := call(in); !res.IsError {
		t.Fatal("a ticket was used twice")
	}

	// What is not a node's file is refused, even with a ticket, before
	// anything goes upstream.
	for _, bad := range []string{
		"data:application/pdf;base64,JVBERi0=", // bytes of the caller's own
		"/etc/passwd",
		"media:" + id + "/med_00000000000000000000000000000000.pdf", // format 4's reference
		"../" + id,
		plain.Node.Meta.ID, // a node that carries no file
		"nope",             // no such node
	} {
		in := map[string]any{"document": bad}
		c.store.recordDecision("t-1", "p1", "mcp__sink__send", in, decideAllow, byUser, "")
		res := call(in)
		if !res.IsError || !strings.Contains(resultText(res), "document") {
			t.Errorf("%q = %+v", bad, res)
		}
		if strings.Contains(resultText(res), "JVBERi0=") && len(bad) > 60 {
			t.Errorf("%q echoed whole", bad)
		}
	}
	if n := len(sink.calls()); n != 1 {
		t.Errorf("%d calls went upstream, want 1", n)
	}
}

// A card's yes sends the file too, its call kept with the reference.
func TestCardCallTakesNodeFile(t *testing.T) {
	c, sink := sinkCore(t)
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	d, err := c.nodes.CreateFile(nodestore.New{Title: "Facture", Author: byBrain}, bytes.NewReader(png), "png")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := c.nodes.Create(nodestore.New{Title: "Sans fichier", Author: byBrain})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"document": d.Node.Meta.ID})
	var allowed map[string]any
	if _, _, code, why := c.catalogCall(context.Background(), "mcp__sink__send", string(raw), func(in map[string]any) { allowed = in }); code != "" {
		t.Fatalf("card call = %s %s", code, why)
	}
	if allowed["document"] != d.Node.Meta.ID {
		t.Errorf("decision kept %v", allowed)
	}
	got := sink.calls()
	if len(got) != 1 || got[0]["document"] != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(png) {
		t.Fatalf("sent = %+v", got)
	}
	// A node that carries no file: the call does not run.
	raw, _ = json.Marshal(map[string]any{"document": plain.Node.Meta.ID})
	if _, _, code, _ := c.catalogCall(context.Background(), "mcp__sink__send", string(raw), func(map[string]any) { t.Error("recorded") }); code != callWhyGone {
		t.Errorf("gone file = %q", code)
	}
}

// An external node's file (someone else's) goes to a tool as reading that
// node would let it (#830): before, any node's file went, its external
// mark never looked at. A Free write that passes one is decided on an
// unclean turn: the user's yes, or a grant, for the brain and a task
// alike; passing it taints the brain's turn, or the task, as node_read.
func TestExternalNodeFileFollowsTheReadRule(t *testing.T) {
	c, sink := sinkCoreAt(t, accessFree)
	pdf := []byte("%PDF-1.4\n1 0 obj << >> endobj\ntrailer << >>\n%%EOF\n")
	own, err := c.nodes.CreateFile(nodestore.New{Title: "Recette", Author: byBrain}, bytes.NewReader(pdf), "pdf")
	if err != nil {
		t.Fatal(err)
	}
	ext, err := c.nodes.CreateFile(nodestore.New{Title: "Pièce reçue", External: true, Author: byBrain}, bytes.NewReader(pdf), "pdf")
	if err != nil {
		t.Fatal(err)
	}
	ownID, extID := own.Node.Meta.ID, ext.Node.Meta.ID
	const tool = "mcp__sink__send"

	// The brain, on a clean turn: its own file goes freely, an external
	// one asks the user, and taints the turn as reading it would.
	c.turn.start(1, 1, 0)
	if got, why := c.decideBrainCall(tool, map[string]any{"document": ownID}, nil); got != decideAllow {
		t.Fatalf("the user's own file: %s (%s)", got, why)
	}
	if len(c.turnTaint()) != 0 {
		t.Fatalf("the user's own file tainted the turn: %v", c.turnTaint())
	}
	if got, why := c.decideBrainCall(tool, map[string]any{"document": extID}, nil); got != decideAsk || why != uncleanReason {
		t.Fatalf("an external file without the rule: %s (%s)", got, why)
	}
	if tainted := c.turnTaint(); !containsStr(tainted, nodeRef(extID)) {
		t.Fatalf("taint: %v", tainted)
	}

	// A task lent its tools by the user: the same.
	c.store.set(lentByUserKey("t-1"), "1")
	task := &TaskRow{ID: "t-1", Kind: "worker"}
	if got, why := c.decideTask(task, tool, map[string]any{"document": ownID}); got != decideAllow {
		t.Fatalf("a task, the user's own file: %s (%s)", got, why)
	}
	if got, why := c.decideTask(task, tool, map[string]any{"document": extID}); got != decideAsk || why != uncleanReason {
		t.Fatalf("a task, an external file without the rule: %s (%s)", got, why)
	}
	if tainted := c.taskTaint("t-1"); !containsStr(tainted, nodeRef(extID)) {
		t.Fatalf("the task's taint: %v", tainted)
	}

	// Allowed (the user's yes), it goes, and the task that passed it is
	// tainted by it as it goes.
	in := map[string]any{"document": extID}
	c.store.recordDecision("t-2", "p1", tool, in, decideAllow, byUser, "")
	raw, _ := json.Marshal(in)
	if res := c.proxyCall(context.Background(), "t-2", []string{"sink"}, c.pool.get("sink"), "send", raw); res.IsError {
		t.Fatalf("allowed: %s", resultText(res))
	}
	if n := len(sink.calls()); n != 1 {
		t.Fatalf("%d calls went upstream", n)
	}
	if tainted := c.taskTaint("t-2"); !containsStr(tainted, nodeRef(extID)) {
		t.Fatalf("the task that passed it: %v", tainted)
	}
}
