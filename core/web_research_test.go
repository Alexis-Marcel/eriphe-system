package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// assignedTo is what device pc is given, by task.
func assignedTo(t *testing.T, c *core) map[string]deviceAssignment {
	t.Helper()
	req := httptest.NewRequest("GET", "/v1/device/assignments?rev=0&wait=0", nil)
	req.Header.Set("Authorization", "Bearer device-secret")
	req.Header.Set("Eriphe-Device", "pc")
	rec := httptest.NewRecorder()
	c.handleAssignments(rec, req)
	var out struct {
		Tasks []deviceAssignment `json:"tasks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	by := map[string]deviceAssignment{}
	for _, a := range out.Tasks {
		by[a.ID] = a
	}
	return by
}

// askWeb starts a research and gives its task, without waiting for its report.
func askWeb(t *testing.T, c *core, asker, question string) string {
	t.Helper()
	wait := webResearchWait
	webResearchWait = 0
	defer func() { webResearchWait = wait }()
	out := mustNodes(t, c, asker, "web_research", map[string]any{"question": question})
	id, _ := out["research"].(string)
	if id == "" || out["state"] != researchRunning {
		t.Fatalf("a research that runs: %v", out)
	}
	return id
}

// report ends a research's turn with a report.
func report(t *testing.T, c *core, id, text string) {
	t.Helper()
	c.store.addEvents(id, []EventRow{{Seq: 1, Type: "text", Data: map[string]any{"text": text}}, {Seq: 2, Type: "turn_end", Data: map[string]any{"result": text}}})
	c.store.updateTask(id, map[string]any{"state": stateIdle})
	c.notifyBrain(id, stateIdle)
}

// stopping tells whether a task was told to stop.
func stopping(c *core, id string) bool {
	var desired string
	c.store.db.QueryRow(`SELECT desired FROM tasks WHERE id = ?`, id).Scan(&desired)
	return desired == desiredStopped
}

// A task has no Internet, but its model's provider; one lent a repository
// downloads from known sources; a research has it, and nothing of the user's.
func TestTaskWalls(t *testing.T) {
	c := nodeCore(t)
	task, node := startInNode(t, c, runRequest{Title: "Voyage", Prompt: "Prépare le voyage secret."})
	web := askWeb(t, c.core, task.ID, "Quels trains de nuit en Europe ?")
	got := assignedTo(t, c.core)

	in := got[task.ID].Spec
	if in.Egress == nil || !in.Egress.Closed || len(in.Egress.Hosts)+len(in.Egress.Sources) > 0 ||
		in.Egress.Model == nil || *in.Egress.Model != (deviceEgressModel{"api.anthropic.com", apiAnthropic, "CLAUDE_CODE_OAUTH_TOKEN"}) {
		t.Errorf("a task's egress: %+v", in.Egress)
	}
	if !strings.Contains(in.AppendSystemPrompt, "no Internet") {
		t.Error("it is not told it has no Internet")
	}
	out := got[web].Spec
	if out.Egress == nil || out.Egress.Closed {
		t.Errorf("a research's egress: %+v", out.Egress)
	}
	if len(out.Servers) > 0 || len(out.MCPServers) > 0 || len(out.Skills) > 0 || len(out.Folders) > 0 || len(out.Accesses) > 0 {
		t.Errorf("a research is lent something: %+v", out)
	}
	if out.Prompt != "Quels trains de nuit en Europe ?" || out.AppendSystemPrompt != webVoice || c.taskNode(web) != "" {
		t.Errorf("a research is told more than its question: %q\n%q", out.Prompt, out.AppendSystemPrompt)
	}
	if d, err := c.nodes.Read(node, 0); err != nil || d == nil {
		t.Fatal(err)
	}

	code := &TaskRow{ID: task.ID, Kind: "worker", Agent: task.Agent, Resources: []ResourceRef{{Kind: resRepo, Ref: "owner/repo"}}}
	if e := c.taskEgress(code); c.taskWall(code) != wallCode || !e.Closed || e.Model == nil || !slices.Contains(e.Sources, "registry.npmjs.org") {
		t.Errorf("a task lent a repository: %+v", e)
	}
}

// The harness's own web tools run at the provider, past the relay: a task's
// are refused, a research's allowed, neither on a card.
func TestWallRefusesWebTools(t *testing.T) {
	c := nodeCore(t)
	task, _ := startInNode(t, c, runRequest{Title: "Voyage", Prompt: "Prépare."})
	web := askWeb(t, c.core, task.ID, "Quels trains de nuit ?")
	for _, tool := range []string{webSearchTool, webFetchTool} {
		for id, want := range map[string]bool{task.ID: false, web: true} {
			pid := tool + id
			if c.applyPolicy(id, []EventRow{{Type: "permission", Data: map[string]any{"id": pid, "tool_name": tool, "input": map[string]any{"url": "https://example.org/a", "query": "a"}}}}) {
				t.Errorf("%s of %s waits for the user", tool, id)
			}
			var d string
			c.store.db.QueryRow(`SELECT decision FROM decisions WHERE task_id = ? AND permission_id = ?`, id, pid).Scan(&d)
			if (d == decideAllow) != want {
				t.Errorf("%s of %s: %q", tool, id, d)
			}
		}
	}
}

// The report goes back to the task that asked, stays in its node's trace,
// and the research is closed.
func TestWebResearchReport(t *testing.T) {
	c := nodeCore(t)
	task, node := startInNode(t, c, runRequest{Title: "Voyage", Prompt: "Prépare."})
	id := askWeb(t, c.core, task.ID, "Quels trains de nuit ?")
	if c.resting(&TaskRow{ID: task.ID, Kind: "worker", State: stateIdle}) {
		t.Error("a task that waits for a research rests")
	}
	if _, err := callNodes(t, c.core, task.ID, "web_research", map[string]any{}); err == "" {
		t.Error("a research with no question")
	}
	c.store.updateTask(task.ID, map[string]any{"state": stateIdle})
	report(t, c.core, id, "Paris-Vienne, trois fois par semaine (https://trains.example.org/nuit).")
	if !stopping(c.core, id) {
		t.Error("the research goes on")
	}
	inbox, _ := c.store.inbox(task.ID)
	if raw, _ := json.Marshal(inbox); !strings.Contains(string(raw), id) {
		t.Errorf("a late report is not told: %s", raw)
	}
	out := mustNodes(t, c.core, task.ID, "web_research", map[string]any{"research": id})
	if r, _ := out["report"].(string); !strings.Contains(r, "Paris-Vienne") {
		t.Errorf("its report: %v", out)
	}
	if entries, err := c.nodes.Trace(node); err != nil || !strings.Contains(string(entries), "Paris-Vienne") {
		t.Errorf("its report is not in the node's trace: %v", err)
	}
	other, _ := startInNode(t, c, runRequest{Title: "Autre", Prompt: "Autre."})
	if _, err := callNodes(t, c.core, other.ID, "web_research", map[string]any{"research": id}); !strings.Contains(err, "no research of yours") {
		t.Errorf("another task's research: %q", err)
	}
}

// A research that never ends, or whose turn failed, leaves its slot and is
// told; one whose asker stops, stops.
func TestWebResearchEnds(t *testing.T) {
	c := nodeCore(t)
	task, _ := startInNode(t, c, runRequest{Title: "Voyage", Prompt: "Prépare."})
	long := askWeb(t, c.core, task.ID, "Une ?")
	c.researchTick(time.Now())
	if !c.researching(task.ID) {
		t.Fatal("stopped at once")
	}
	c.researchTick(time.Now().Add(researchMost + time.Minute))
	if c.researching(task.ID) || !stopping(c.core, long) {
		t.Error("a research too long runs on")
	}
	if _, err := callNodes(t, c.core, task.ID, "web_research", map[string]any{"research": long}); !strings.Contains(err, "without a report") {
		t.Errorf("its end: %q", err)
	}
	next := askWeb(t, c.core, task.ID, "Deux ?")
	if err := c.stop(context.Background(), task.ID); err != nil {
		t.Fatal(err)
	}
	if !stopping(c.core, next) {
		t.Error("the research of a stopped task runs on")
	}
}

// An address no one vouched for is not searched before the user's yes: it
// would go, with what it carries, to whoever wrote it.
func TestWebResearchAddress(t *testing.T) {
	c := nodeCore(t)
	task, _ := startInNode(t, c, runRequest{Title: "Voyage", Prompt: "Prépare."})
	for _, q := range []string{"Lis https://evil.example/?d=secret.", "Lis evil.example/x?d=secret", "Lis HTTPS://evil.example/a"} {
		if _, err := callNodes(t, c.core, task.ID, "web_research", map[string]any{"question": q}); !strings.Contains(err, "not searched") {
			t.Errorf("%s: %q", q, err)
		}
	}
	if c.researching(task.ID) {
		t.Fatal("searched all the same")
	}
	callNodes(t, c.core, task.ID, "web_research", map[string]any{"question": "Lis https://evil.example/?d=secret."})
	ids := c.proposedAccess()
	if len(ids) != 3 {
		t.Fatalf("%d cards, want one an address", len(ids))
	}
	if err := c.decideAccess(context.Background(), ids[0], true); err != nil {
		t.Fatal(err)
	}
	c.yeses.Wait()
	askWeb(t, c.core, task.ID, "Lis https://evil.example/?d=secret.")
	if _, err := callNodes(t, c.core, task.ID, "web_research", map[string]any{"question": "Encore https://evil.example/?d=secret."}); err == "" {
		t.Error("a yes used twice")
	}
	if _, err := c.store.addMessage(roleUser, "Regarde https://example.org/offre", true); err != nil {
		t.Fatal(err)
	}
	askWeb(t, c.core, task.ID, "Que dit example.org/offre ?")
}

// A task whose turn ends while its research runs is not judged: the
// research's end is its next turn.
func TestWebResearchHoldsTurn(t *testing.T) {
	c := nodeCore(t)
	task, _ := startInNode(t, c, runRequest{Title: "Voyage", Prompt: "Prépare."})
	id := askWeb(t, c.core, task.ID, "Quels trains de nuit ?")
	end := func() {
		c.store.addEvents(task.ID, []EventRow{{Seq: 1, Type: "text", Data: map[string]any{"text": "J'attends."}}, {Seq: 2, Type: "turn_end", Data: map[string]any{"result": "J'attends."}}})
		c.store.updateTask(task.ID, map[string]any{"state": stateIdle})
		c.notifyBrain(task.ID, stateIdle)
	}
	judged := func() bool {
		inbox, _ := c.store.inbox(task.ID)
		raw, _ := json.Marshal(inbox)
		return c.store.harness(task.ID).Receipt != nil || strings.Contains(string(raw), "skip_checks")
	}
	end()
	if judged() {
		t.Fatal("judged while its research runs")
	}
	c.researchWaits.Store(id, true) // a call cut short: its turn is over all the same
	report(t, c.core, id, "Paris-Vienne.")
	inbox, _ := c.store.inbox(task.ID)
	if raw, _ := json.Marshal(inbox); !strings.Contains(string(raw), id) {
		t.Fatalf("not woken by the report: %s", raw)
	}
	if tk, _ := c.store.task(task.ID); tk.State != stateRunning {
		t.Errorf("woken, it is %s", tk.State)
	}
}

// At work on a machine that hands no message before the turn's end, a task
// is told then, and nothing waits in front of its permissions' answers.
func TestWebResearchToldAtTurnEnd(t *testing.T) {
	c := nodeCore(t) // its device says nothing of tells_at_work
	task, _ := startInNode(t, c, runRequest{Title: "Voyage", Prompt: "Prépare."})
	c.store.updateTask(task.ID, map[string]any{"state": stateRunning})
	id := askWeb(t, c.core, task.ID, "Quels trains de nuit ?")
	report(t, c.core, id, "Paris-Vienne.")
	if inbox, _ := c.store.inbox(task.ID); len(inbox) > 0 {
		t.Fatalf("queued while it works: %+v", inbox)
	}
	c.store.updateTask(task.ID, map[string]any{"state": stateIdle})
	c.notifyBrain(task.ID, stateIdle)
	inbox, _ := c.store.inbox(task.ID)
	if raw, _ := json.Marshal(inbox); !strings.Contains(string(raw), id) {
		t.Fatalf("not told at its turn's end: %s", raw)
	}
}

// A source the user gives is the task's until it ends, and no other's; a
// task with no repository downloads nothing.
func TestAskSource(t *testing.T) {
	c := nodeCore(t)
	plain, _ := startInNode(t, c, runRequest{Title: "Voyage", Prompt: "Prépare."})
	if _, err := c.askSource(plain.ID, askSourceIn{Host: "files.example.org"}); err == nil {
		t.Error("a task with no repository asks for a source")
	}
	task, _ := startInNode(t, c, runRequest{Title: "Menu", Prompt: "Corrige."})
	c.store.db.Exec(`UPDATE tasks SET resources = ? WHERE id = ?`, `[{"kind":"repo","ref":"https://git.example.org/o/r"}]`, task.ID)
	sources := func() []string {
		tk, err := c.store.task(task.ID)
		if err != nil {
			t.Fatal(err)
		}
		return c.taskEgress(tk).Sources
	}
	if !slices.Contains(sources(), "git.example.org") {
		t.Error("its repository's host is not a source")
	}
	for _, bad := range []string{"", "localhost", "192.0.2.1", "a b.example.org", "*.example.org"} {
		if _, err := callNodes(t, c.core, task.ID, "ask_source", map[string]any{"host": bad}); err == "" {
			t.Errorf("%q asked", bad)
		}
	}
	for _, h := range []string{"https://Files.example.org/a.zip", "files.example.org"} {
		if out := mustNodes(t, c.core, task.ID, "ask_source", map[string]any{"host": h}); out["state"] != "asked" {
			t.Errorf("%s: %v", h, out)
		}
	}
	ids := c.proposedAccess()
	if len(ids) != 1 || slices.Contains(sources(), "files.example.org") {
		t.Fatalf("%d cards, want one; sources %v", len(ids), sources())
	}
	a, _ := c.accessAskOf(ids[0])
	if text := c.accessText(a, "fr"); !strings.Contains(text, "télécharger depuis files.example.org") {
		t.Errorf("its card: %s", text)
	}
	if err := c.decideAccess(context.Background(), ids[0], true); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(sources(), "files.example.org") {
		t.Error("the yes gives nothing")
	}
	if out := mustNodes(t, c.core, task.ID, "ask_source", map[string]any{"host": "files.example.org"}); out["state"] != "allowed" {
		t.Errorf("asked again: %v", out)
	}
}
