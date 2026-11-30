package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// The tools that write skills and monitors.
var skillMakerTools = []string{"write_skill", "write_monitor", "try_monitor"}

// The brain writes no skill nor monitor: it launches the task that does
// (#844), and keeps their reads to choose a skill for run_task.
func TestBrainWritesNoSkill(t *testing.T) {
	c := newCatalogCore(t)
	sess := connectServer(t, newMCPServer(c))
	res, err := sess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	for _, name := range skillMakerTools {
		if slices.Contains(names, name) {
			t.Errorf("the brain has %s", name)
		}
	}
	for _, name := range []string{"list_skills", "read_skill", "skill_runs", "monitors", "run_task"} {
		if !slices.Contains(names, name) {
			t.Errorf("the brain lost %s", name)
		}
	}
	for _, name := range skillMakerTools {
		if _, ok := brainToolClass[name]; ok {
			t.Errorf("the brain's budget still counts %s", name)
		}
	}
}

// A task the brain launches with make_skills proposes a skill and its
// monitor: one card, raised by the task, waiting in the node it works
// for, where the user asked for it; nothing is
// made before the yes, which makes both. Its instructions say how.
func TestMakeSkillsTaskProposes(t *testing.T) {
	c, _, _ := viewCore(t)
	home := mustNode(t, c, nodestore.New{Title: "Mes mails", Description: "Les mails à traiter."})
	task, spec := launched(t, c, map[string]any{"title": "Écrire le tri", "ask": "Propose le skill qui trie mes mails.", "node": home,
		"make_skills": true, "resources": []any{map[string]any{"kind": "tool", "ref": "monitor"}}})
	if !strings.Contains(spec.AppendSystemPrompt, skillMakerInstruction) {
		t.Error("the task is not told how to make skills")
	}
	out := mustNodes(t, c, task.ID, "try_monitor", map[string]any{"server": "monitor", "resource": "monitor://received", "cond": "new", "path": "messages", "id": "id"})
	if out["works"] != true {
		t.Fatalf("its try: %v", out)
	}
	sk := mailSkill("Note chaque mail.")
	sk["node"] = home
	out = mustNodes(t, c, task.ID, "write_skill", sk)
	ref, _ := out["card"].(string)
	if ref == "" {
		t.Fatalf("no card: %v", out)
	}
	if got := c.cardNodes(ref); !slices.Equal(got, []string{home}) {
		t.Fatalf("its card waits in %v, want the node it works for", got)
	}
	if c.cardRaiser(ref) != c.taskAuthor(task.ID) {
		t.Errorf("raised by %q, want the task", c.cardRaiser(ref))
	}
	if k, _ := c.store.skill("tri-mails"); k == nil || k.Approved != "" {
		t.Fatalf("approved before the yes: %+v", k)
	}
	if _, err := c.monitorNamed("mails"); err == nil {
		t.Fatal("its monitor is made before the yes")
	}
	card, _ := skillCard(c, "tri-mails")
	if err := c.decideProposal(context.Background(), cardSkill, card.ID, true); err != nil {
		t.Fatal(err)
	}
	if k, _ := c.store.skill("tri-mails"); k == nil || !k.Active() {
		t.Fatal("the yes did not approve it")
	}
	if _, err := c.monitorNamed("mails"); err != nil {
		t.Fatal("the yes did not make its monitor")
	}

	// A monitor alone, or its change: its card too.
	out = mustNodes(t, c, task.ID, "write_monitor", map[string]any{"name": "invitations", "server": "monitor", "resource": "monitor://invitations", "cond": "new", "path": "invitations", "id": "id"})
	if ref, _ := out["card"].(string); !slices.Equal(c.cardNodes(ref), []string{home}) {
		t.Fatalf("the monitor's card waits in %v", c.cardNodes(ref))
	}
}

// A tainted task's proposal says so on its card; a try reads only what
// the task is lent outright, never what it is lent held back.
func TestMakeSkillsTaskTaintedAndLent(t *testing.T) {
	c, _, _ := viewCore(t)
	home := mustNode(t, c, nodestore.New{Title: "Mes mails", Description: "Les mails à traiter."})
	task, _ := launched(t, c, map[string]any{"title": "Écrire le tri", "ask": "Propose le skill.", "node": home, "make_skills": true})
	out := mustNodes(t, c, task.ID, "try_monitor", map[string]any{"server": "monitor", "tool": "alerts"})
	if out["works"] != false || !strings.Contains(out["error"].(string), "not lent") {
		t.Fatalf("a try of what it is not lent: %v", out)
	}
	held, _ := launched(t, c, map[string]any{"title": "Écrire le tri", "ask": "Propose le skill.", "node": home, "make_skills": true,
		"resources": []any{map[string]any{"kind": "tool", "ref": "monitor", "hold": true}}})
	for _, try := range []map[string]any{
		{"server": "monitor", "tool": "alerts"},
		{"server": "monitor", "resource": "monitor://received", "cond": "new", "path": "messages", "id": "id"},
	} {
		if out := mustNodes(t, c, held.ID, "try_monitor", try); out["works"] != false {
			t.Errorf("a try of a tool lent held back: %v", out)
		}
	}
	c.taskRead(task.ID, "mail.read")
	mustNodes(t, c, task.ID, "write_skill", map[string]any{"name": "jour", "description": "Le point du jour.", "instructions": "Fais le point.", "when": "time daily 08:00"})
	if p, ok := skillCard(c, "jour"); !ok || p.Tainted == "" {
		t.Fatalf("a tainted task's card: %+v", p)
	}
}

// Only a task the brain launches with make_skills has the tools: not a
// task launched without it, nor one code starts (a skill's run), even if
// it asks for them.
func TestSkillToolsOnlyForMakeSkills(t *testing.T) {
	c := launchCore(t)
	home := mustNode(t, c, nodestore.New{Title: "Notes", Description: "Mes notes."})
	plain, spec := launched(t, c, map[string]any{"ask": "Range mes notes.", "node": home})
	if strings.Contains(spec.AppendSystemPrompt, skillMakerInstruction) {
		t.Error("a plain task is told to make skills")
	}
	for _, name := range skillMakerTools {
		if slices.Contains(taskToolNames(t, c, plain.ID), name) {
			t.Errorf("a plain task has %s", name)
		}
	}
	coded, err := c.runTask(context.Background(), runRequest{Prompt: "Trie.", Node: home, makeSkills: true})
	if err != nil {
		t.Fatal(err)
	}
	if c.taskMakesSkills(coded.ID) {
		t.Error("a task code started makes skills")
	}
	if slices.Contains(taskToolNames(t, c, coded.ID), "write_skill") {
		t.Error("a task code started writes skills")
	}
}

// taskToolNames are the tools of a task's eriphe-nodes.
func taskToolNames(t *testing.T, c *core, task string) []string {
	t.Helper()
	tk, err := c.store.task(task)
	if err != nil {
		t.Fatal(err)
	}
	res, err := connectServer(t, c.taskNodesServer(tk)).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	return names
}

// A change of a monitor already approved, proposed by a task, gets a card
// of its own, shown at once in the node the task works for: the first was
// decided, the change waits while the approved one looks.
func TestMakeSkillsTaskChangesAMonitor(t *testing.T) {
	c, _, _ := viewCore(t)
	home := mustNode(t, c, nodestore.New{Title: "La prod", Description: "Ce qu'on surveille de la prod."})
	task, _ := launched(t, c, map[string]any{"title": "Surveiller la prod", "ask": "Propose la surveillance.", "node": home,
		"make_skills": true, "resources": []any{map[string]any{"kind": "tool", "ref": "monitor"}}})
	spec := map[string]any{"name": "etat", "server": "monitor", "tool": "status", "args": map[string]any{"service": "web"}, "every": "5m"}
	ref, _ := mustNodes(t, c, task.ID, "write_monitor", spec)["card"].(string)
	card := func() (id int64, state string) {
		c.store.db.QueryRow(`SELECT id, state FROM convo_cards WHERE ref = ?`, ref).Scan(&id, &state)
		return
	}
	first, state := card()
	if first == 0 || state != cardPending {
		t.Fatalf("its card: %d %s", first, state)
	}
	if _, err := c.decideCard(context.Background(), first, true, "click"); err != nil {
		t.Fatal(err)
	}
	spec["every"] = "15m"
	if again, _ := mustNodes(t, c, task.ID, "write_monitor", spec)["card"].(string); again != ref {
		t.Fatalf("its change's card %q, want %q", again, ref)
	}
	if id, state := card(); id == first || state != cardPending {
		t.Fatalf("the change has no card of its own: id %d (first %d) %s", id, first, state)
	}
	if got := c.cardNodes(ref); !slices.Equal(got, []string{home}) {
		t.Fatalf("the change's card waits in %v", got)
	}
	if m, _ := c.monitorNamed("etat"); m.State != monitorOn || m.Pending == nil {
		t.Fatalf("the approved one should look while its change waits: %+v", m)
	}
}

// What a try may read: lent outright, its tool or its server for a
// resource; never what is lent held back only.
func TestTriedLent(t *testing.T) {
	tool := monitorSpec{Server: "monitor", Tool: "alerts"}
	res := monitorSpec{Server: "monitor", Resource: "monitor://received"}
	outright := []ResourceRef{{Kind: resTool, Ref: "monitor"}}
	held := []ResourceRef{{Kind: resTool, Ref: "monitor", Hold: true}}
	both := []ResourceRef{{Kind: resTool, Ref: "monitor.alerts"}, {Kind: resTool, Ref: "monitor", Hold: true}}
	for _, tc := range []struct {
		grant []string
		lent  []ResourceRef
		s     monitorSpec
		want  bool
	}{
		{[]string{"monitor"}, outright, tool, true},
		{[]string{"monitor"}, outright, res, true},
		{[]string{"monitor"}, held, tool, false},
		{[]string{"monitor"}, held, res, false},
		{[]string{"monitor.alerts", "monitor"}, both, tool, true},
		{[]string{"monitor.alerts", "monitor"}, both, res, true},
		{nil, nil, tool, false},
		{[]string{"other"}, nil, res, false},
	} {
		if got := triedLent(tc.grant, tc.lent, tc.s); got != tc.want {
			t.Errorf("triedLent(%v, %v, %s) = %v, want %v", tc.grant, tc.lent, tc.s.source(), got, tc.want)
		}
	}
}
