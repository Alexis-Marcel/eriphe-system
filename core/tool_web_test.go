package main

import (
	"net/url"
	"strings"
	"testing"
)

// Settings → Tools: the box on the tool's page, any tool's (the
// configuration file's too), and a tag on its row; list_tools says it.
func TestWebToolBox(t *testing.T) {
	tw, c, csrf := catalogWeb(t, nil)
	_, body, _ := tw.do("GET", "/settings/tools/docs/access", nil, nil)
	if !strings.Contains(body, `id="web-docs"`) || strings.Contains(body, `name="web" value="1" checked`) {
		t.Fatalf("access page: %s", body)
	}
	code, body, _ := tw.post("/settings/tools/docs/web", url.Values{"set": {"1"}, "web": {"1"}}, csrf)
	if code != 200 || !c.store.goesOnWeb("docs") || !strings.Contains(body, `name="web" value="1" checked`) {
		t.Fatalf("ticked: %d %v %s", code, c.store.goesOnWeb("docs"), body)
	}
	if !c.listServers("docs", false)[0].GoesOnWeb {
		t.Fatal("list_tools does not say it")
	}
	if _, body, _ := tw.do("GET", "/settings/tools", nil, nil); !strings.Contains(body, "#web-docs") {
		t.Fatalf("tools page: %s", body)
	}
	if code, _, _ := tw.post("/settings/tools/docs/web", url.Values{"set": {"1"}}, csrf); code != 200 || c.store.goesOnWeb("docs") {
		t.Fatalf("unticked: %d %v", code, c.store.goesOnWeb("docs"))
	}
	if code, _, _ := tw.post("/settings/tools/nothing/web", url.Values{"set": {"1"}, "web": {"1"}}, csrf); code != 400 || c.store.goesOnWeb("nothing") {
		t.Fatalf("unknown tool: %d", code)
	}
}

// A tool removed from the catalog leaves no mark: a new tool of the same
// name starts with its own.
func TestRemovedToolForgetsItsWebMark(t *testing.T) {
	cc := newDynamicCore(t, nil)
	srv := Server{URL: "https://notes.example.org/mcp", Auth: &ServerAuth{None: true}, Use: "notes"}
	if err := cc.putServer(putCreate, "notes", srv, nil); err != nil {
		t.Fatal(err)
	}
	cc.store.setToolWeb("notes", true, webByUser)
	if err := cc.deleteServer("notes"); err != nil {
		t.Fatal(err)
	}
	if web, by := cc.store.toolWeb("notes"); web || by != "" {
		t.Fatalf("a removed tool's mark: %v %q", web, by)
	}
}

// What goes on the web is read freely by a research alone: the brain and any
// other task ask, and it is never allowed ahead. A yes is for what it says.
func TestWebToolReads(t *testing.T) {
	c := newMailCore(t, accessFree)
	const read = "mcp__mail__fetch_page"
	worker := &TaskRow{ID: "t-1", Kind: "worker", Agent: "small"}
	web := &TaskRow{ID: "t-web", Kind: "worker", Agent: "small"}
	c.store.set(taskWebKey(web.ID), "1")
	if d, _ := c.decideTask(worker, read, nil); d != decideAllow {
		t.Fatalf("before the box: %s", d)
	}
	c.store.setToolWeb("mail", true, webByUser)
	if d, why := c.decideTask(worker, read, nil); d != decideAsk || why != webToolReason {
		t.Errorf("a task: %s, %s", d, why)
	}
	if d, _ := c.decide(read, nil); d != decideAsk {
		t.Errorf("the brain: %s", d)
	}
	if d, _ := c.decideTask(web, read, nil); d != decideAllow {
		t.Errorf("a research: %s", d)
	}
	if got := c.brainFreeReads(); len(got) != 0 {
		t.Errorf("allowed ahead: %v", got)
	}
	// Its writes keep to the grid.
	if d, _ := c.decideTask(worker, "mcp__mail__move", nil); d != decideAllow {
		t.Errorf("a free write: %s", d)
	}
}

// A research is lent the free reads of what the user said goes on the web,
// not of what only says so of itself.
func TestResearchIsLentWebTools(t *testing.T) {
	c := launchCore(t)
	waitStatus(t, c.pool.get("github"), statusReady)
	task, _ := launched(t, c, map[string]any{"title": "Voyage", "ask": "Prépare."})
	c.store.setToolWeb("github", true, webByHint)
	if web, _ := c.store.task(askWeb(t, c, task.ID, "Quels trains ?")); len(web.Resources) != 0 {
		t.Fatalf("lent what only a hint marks: %+v", web.Resources)
	}
	c.store.setToolWeb("github", true, webByUser)
	web, _ := c.store.task(askWeb(t, c, task.ID, "Quels bateaux ?"))
	if len(web.Resources) == 0 {
		t.Fatal("not lent the tool that goes on the web")
	}
	for _, r := range web.Resources {
		server, tool, _ := strings.Cut(r.Ref, ".")
		if server != "github" || !c.freeCall(claudeToolName(server, tool), nil) {
			t.Errorf("lent %+v", r)
		}
	}
}
