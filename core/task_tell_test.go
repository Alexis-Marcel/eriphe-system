package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A task at work is told a new direction: its inbox gets it marked now,
// for its agent's next step, and its node's trace says so; an idle task
// takes it as its next turn; one whose agent reads only at its turn's end,
// or that is over, is refused.
func TestTellTask(t *testing.T) {
	c, _ := newTestAPI(t)
	ctx := context.Background()
	addTask(t, c, "t-1", stateRunning)

	// Its machine runs an older eriphe-device.
	c.store.registerDevice("pc", hashSecret("x"))
	c.store.setDeviceStatus("pc", true, []byte(`{"runtimes":["claude-code"]}`))
	if _, err := c.tellTask(ctx, "t-1", tellFromEriphe, "x"); err == nil || !strings.Contains(err.Error(), "older eriphe-device") {
		t.Fatalf("an older device: %v", err)
	}
	c.store.setDeviceStatus("pc", true, []byte(`{"runtimes":["claude-code"],"tells_at_work":true}`))

	res, err := c.tellTask(ctx, "t-1", tellFromEriphe, "  Menus in English too ")
	if err != nil || !strings.Contains(res, "next step") {
		t.Fatalf("tell: %q, %v", res, err)
	}
	in, err := c.store.inbox("t-1")
	if err != nil || len(in) != 1 {
		t.Fatalf("inbox %v, %v", in, err)
	}
	if in[0].Kind != "message" || in[0].Data["now"] != true || in[0].Data["text"] != tellFromEriphe+"Menus in English too" {
		t.Fatalf("item %+v", in[0])
	}
	if tk, _ := c.store.task("t-1"); tk.State != stateRunning {
		t.Fatalf("state %s", tk.State)
	}

	// Waiting for a permission, it still takes it.
	addTask(t, c, "t-perm", stateWaitingPermission)
	if _, err := c.tellTask(ctx, "t-perm", tellFromEriphe, "and a pause menu"); err != nil {
		t.Fatal(err)
	}

	// Idle: its next turn.
	addTask(t, c, "t-idle", stateIdle)
	if _, err := c.tellTask(ctx, "t-idle", tellFromEriphe, "one more thing"); err != nil {
		t.Fatal(err)
	}
	in, _ = c.store.inbox("t-idle")
	if len(in) != 1 || in[0].Data["now"] != nil || in[0].Data["text"] != tellFromEriphe+"one more thing" {
		t.Fatalf("idle inbox %+v", in)
	}
	if tk, _ := c.store.task("t-idle"); tk.State != stateRunning {
		t.Fatalf("idle task told: state %s", tk.State)
	}

	// An agent that reads only at its turn's end.
	c.store.insertTask(&TaskRow{ID: "t-codex", Device: "pc", Agent: "sonnet", Runtime: "codex", Prompt: "do", State: stateRunning})
	if _, err := c.tellTask(ctx, "t-codex", tellFromEriphe, "x"); err == nil || !strings.Contains(err.Error(), "end of its turn") {
		t.Fatalf("codex: %v", err)
	}
	if in, _ := c.store.inbox("t-codex"); len(in) != 0 {
		t.Fatalf("queued for codex: %v", in)
	}

	// Over, or nothing to say.
	addTask(t, c, "t-done", stateStopped)
	if _, err := c.tellTask(ctx, "t-done", tellFromEriphe, "x"); err == nil {
		t.Fatal("told a stopped task")
	}
	if _, err := c.tellTask(ctx, "t-1", tellFromEriphe, "  "); err == nil {
		t.Fatal("told nothing")
	}
}

// A task tells a step it opened a new direction while its agent works;
// another task may not, nor a step that is over.
func TestTellStep(t *testing.T) {
	c := graphCore(t)
	ctx := context.Background()
	page := workNode(t, c, "")
	opener, err := c.runTask(ctx, runRequest{Title: "Le jeu", Prompt: "Fais le jeu.", inNode: page})
	if err != nil {
		t.Fatal(err)
	}
	out := mustNodes(t, c, opener.ID, "node_steps", map[string]any{"steps": []any{
		map[string]any{"key": "menus", "title": "Les menus", "prompt": "Fais les menus."}}})
	step := out["steps"].(map[string]any)["menus"].(string)
	st := stepNow(t, c, step)
	c.store.updateTask(st.Task, map[string]any{"state": stateRunning})
	if tk, _ := c.store.task(st.Task); tk.Device != "" {
		c.store.setDeviceStatus(tk.Device, true, []byte(`{"runtimes":["claude-code"],"tells_at_work":true}`))
	}

	other, err := c.runTask(ctx, runRequest{Title: "Autre", Prompt: "Autre chose."})
	if err != nil {
		t.Fatal(err)
	}
	if _, msg := callNodes(t, c, other.ID, "node_tell", map[string]any{"step": step, "text": "En anglais aussi."}); !strings.Contains(msg, "only the steps you opened") {
		t.Fatalf("another task told it: %q", msg)
	}
	res := mustNodes(t, c, opener.ID, "node_tell", map[string]any{"step": step, "text": "Les menus en anglais aussi."})
	if !strings.Contains(fmt.Sprint(res["note"]), "next step") {
		t.Fatalf("told: %v", res)
	}
	if msg := lastInbox(c, st.Task); msg != tellFromOpener+"Les menus en anglais aussi." {
		t.Fatalf("the step's inbox: %q", msg)
	}
	if raw, _ := c.nodes.Trace(c.taskNode(st.Task)); !strings.Contains(string(raw), "Nouvelle consigne en cours de route : Les menus en anglais aussi.") {
		t.Errorf("not in the step's trace: %s", raw)
	}

	c.setStep(step, map[string]any{"status": stepAccepted})
	if _, msg := callNodes(t, c, opener.ID, "node_tell", map[string]any{"step": step, "text": "x"}); !strings.Contains(msg, "no agent works on it") {
		t.Errorf("told a step that is over: %q", msg)
	}
}

// Its turn ending before its device has the words, a task told stays
// running: its turn is not judged (a step not accepted, the brain not
// woken) until it has gone on with them.
func TestTellBeforeTurnEnd(t *testing.T) {
	c, _ := newTestAPI(t)
	ctx := context.Background()
	c.store.registerDevice("pc", hashSecret("x"))
	c.store.setDeviceStatus("pc", true, []byte(`{"runtimes":["claude-code"],"tells_at_work":true}`))
	for _, state := range []string{stateRunning, stateWaitingPermission} {
		id := "t-" + state
		addTask(t, c, id, state)
		if _, err := c.tellTask(ctx, id, tellFromEriphe, "the menus in English too"); err != nil {
			t.Fatal(err)
		}
		tk, _ := c.store.task(id)
		if f := c.reportedFields(tk, deviceReport{State: stateIdle}); f["state"] == stateIdle {
			t.Fatalf("%s: idle with the words not delivered: %v", state, f)
		}
		in, _ := c.store.inbox(id)
		c.store.ackInbox(id, in[len(in)-1].Seq)
		if f := c.reportedFields(tk, deviceReport{State: stateIdle}); f["state"] != stateIdle {
			t.Fatalf("%s: not idle once delivered: %v", state, f)
		}
	}
}

// The brain's tell_task: the words go to the task, and its node's trace
// says so.
func TestTellTaskTool(t *testing.T) {
	c := newCatalogCore(t, withGraph(t))
	c.store.registerDevice("pc", hashSecret("device-secret"))
	c.store.setDeviceStatus("pc", true, []byte(`{"runtimes":["claude-code"],"tells_at_work":true}`))
	ctx := context.Background()
	task, err := c.runTask(ctx, runRequest{Title: "Les menus", Prompt: "Fais les menus.", inNode: workNode(t, c, "")})
	if err != nil {
		t.Fatal(err)
	}
	c.store.updateTask(task.ID, map[string]any{"state": stateRunning})
	cs := connectTo(t, newMCPServer(c))
	out, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "tell_task", Arguments: map[string]any{"task_id": task.ID, "text": "En anglais aussi."}})
	if err != nil || out.IsError {
		t.Fatalf("tell_task: %+v, %v", out, err)
	}
	if msg := lastInbox(c, task.ID); msg != tellFromEriphe+"En anglais aussi." {
		t.Fatalf("inbox %q", msg)
	}
	if raw, _ := c.nodes.Trace(c.taskNode(task.ID)); !strings.Contains(string(raw), "Nouvelle consigne en cours de route : En anglais aussi.") {
		t.Errorf("trace %s", raw)
	}
}
