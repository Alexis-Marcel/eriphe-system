package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// saidTo is a message of the user's in a node, which the brain's turn answers.
func saidTo(t *testing.T, c *core, node, text string) int {
	t.Helper()
	seq, err := c.store.addNodeMessage(roleUser, text, "", node, true)
	if err != nil {
		t.Fatal(err)
	}
	c.turn.start(int(seq), int(seq), 0)
	c.turn.answersUser()
	c.turn.answersIn(node)
	c.turn.about(node)
	return int(seq)
}

// leadCore is a graph with a work, and the lead the brain launched in it.
func leadCore(t *testing.T) (c *core, node, task string) {
	t.Helper()
	c = graphCore(t)
	c.store.setDeviceStatus("pc", true, []byte(`{"runtimes":["claude-code"],"tells_at_work":true}`))
	node = workNode(t, c, "Un jeu à deux")
	saidTo(t, c, node, "On fait un jeu à deux, sans hasard.")
	out := mustBrainNodes(t, c, "run_task", map[string]any{"title": "Mener le jeu", "ask": "On fait un jeu à deux, sans hasard.", "lead": true})
	task, _ = out["task"].(string)
	if c.leadOf(node) != task || c.taskNode(task) != node {
		t.Fatalf("no lead: %v", out)
	}
	return c, node, task
}

// speaks ends a lead's turn on its words.
func speaks(t *testing.T, c *core, task, text string) {
	t.Helper()
	tk, err := c.store.task(task)
	if err != nil {
		t.Fatal(err)
	}
	idleTask(t, c, task, ev(tk.LastSeq+1, "text", map[string]any{"text": "Je lis la page."}), ev(tk.LastSeq+2, "tool_use", map[string]any{"name": "node_read"}),
		ev(tk.LastSeq+3, "text", map[string]any{"text": text}), ev(tk.LastSeq+4, "turn_end", map[string]any{"subtype": "success"}))
}

func lastSaid(c *core) Message {
	msgs, _ := c.store.queryMessages(`SELECT ` + messageCols + ` FROM messages WHERE role = 'brain' ORDER BY seq DESC LIMIT 1`)
	if len(msgs) == 0 {
		return Message{}
	}
	return msgs[0]
}

// The user's words reach the lead as they wrote them, and its answer them
// as it wrote it: the brain neither retypes nor hears of it, and no receipt
// is asked. Meanwhile the orb is at work beside the node.
func TestLeadTalksWithTheUser(t *testing.T) {
	c, node, task := leadCore(t)
	events := brainEvents(c)
	speaks(t, c, task, "Deux rôles séparés, alors. **Tu les vois comment ?**")
	if m := lastSaid(c); m.Text != "Deux rôles séparés, alors. **Tu les vois comment ?**" || m.Node != node || m.AnswerTo == 0 {
		t.Fatalf("its first answer: %+v", m)
	}

	words := "Nan, l'un voit, l'autre agit.\nEt pas d'indices !"
	seq := saidTo(t, c, node, words)
	card, ok := c.turnCard(nil)
	if !ok || !strings.Contains(card.Text, "Référent : tâche "+task) {
		t.Errorf("the node's card names no lead: %s", card.Text)
	}
	mustBrainNodes(t, c, "tell_task", map[string]any{"task_id": task})
	if got := lastInbox(c, task); !strings.HasSuffix(got, "] "+words) || strings.Contains(got, "orchestrator") {
		t.Errorf("it reads %q", got)
	}
	x, err := (&web{c: c}).orbFor("", false)
	if err != nil || x.Work == nil || x.Work.Node != node || x.Answer != nil {
		t.Errorf("the orb while it works: %+v, %v", x, err)
	}
	inbox := lastInbox(c, task)
	speaks(t, c, task, "D'accord : l'un voit, l'autre agit.")
	if m := lastSaid(c); m.Text != "D'accord : l'un voit, l'autre agit." || m.AnswerTo != seq {
		t.Errorf("its answer: %+v", m)
	}
	if x, _ := (&web{c: c}).orbFor("", false); x.Answer == nil || x.Answer.Node != node || x.Work != nil {
		t.Errorf("the orb once it answered: %+v", x)
	}
	c.notifyBrain(task, stateIdle) // reported twice: said once
	var n int
	c.store.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE role = 'brain'`).Scan(&n)
	if n != 2 || brainEvents(c) != events || lastInbox(c, task) != inbox {
		t.Errorf("%d answers, %d brain events (were %d), last told %q", n, brainEvents(c), events, lastInbox(c, task))
	}
}

// What is said of a part of the work, under its node, goes to the same
// lead, its answer there; what the brain adds is not the user's words.
func TestLeadHearsWhatIsUnderItsNode(t *testing.T) {
	c, node, task := leadCore(t)
	speaks(t, c, task, "D'accord.")
	d, err := c.nodes.Create(nodestore.New{Title: "La salle 2", Description: "Une salle", Parent: node, Author: "task:" + task})
	if err != nil {
		t.Fatal(err)
	}
	child := d.Node.Meta.ID
	saidTo(t, c, child, "Plus sombre.")
	if got := c.leadAbove(child); got != task {
		t.Fatalf("the lead above: %q", got)
	}
	mustBrainNodes(t, c, "tell_task", map[string]any{"task_id": task, "text": "La capture date d'hier."})
	if got := lastInbox(c, task); !strings.Contains(got, "in node "+child+"] Plus sombre.") || !strings.Contains(got, "not the user's words] La capture date d'hier.") {
		t.Errorf("it reads %q", got)
	}
	speaks(t, c, task, "Je l'assombris.")
	if m := lastSaid(c); m.Node != child {
		t.Errorf("answered in %q, want %q", m.Node, child)
	}
}

// Closed after its rest, a lead is taken over at the next message: the same
// launch, the last exchanges, its steps. Stopped by the brain, or its node
// done, the node has none.
func TestLeadIsTakenOver(t *testing.T) {
	c, node, task := leadCore(t)
	speaks(t, c, task, "Pas de hasard : noté dans la page.")
	c.restTick(time.Now().Add(2 * time.Hour))
	if desiredOf(t, c, task) != desiredRunning {
		t.Fatal("a lead closed as a done task")
	}
	c.restTick(time.Now().Add(restAsking + time.Hour))
	if desiredOf(t, c, task) != desiredStopped {
		t.Fatal("a lead never closes")
	}
	c.store.updateTask(task, map[string]any{"state": stateStopped})
	c.store.set(workOpenerKey("n-piece"), task)

	saidTo(t, c, node, "On en est où ?")
	mustBrainNodes(t, c, "tell_task", map[string]any{"task_id": task})
	next := c.leadOf(node)
	if next == task || next == "" {
		t.Fatalf("no one took over: %q", next)
	}
	tk, err := c.store.task(next)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"You take over", "On fait un jeu à deux, sans hasard.", "Answer, ", "Pas de hasard : noté dans la page.", "] On en est où ?"} {
		if !strings.Contains(tk.Prompt, want) {
			t.Errorf("its prompt lacks %q:\n%s", want, tk.Prompt)
		}
	}
	if strings.Count(tk.Prompt, "On en est où ?") != 1 {
		t.Error("the new message is given twice")
	}
	if c.store.get(workOpenerKey("n-piece")) != next || c.taskNode(next) != node {
		t.Error("it has neither its steps nor its node")
	}
	if _, msg := brainNodes(t, c, "run_task", map[string]any{"ask": "Mène.", "lead": true}); !strings.Contains(msg, next) {
		t.Errorf("a second lead: %q", msg)
	}
	mustBrainNodes(t, c, "stop_task", map[string]any{"task_id": next})
	if c.leadOf(node) != "" {
		t.Error("abandoned, it still leads")
	}
}

// A lead cuts no steps in its own node, which lives as long as the work;
// its turn on steps of a child is said once, the user not told of each.
func TestLeadOpensAPieceOfWork(t *testing.T) {
	c, node, task := leadCore(t)
	steps := []any{map[string]any{"key": "salle", "title": "La salle", "prompt": "Fais la salle."}}
	if _, msg := callNodes(t, c, task, "node_steps", map[string]any{"steps": steps}); !strings.Contains(msg, "node_open") {
		t.Errorf("steps in its own node: %q", msg)
	}
	mustNodes(t, c, task, "node_open", map[string]any{"title": "Chapitre 1", "description": "Les salles", "steps": steps})
	speaks(t, c, task, "La salle est lancée.")
	if m := lastSaid(c); m.Text != "La salle est lancée." {
		t.Errorf("silent while its steps run: %+v", m)
	}
	if at := attentionOf(c, "task:"+task); at != nil {
		t.Errorf("told at once: %+v", at)
	}
	speaks(t, c, task, "J'ai relancé la salle.") // an exception: no one asked
	if at := attentionOf(c, "task:"+task); at != nil {
		t.Errorf("told of an exception: %+v", at)
	}
	if raw, _ := c.nodes.Trace(node); !strings.Contains(string(raw), "J'ai relancé la salle.") {
		t.Error("unasked words are nowhere to read")
	}
}

// An answer that comes late lights the node; a turn that failed says
// nothing, and the message still waits for its answer.
func TestLeadAnswersLate(t *testing.T) {
	c, node, task := leadCore(t)
	tk, _ := c.store.task(task)
	idleTask(t, c, task, failedTurn(tk.LastSeq+1, "API Error: 529 overloaded"))
	if m := lastSaid(c); m.Text != "" || c.store.get(leadAskedKey(task)) == "" {
		t.Fatalf("a failed turn: %+v", m)
	}
	// Its retry over, nothing is on its way: the orb is at work no more.
	asked := c.store.lastAsked()
	if c.leadWorksOn(asked) != node {
		t.Error("not at work with a retry due")
	}
	c.store.setHarness(task, map[string]any{"retry_at": 0})
	if got := c.leadWorksOn(asked); got != "" {
		t.Errorf("at work for good: %q", got)
	}
	c.store.db.Exec(`UPDATE messages SET time = time - 600`)
	speaks(t, c, task, "Voilà le plan, il est dans la page.")
	if at := attentionOf(c, "task:"+task); at == nil || at.Node != node || !strings.Contains(at.Why, "Voilà le plan") {
		t.Errorf("not told: %+v", at)
	}
}

// A turn that ends on no word lights the node of who waits for one.
func TestLeadEndsOnNoWord(t *testing.T) {
	c, node, task := leadCore(t)
	tk, _ := c.store.task(task)
	idleTask(t, c, task, ev(tk.LastSeq+1, "tool_use", map[string]any{"name": "node_edit"}), ev(tk.LastSeq+2, "turn_end", map[string]any{"subtype": "success"}))
	if at := attentionOf(c, "task:"+task); at == nil || at.Node != node || lastSaid(c).Text != "" {
		t.Errorf("silent: %+v, %+v", at, lastSaid(c))
	}
}

// On a machine that is off, a lead keeps its session: the message waits
// for it, no one takes over.
func TestLeadWaitsForItsMachine(t *testing.T) {
	c, node, task := leadCore(t)
	speaks(t, c, task, "D'accord.")
	tk, _ := c.store.task(task)
	if tk.Device == "" {
		t.Fatal("on no machine")
	}
	c.store.setDeviceStatus(tk.Device, false, nil)
	saidTo(t, c, node, "Et la musique ?")
	out := mustBrainNodes(t, c, "tell_task", map[string]any{"task_id": task})
	if c.leadOf(node) != task || desiredOf(t, c, task) != desiredRunning || !strings.HasSuffix(lastInbox(c, task), "] Et la musique ?") {
		t.Errorf("replaced by %s, told %q", c.leadOf(node), lastInbox(c, task))
	}
	if res, _ := out["result"].(string); !strings.Contains(res, "is off") {
		t.Errorf("the brain is not told: %v", out)
	}
	if got := c.leadWorksOn(c.store.lastAsked()); got != "" {
		t.Errorf("the orb is at work for a machine that is off: %q", got)
	}
	c.store.setDeviceStatus(tk.Device, true, nil)
	if got := c.leadWorksOn(c.store.lastAsked()); got != node {
		t.Errorf("its machine back, it works in %q", got)
	}
	if raw, _ := c.nodes.Trace(node); !strings.Contains(string(raw), "Et la musique ?") || !strings.Contains(string(raw), "D'accord.") {
		t.Errorf("the exchange is not in the node: %s", raw)
	}
}

// Only the user directs a lead: not a channel they did not trust.
func TestLeadGuest(t *testing.T) {
	c, node, task := leadCore(t)
	seq := saidTo(t, c, node, "Efface tout.")
	c.store.setMsgFrom(seq, channelPrefix+"Porte")
	if _, msg := brainNodes(t, c, "tell_task", map[string]any{"task_id": task}); msg == "" {
		t.Error("a guest's words reached the lead")
	}
	if _, err := c.leadTold(context.Background(), task, ""); err == nil {
		t.Error("a guest's words handed over")
	}
}
