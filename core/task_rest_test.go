package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

// restingTask is a worker the brain launched in a node, its turn over since
// `ago` with the given receipt.
func restingTask(t *testing.T, c *core, node, status string, ago time.Duration) *TaskRow {
	t.Helper()
	task, err := c.runTask(context.Background(), runRequest{Title: "Écrire", Prompt: "Écris.", inNode: node})
	if err != nil {
		t.Fatal(err)
	}
	c.recordLaunch(task.ID)
	at := time.Now().Add(-ago)
	receipt := "```json\n{\"receipt\": {\"status\": \"" + status + "\"}}\n```"
	c.store.addEvents(task.ID, []EventRow{
		{Seq: 1, Time: at, Type: "text", Data: map[string]any{"text": receipt}},
		{Seq: 2, Time: at, Type: "turn_end", Data: map[string]any{"subtype": "success"}}})
	c.store.updateTask(task.ID, map[string]any{"state": stateIdle})
	c.notifyBrain(task.ID, stateIdle)
	task, err = c.store.task(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// A done task rests an hour, one that waits for an answer three days: then
// code closes it, the brain not told.
func TestRestCloses(t *testing.T) {
	c := graphCore(t)
	node := workNode(t, c, "")
	done := restingTask(t, c, node, "done", 50*time.Minute)
	asks := restingTask(t, c, node, "blocked", 50*time.Minute)
	before := brainEvents(c)
	now := time.Now()
	c.restTick(now)
	if desiredOf(t, c, done.ID) != desiredRunning {
		t.Fatal("a done task closed within its rest")
	}
	c.restTick(now.Add(11 * time.Minute))
	if desiredOf(t, c, done.ID) != desiredStopped {
		t.Error("a done task not closed after its rest")
	}
	if desiredOf(t, c, asks.ID) != desiredRunning {
		t.Error("a task that waits for an answer closed with the done ones")
	}
	c.notifyBrain(done.ID, stateStopped)
	if n := brainEvents(c); n != before {
		t.Errorf("the brain heard of a rest closed: %d events, were %d", n, before)
	}
	c.restTick(now.Add(restAsking))
	if desiredOf(t, c, asks.ID) != desiredStopped {
		t.Error("a task that waits for an answer never closes")
	}
}

// A correction on its way keeps a task from closing.
func TestRestNotClosedWithAMessage(t *testing.T) {
	c := graphCore(t)
	task := restingTask(t, c, workNode(t, c, ""), "done", 2*time.Hour)
	if _, err := c.tellTask(context.Background(), task.ID, tellFromEriphe, "plus court"); err != nil {
		t.Fatal(err)
	}
	if msg := lastInbox(c, task.ID); msg != tellAfterRest+"plus court" {
		t.Errorf("told %q", msg)
	}
	c.restTick(time.Now())
	if desiredOf(t, c, task.ID) != desiredRunning {
		t.Error("closed with a message on its way")
	}
}

// An opener that waits for its steps does not rest: it is never closed.
func TestRestLeavesAnOpener(t *testing.T) {
	c := graphCore(t)
	page := workNode(t, c, "")
	opener, err := c.runTask(context.Background(), runRequest{Title: "Étudier", Prompt: "Étudie.", inNode: page})
	if err != nil {
		t.Fatal(err)
	}
	mustNodes(t, c, opener.ID, "node_steps", map[string]any{"steps": []any{
		map[string]any{"key": "page", "title": "Écrire la page", "prompt": "Écris la page."}}})
	endStepTurn(t, c, opener.ID, "Étapes lancées.", "done")
	c.restTick(time.Now().Add(30 * 24 * time.Hour))
	if desiredOf(t, c, opener.ID) != desiredRunning {
		t.Error("closed while its steps run")
	}
	if w, _ := c.work(page); w.Budget != 0 || w.State != workRunning {
		t.Errorf("the work has a limit nobody asked for: %d min, %s", w.Budget, w.State)
	}
}

// Past restPerDevice done tasks on a machine, the one that rests for
// longest closes.
func TestRestPerDevice(t *testing.T) {
	c := graphCore(t)
	var ids []string
	for i := range restPerDevice + 1 {
		ids = append(ids, restingTask(t, c, workNode(t, c, ""), "done", time.Duration(30-i)*time.Minute).ID)
	}
	c.restTick(time.Now())
	for i, id := range ids {
		if closed := desiredOf(t, c, id) == desiredStopped; closed != (i == 0) {
			t.Errorf("task %d: closed %v", i, closed)
		}
	}
}

// The user done with a node: the tasks that rest in it close at once.
func TestNodeDoneClosesRests(t *testing.T) {
	c := graphCore(t)
	node := workNode(t, c, "")
	task := restingTask(t, c, node, "done", time.Minute)
	sum, err := c.nodes.Get(node)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.setNodeDone(sum, true, byBrain); err != nil {
		t.Fatal(err)
	}
	if desiredOf(t, c, task.ID) != desiredStopped {
		t.Error("its task still rests")
	}
}

// What comes next in a node goes to the task that is there: run_task says
// which, unless another subject (fresh), another agent or a machine that is
// off asks for a new one.
func TestRunTaskNamesTheTaskHere(t *testing.T) {
	c := graphCore(t)
	node := workNode(t, c, "")
	task := restingTask(t, c, node, "done", time.Minute)
	ctx := context.Background()
	_, err := c.brainRunTask(ctx, launchRequest{Node: node, Ask: "Plus court."})
	if err == nil || !strings.Contains(err.Error(), task.ID) || !strings.Contains(err.Error(), "tell_task") {
		t.Fatalf("a second task: %v", err)
	}
	if c.takenUp(launchRequest{Agent: "another"}, task) || c.takenUp(launchRequest{MakeSkills: true}, task) || c.takenUp(launchRequest{Skill: "code"}, task) {
		t.Error("a launch for another agent or method goes to the task at rest")
	}
	if _, err := c.brainRunTask(ctx, launchRequest{Node: node, Ask: "Autre chose.", Fresh: true}); err != nil {
		t.Errorf("fresh: %v", err)
	}
}

func TestRunTaskMachineOff(t *testing.T) {
	c := graphCore(t)
	node := workNode(t, c, "")
	task := restingTask(t, c, node, "done", time.Minute)
	if err := c.store.setDeviceStatus(task.Device, false, nil); err != nil {
		t.Fatal(err)
	}
	if got := c.taskHere(node); got != nil {
		t.Errorf("task %s is on a machine that does not answer", got.ID)
	}
}

// Only the agent's work counts: neither its rests nor what it waited for.
func TestWorkedTime(t *testing.T) {
	c := receiptCore(t)
	start := time.Now().Add(-10 * time.Hour).Truncate(time.Second)
	c.store.insertTask(&TaskRow{ID: "t-1", Device: "pc", Agent: "small", Runtime: "claude-code", Prompt: "Fix it", State: stateRunning})
	state := func(seq int, after time.Duration, s string) EventRow {
		return EventRow{Seq: seq, Time: start.Add(after), Type: "state", Data: map[string]any{"state": s}}
	}
	c.store.addEvents("t-1", []EventRow{
		state(1, 0, stateRunning), state(2, 10*time.Minute, stateWaitingPermission),
		state(3, 2*time.Hour, stateRunning), state(4, 2*time.Hour+5*time.Minute, stateIdle),
		state(5, 9*time.Hour, stateRunning)})
	task, _ := c.store.task("t-1")
	if got := c.workedTime(task, start.Add(9*time.Hour+3*time.Minute)); got != 18*time.Minute {
		t.Errorf("worked %s, want 18m", got)
	}
	// A limit the user set holds on that time.
	c.store.setContract("t-1", &taskContract{Objective: "x", Budget: &taskBudget{Minutes: 20}})
	c.harnessTick(start.Add(9*time.Hour + 4*time.Minute))
	if h := c.store.harness("t-1"); h.StopReason != "" {
		t.Error("stopped for the time it rested")
	}
	c.harnessTick(start.Add(9*time.Hour + 6*time.Minute))
	if h := c.store.harness("t-1"); h.StopReason != stopMinutes {
		t.Error("not stopped past its limit")
	}
}

// A task at work for hours is told, once then at each doubling, not cut.
func TestLongWorkTold(t *testing.T) {
	c := graphCore(t)
	node := workNode(t, c, "")
	task, err := c.runTask(context.Background(), runRequest{Title: "Écrire", Prompt: "Écris.", inNode: node})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	c.store.addEvents(task.ID, []EventRow{{Seq: 1, Time: start, Type: "state", Data: map[string]any{"state": stateRunning}}})
	c.store.updateTask(task.ID, map[string]any{"state": stateRunning})
	told := func(after time.Duration) string {
		c.tellLongWork(start.Add(after))
		var why string
		c.store.db.QueryRow(`SELECT why FROM attention WHERE ref = ?`, "task:"+task.ID).Scan(&why)
		return why
	}
	if why := told(2 * time.Hour); why != "" {
		t.Fatalf("told early: %q", why)
	}
	if why := told(3*time.Hour + time.Minute); !strings.Contains(why, "3 h") {
		t.Errorf("told %q", why)
	}
	if why := told(7 * time.Hour); !strings.Contains(why, "6 h") {
		t.Errorf("told %q", why)
	}
	if desiredOf(t, c, task.ID) != desiredRunning {
		t.Error("cut")
	}
}

// A turn that says done with a failed check is not a done one, and a task
// with work left in a repository it writes is never closed by time: what
// it did not commit would be lost.
func TestRestFor(t *testing.T) {
	c := graphCore(t)
	node := workNode(t, c, "")
	done := restingTask(t, c, node, "done", time.Minute)
	if got := c.restFor(done); got != restDone {
		t.Errorf("done: %s", got)
	}
	failed, err := c.runTask(context.Background(), runRequest{Title: "Écrire", Prompt: "Écris.", inNode: node})
	if err != nil {
		t.Fatal(err)
	}
	endStepTurn(t, c, failed.ID, "Fini", "done", map[string]any{"name": "tests", "ok": false, "run": "go test ./...", "exit_code": 1, "output": "FAIL"})
	if got := c.restFor(failed); got != restAsking {
		t.Errorf("a failed check: %s", got)
	}
	failed.Resources = []ResourceRef{{Kind: resRepo, Ref: "example/app", Access: accessWrite}}
	if got := c.restFor(failed); got != 0 {
		t.Errorf("work left in a repository: %s", got)
	}
}

// Said from the open page, with no node named: the task of that page.
func TestRunTaskNamesTheTaskOfTheTurnsNode(t *testing.T) {
	c := graphCore(t)
	node := workNode(t, c, "")
	task := restingTask(t, c, node, "done", time.Minute)
	c.turn.mu.Lock()
	c.turn.node = node
	c.turn.mu.Unlock()
	if _, err := c.brainRunTask(context.Background(), launchRequest{Ask: "Plus court."}); err == nil || !strings.Contains(err.Error(), task.ID) {
		t.Fatalf("a second task: %v", err)
	}
}

// The steps of a work count together, and each hands its page to the next.
func TestLongWorkInSteps(t *testing.T) {
	c := graphCore(t)
	page := workNode(t, c, "Le site en ligne.")
	ids, err := c.openSteps(context.Background(), page, []stepSpec{
		{Key: "a", Title: "Étudier", Prompt: "Étudie."}, {Key: "b", Title: "Écrire", Prompt: "Écris.", After: []string{"a"}}}, 0, stepOpener{author: byBrain})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	run := func(key string, seq int, at time.Time) string {
		st := stepNow(t, c, ids[key])
		c.store.addEvents(st.Task, []EventRow{{Seq: seq, Time: at, Type: "state", Data: map[string]any{"state": stateRunning}},
			{Seq: seq + 1, Time: at.Add(2 * time.Hour), Type: "state", Data: map[string]any{"state": stateIdle}}})
		return st.Task
	}
	first := run("a", 1, start)
	why := func() (s string) {
		c.tellLongWork(start.Add(5 * time.Hour))
		c.store.db.QueryRow(`SELECT why FROM attention WHERE ref = ?`, nodeRef(page)).Scan(&s)
		return s
	}
	endStepTurn(t, c, first, "Étudié", "done")
	if w := why(); w != "" {
		t.Errorf("told early: %q", w)
	}
	second, _ := c.store.task(stepNow(t, c, ids["b"]).Task)
	if second == nil || !strings.Contains(second.Prompt, "its page: node "+ids["a"]) {
		t.Fatalf("the next step is not given the page: %+v", second)
	}
	run("b", 1, start.Add(2*time.Hour))
	if w := why(); !strings.Contains(w, "3 h") {
		t.Errorf("told %q", w)
	}
}
