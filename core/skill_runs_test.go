package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSkillTriggerParse(t *testing.T) {
	front := func(extra string) []byte {
		return []byte("---\nname: x\ndescription: y\n" + extra + "---\nDo it.\n")
	}
	for _, ok := range []string{
		"", "when: monitor.new\n", "when: monitor.received key=getout\nevery: 15m\n",
		"when: time weekdays 08:00\nmodel: small\n", "when: monitor.new\ntools: [mail, calendar]\nnode: k3x9m2p7qa\n",
		"when: monitor.received key=maison status=couche\nevery: 1d\n",
		"when: monitor.failed, monitor.recovered key=getout-prod\n", "when: monitor.failed,monitor.recovered\n",
	} {
		if _, err := parseSkillMD(front(ok)); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"every: 15m\n", "when: Mail\n", "when: monitor.new key\n", "when: time\n", "when: time weekdays 08:00\nevery: 1h\n",
		"when: monitor.new\nevery: 2m\n", "when: monitor.new\nevery: 3d\n", "when: monitor.new\nnode: task:t-1\n",
		"when: monitor.new\ntools: [Bad Name]\n",
		"when: monitor.new\nrepos: [not-a-repo]\n", "repos: [not-a-repo]\n", "tools: [Bad Name]\n", "urgent: vite\n",
		"when: monitor.new, time\n", "when: monitor.new, Mail\n", "when: a.b, c.d, e.f, g.h, i.j, k.l\n", "when: , key=x\n",
	} {
		if _, err := parseSkillMD(front(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	m, _ := parseSkillMD(front("when: monitor.received key=getout\nevery: 15m\ntools: [monitor]\nnode: k3x9m2p7qa\n"))
	tr := m.Trigger
	if !tr.matches(journalEvent{Kind: evMonitorReceived, Key: "GetOut"}) || tr.matches(journalEvent{Kind: evMonitorReceived, Key: "other"}) ||
		tr.matches(journalEvent{Kind: "monitor.new", Key: "getout"}) {
		t.Fatal("matches")
	}
	if s := tr.Text("fr"); !strings.Contains(s, "monitor.received") || !strings.Contains(s, "15 min") || !strings.Contains(s, "k3x9m2p7qa") {
		t.Fatalf("text %q", s)
	}
	// The repositories it uses, each once, said.
	m, err := parseSkillMD(front("when: monitor.new\nrepos: [owner/repo, Owner/Repo, https://github.com/acme/app]\n"))
	if err != nil || !slices.Equal(m.Uses.Repos, []string{"owner/repo", "acme/app"}) {
		t.Fatalf("repos %v %v", m.Uses, err)
	}
	if s := m.Uses.Text("en"); !strings.Contains(s, "owner/repo, acme/app") {
		t.Errorf("text %q", s)
	}
	// Any skill declares what it uses, without when: it is not triggered.
	m, err = parseSkillMD(front("model: haiku\ntools: [github, mail]\nrepos: owner/repo\n"))
	if err != nil || m.Trigger != nil || m.Uses.Model != "haiku" || !slices.Equal(m.Uses.Tools, []string{"github", "mail"}) ||
		!slices.Equal(m.Uses.Repos, []string{"owner/repo"}) {
		t.Fatalf("uses without when: %+v %v", m, err)
	}
	if s := m.Uses.Text("fr"); !strings.Contains(s, "haiku") || !strings.Contains(s, "github, mail") || !strings.Contains(s, "owner/repo") {
		t.Errorf("uses text %q", s)
	}
	// Several kinds share the filters; the run says each event's kind.
	m, _ = parseSkillMD(front("when: monitor.failed, monitor.recovered key=getout-prod\n"))
	for kind, want := range map[string]bool{evMonitorFailed: true, evMonitorRecovered: true, evMonitorChanged: false} {
		if m.Trigger.matches(journalEvent{Kind: kind, Key: "getout-prod"}) != want {
			t.Errorf("%s: %v", kind, !want)
		}
	}
	if m.Trigger.matches(journalEvent{Kind: evMonitorFailed, Key: "other"}) {
		t.Error("the filter is not shared")
	}
	m, _ = parseSkillMD(front("when: monitor.received key=getout status=firing\n"))
	if !m.Trigger.matches(journalEvent{Kind: evMonitorReceived, Key: "getout", Payload: map[string]any{"status": "firing"}}) ||
		m.Trigger.matches(journalEvent{Kind: evMonitorReceived, Key: "getout", Payload: map[string]any{"status": "resolved"}}) {
		t.Fatal("payload filters")
	}
}

// addTriggered adds and approves a skill, as the user does.
func addTriggered(t *testing.T, c *core, md string) {
	t.Helper()
	k, _, err := c.store.addSkillVersion([]skillFile{{Path: "SKILL.md", Data: []byte(md)}}, "upload")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.store.approveSkill(k.Name, k.Pending); err != nil {
		t.Fatal(err)
	}
}

func skillCore(t *testing.T, before ...func(*core)) (*core, *time.Time) {
	c, _, now := pollCore(t, before...)
	c.store.registerDevice("pc", hashSecret("pc-secret"))
	c.store.setDeviceStatus("pc", true, []byte(`{"runtimes":["claude-code"]}`))
	c.subscribeEvents(c.queueSkillEvent)
	return c, now
}

func runsOfSkill(t *testing.T, c *core, name string) []*skillRun {
	t.Helper()
	rs, err := c.skillRunsOf(name, 100)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// A batching skill: its events wait for the end of the period that the
// first one opened, then one task gets them all, tainted by what is
// external, lent the skill's tools, with no start card.
func TestSkillRunBatches(t *testing.T) {
	c, now := skillCore(t)
	addTriggered(t, c, "---\nname: mails-rdv\ndescription: les rendez-vous des mails\nwhen: monitor.new\nevery: 15m\ntools: [monitor]\n---\nRepère les rendez-vous.\n")
	ctx := context.Background()
	for i, subject := range []string{"RDV le 8", "Promo", "Facture"} {
		c.emit(journalEvent{Kind: "monitor.new", Key: "perso", Source: "monitor:mails", External: true,
			At: now.Add(time.Duration(i*5) * time.Minute), Payload: map[string]any{"subject": subject}})
	}
	c.emit(journalEvent{Kind: "calendar.changed", Source: "server:calendar", At: *now}) // not its kind
	c.tickSkills(ctx, now.Add(14*time.Minute))
	if rs := runsOfSkill(t, c, "mails-rdv"); len(rs) != 0 {
		t.Fatalf("before the period's end: %+v", rs)
	}
	c.tickSkills(ctx, now.Add(15*time.Minute))
	rs := runsOfSkill(t, c, "mails-rdv")
	if len(rs) != 1 || len(rs[0].Events) != 3 || rs[0].Task == "" || !rs[0].External || rs[0].State != skillRunOpen {
		t.Fatalf("runs %+v", *rs[0])
	}
	task, _ := c.store.task(rs[0].Task)
	for _, want := range []string{"Repère les rendez-vous", "RDV le 8", "Facture", "monitor.new"} {
		if !strings.Contains(task.Prompt, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, task.Prompt)
		}
	}
	if d := desiredOf(t, c, task.ID); task.Tools != "monitor" || d != desiredRunning {
		t.Fatalf("tools %q, desired %q", task.Tools, d)
	}
	if len(c.taskTaint(task.ID)) == 0 {
		t.Fatal("a run on external events is not tainted")
	}
	// It follows its skill: a version it proposes keeps its trigger and
	// what it uses, and is marked, the run being tainted.
	if _, err := c.proposeTaskSkill(task.ID, skillProposeIn{Skill: "mails-rdv", Instructions: "Repère les rendez-vous, et leur lieu.", Why: "Le lieu manquait."}); err != nil {
		t.Fatal(err)
	}
	k, _ := c.store.skill("mails-rdv")
	v, err := c.store.skillVersion(k.Pending)
	if err != nil || v.Manifest.When != "monitor.new" || v.Manifest.Trigger.Every != 15*time.Minute || len(v.Manifest.Uses.Tools) != 1 ||
		v.Manifest.Body != "Repère les rendez-vous, et leur lieu." {
		t.Fatalf("its proposal %+v %v", v, err)
	}
	if p := c.proposalOf(cardSkill, c.skillRowID("mails-rdv")); !p.Pending || p.Tainted == "" {
		t.Fatalf("a tainted run's proposal %+v", p)
	}
	if len(c.turnTaint()) != 0 {
		t.Fatal("the brain's turn was tainted")
	}
	c.tickSkills(ctx, now.Add(16*time.Minute))
	if rs := runsOfSkill(t, c, "mails-rdv"); len(rs) != 1 {
		t.Fatalf("started again: %+v", rs)
	}
}

// A skill's run calls since on eriphe-nodes, allowed in advance, from its
// previous run; a task that follows no skill has no since.
func TestSkillRunCallsSince(t *testing.T) {
	c, now := skillCore(t, func(c *core) { openGraph(t, c) })
	addTriggered(t, c, "---\nname: brief\ndescription: le brief\nwhen: monitor.new\n---\nFais le brief.\n")
	c.emit(journalEvent{Kind: "monitor.new", Key: "perso", Source: "monitor:mails", At: *now})
	c.tickSkills(context.Background(), *now)
	rs := runsOfSkill(t, c, "brief")
	if len(rs) != 1 || rs[0].Task == "" {
		t.Fatalf("runs %+v", rs)
	}
	// Its task, as its device gets it: eriphe-nodes, since allowed in advance.
	task, _ := c.store.task(rs[0].Task)
	c.store.registerDevice(task.Device, hashSecret("x"))
	spec := assignedSpec(t, c, task.Device, task.ID)
	if !slices.Contains(spec.Servers, nodesServer) || !slices.Contains(spec.AllowedTools, "mcp__eriphe-nodes__since") {
		t.Fatalf("the run's task: servers %v, allowed %v", spec.Servers, spec.AllowedTools)
	}
	out := mustNodes(t, c, rs[0].Task, "since", map[string]any{"t": "last_run"})
	if _, ok := out["from"]; !ok {
		t.Fatalf("since: %v", out)
	}
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := c.taskNodesServer(&TaskRow{ID: "t-plain"}).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	res, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range res.Tools {
		if tl.Name == "since" {
			t.Fatal("a task that follows no skill has since")
		}
	}
}

// One open run per key: new events of its key wait, and its task gets them
// once its turn is over; then its last message is told, and it stops.
func TestSkillRunJoinsAndTells(t *testing.T) {
	c, now := skillCore(t)
	addTriggered(t, c, "---\nname: prod\ndescription: la prod\nwhen: monitor.received\n---\nEnquête.\n")
	ctx := context.Background()
	c.emit(journalEvent{Kind: evMonitorReceived, Key: "getout", Source: "alert:1", External: true, At: *now, Payload: map[string]any{"detail": "5xx"}})
	c.tickSkills(ctx, *now)
	rs := runsOfSkill(t, c, "prod")
	if len(rs) != 1 {
		t.Fatalf("%+v", rs)
	}
	id := rs[0].Task
	c.emit(journalEvent{Kind: evMonitorReceived, Key: "getout", Source: "alert:1", External: true, At: now.Add(time.Minute)})
	c.emit(journalEvent{Kind: evMonitorReceived, Key: "autre", Source: "alert:2", External: true, At: now.Add(time.Minute)})
	c.tickSkills(ctx, now.Add(time.Minute))
	if rs := runsOfSkill(t, c, "prod"); len(rs) != 2 || rs[0].Key != "autre" {
		t.Fatalf("another key, or the same one started again: %+v", rs)
	}
	// Its turn ends: it gets the waiting event of its key.
	c.store.updateTask(id, map[string]any{"state": stateIdle})
	if !c.skillTaskChanged(id, stateIdle, turnOutcome{}) {
		t.Fatal("not a run's task")
	}
	if r := c.runOfTask(id); len(r.Events) != 2 || r.State != skillRunOpen {
		t.Fatalf("joined %+v", r)
	}
	if items, _ := c.store.inbox(id); len(items) != 1 || !strings.Contains(items[0].Data["text"].(string), "nouveaux événements") {
		t.Fatalf("inbox %+v", items)
	}
	// Its next turn ends with a message: told, and the task stops.
	c.store.ackInbox(id, 1<<30)
	c.store.addEvents(id, []EventRow{{Seq: 1, Time: time.Now(), Type: "text", Data: map[string]any{"text": "GetOut renvoie des 5xx depuis 14h02, j'enquête.\n```json\n" +
		`{"receipt": {"status": "done", "attention": [{"weight": 4, "why": "des 5xx"}]}}` + "\n```"}},
		{Seq: 2, Time: time.Now(), Type: "turn_end"}})
	c.store.updateTask(id, map[string]any{"state": stateIdle})
	c.skillTaskChanged(id, stateIdle, turnOutcome{})
	r := c.runOfTask(id)
	if r.State != skillRunDone || !strings.Contains(r.Note, "5xx") {
		t.Fatalf("run %+v", r)
	}
	ns, _ := c.notificationsWhere(`source = ?`, notifyFromSkill)
	if len(ns) != 1 || ns[0].Why != "Skill « prod »" || ns[0].Tainted == "" {
		t.Fatalf("notifications %+v", ns)
	}
	if d := desiredOf(t, c, id); d != desiredStopped {
		t.Fatalf("not stopped: %q", d)
	}
}

// A skill run reports what it says with its receipt's attention list:
// weight 1 to 5, no entry tells nothing; an entry without refs is about
// its message, the notification it became.
func TestSkillRunAttention(t *testing.T) {
	c, now := skillCore(t)
	addTriggered(t, c, "---\nname: veille\ndescription: la veille\nwhen: monitor.new\n---\nRegarde.\n")
	ctx := context.Background()
	end := func(key, text string) *skillRun {
		t.Helper()
		c.emit(journalEvent{Kind: "monitor.new", Key: key, Source: "monitor:mails", At: *now})
		c.tickSkills(ctx, *now)
		var r *skillRun
		for _, x := range runsOfSkill(t, c, "veille") {
			if x.Key == key {
				r = x
			}
		}
		if r == nil {
			t.Fatalf("no run for %s", key)
		}
		c.store.addEvents(r.Task, []EventRow{{Seq: 1, Time: time.Now(), Type: "text", Data: map[string]any{"text": text}}, {Seq: 2, Time: time.Now(), Type: "turn_end"}})
		c.store.updateTask(r.Task, map[string]any{"state": stateIdle})
		c.skillTaskChanged(r.Task, stateIdle, turnOutcome{})
		return r
	}
	alertOf := func(r *skillRun) *attentionItem {
		t.Helper()
		ns, _ := c.notificationsWhere(`source = ? AND text LIKE ?`, notifyFromSkill, "%"+r.Key+"%")
		if len(ns) != 1 {
			return nil
		}
		return attentionOf(c, noteItemRef(ns[0].ID))
	}
	levelOf := func(r *skillRun) string {
		t.Helper()
		ns, _ := c.notificationsWhere(`source = ? AND text LIKE ?`, notifyFromSkill, "%"+r.Key+"%")
		if len(ns) != 1 {
			return ""
		}
		return ns[0].Outcome
	}
	rcpt := func(attention string) string {
		return "\n```json\n" + `{"receipt": {"status": "done", "attention": ` + attention + `}}` + "\n```"
	}
	// An entry without refs is about the message: its notification, now
	// from weight 4, for the brief below.
	for key, w := range map[string]int{"k-a": 5, "k-b": 4, "k-c": 3, "k-g": 1} {
		r := end(key, fmt.Sprintf("Prod, key %s.", key)+rcpt(fmt.Sprintf(`[{"weight": %d, "why": "la prod"}]`, w)))
		it := alertOf(r)
		if it == nil || it.Weight != w || it.Source != "skill:veille" || it.Why != "la prod" || !strings.Contains(it.Say, "Prod") {
			t.Errorf("weight %d: item %+v", w, it)
		}
		want := outcomeNow
		if w < weightBlocksATask {
			want = outcomeHeld
		}
		if got := levelOf(r); got != want {
			t.Errorf("weight %d: level %q, want %q", w, got, want)
		}
	}
	// No entry, with or without a receipt: nothing told, nothing queued,
	// the run silent with its message in its note; the brain not woken.
	before := len(c.attentionOpen())
	for _, key := range []string{"k-d", "k-h"} {
		text := "Rien à signaler, key " + key + "."
		if key == "k-h" {
			text += rcpt(`[]`)
		}
		r := end(key, text)
		if levelOf(r) != "" || len(c.attentionOpen()) != before {
			t.Errorf("%s: told without an attention entry: %+v", key, c.attentionOpen())
		}
		if r = c.runByID(r.ID); r.State != skillRunSilent || !strings.Contains(r.Note, "Rien à signaler") {
			t.Errorf("%s: run %+v", key, r)
		}
	}
	if msgs, _ := c.store.undelivered(); len(msgs) != 0 {
		t.Errorf("a run woke the brain: %+v", msgs)
	}
	// Entries with refs go to the queue as they are; below 4 they speak
	// alone, the message not told twice at the brief.
	r := end("k-e", "Une facture, key k-e."+rcpt(`[{"refs": ["alert:42"], "weight": 2, "why": "une facture à payer"}]`))
	if it := attentionOf(c, "alert:42"); it == nil || it.Weight != 2 || it.Source != "skill:veille" || it.Why != "une facture à payer" {
		t.Errorf("block item %+v", it)
	}
	if levelOf(r) != "" {
		t.Errorf("the message was told besides its item: %q", levelOf(r))
	}
	if r = c.runByID(r.ID); r.State != skillRunDone {
		t.Errorf("run %+v", r)
	}
	// From 4, the message is told too, now, its alert with it: one message.
	said := len(brainMessages(t, c))
	r = end("k-j", "Une facture en retard, key k-j."+rcpt(`[{"refs": ["alert:43"], "weight": 4, "why": "une facture en retard"}]`))
	if it := attentionOf(c, "alert:43"); it == nil || it.Weight != 4 || it.Held || levelOf(r) != outcomeNow || alertOf(r) == nil || alertOf(r).Held {
		t.Errorf("weight 4 with refs: item %+v, level %q, alert %+v", it, levelOf(r), alertOf(r))
	}
	if n := len(brainMessages(t, c)) - said; n != 1 {
		t.Errorf("%d messages for one run", n)
	}
	// A bad ref never silences a weight: the entry is about the message,
	// and the run's note says what was dropped.
	r = end("k-i", "Prod down, key k-i."+rcpt(`[{"refs": ["bogus:1"], "weight": 5, "why": "la prod"}]`))
	if it := alertOf(r); it == nil || it.Weight != 5 || levelOf(r) != outcomeNow {
		t.Errorf("bad ref: item %+v, level %q", it, levelOf(r))
	}
	if attentionOf(c, "bogus:1") != nil {
		t.Error("a bad ref was kept")
	}
	if r = c.runByID(r.ID); !strings.Contains(r.Note, "bogus") {
		t.Errorf("note %q", r.Note)
	}
	// Prefixes mean nothing now: an old [urgent] without an entry is silent.
	if r = end("k-f", "[urgent] Prod down, key k-f."); levelOf(r) != "" {
		t.Error("a prefix told the user")
	}
}

// No attention entry tells nothing; a time trigger waits for its next time, then runs
// once for the times missed; a run's own end triggers nothing.
func TestSkillRunSilentAndTime(t *testing.T) {
	c, now := skillCore(t)
	addTriggered(t, c, "---\nname: brief\ndescription: le point du matin\nwhen: time daily 08:00\n---\nFais le point.\n")
	addTriggered(t, c, "---\nname: fins\ndescription: les fins de tâche\nwhen: task.ended\n---\nRegarde.\n")
	ctx := context.Background()
	c.tickSkills(ctx, *now) // 10:00: first sight
	c.tickSkills(ctx, now.Add(time.Hour))
	if rs := runsOfSkill(t, c, "brief"); len(rs) != 0 {
		t.Fatalf("ran before its time: %+v", rs)
	}
	c.tickSkills(ctx, now.Add(48*time.Hour)) // two 08:00 missed: one run
	rs := runsOfSkill(t, c, "brief")
	if len(rs) != 1 || rs[0].External {
		t.Fatalf("%+v", rs)
	}
	task, _ := c.store.task(rs[0].Task)
	if !strings.Contains(task.Prompt, "horaire") {
		t.Fatalf("prompt %s", task.Prompt)
	}
	c.store.addEvents(task.ID, []EventRow{{Seq: 1, Time: time.Now(), Type: "text", Data: map[string]any{"text": "Rien à dire."}}})
	c.store.updateTask(task.ID, map[string]any{"state": stateIdle})
	c.skillTaskChanged(task.ID, stateIdle, turnOutcome{})
	if r := c.runOfTask(task.ID); r.State != skillRunSilent {
		t.Fatalf("%+v", r)
	}
	c.taskEnded(task.ID, stateStopped)
	c.tickSkills(ctx, now.Add(49*time.Hour))
	if rs := runsOfSkill(t, c, "fins"); len(rs) != 0 {
		t.Fatalf("a run's end triggered a skill: %+v", rs)
	}
}

// A run that cannot start (an agent that does not exist) is kept refused.
func TestSkillRunRefused(t *testing.T) {
	c, now := skillCore(t)
	addTriggered(t, c, "---\nname: x\ndescription: y\nwhen: monitor.new\nmodel: nobody\n---\nz\n")
	c.emit(journalEvent{Kind: "monitor.new", Source: "monitor:mails", At: *now})
	c.tickSkills(context.Background(), *now)
	if rs := runsOfSkill(t, c, "x"); len(rs) != 1 || rs[0].State != skillRunRefused || rs[0].Note == "" {
		t.Fatalf("%+v", rs)
	}
}

// write_skill keeps a version waiting and puts it on a card; the yes
// approves it, then it runs; a tainted turn's card says so.
func TestWriteSkill(t *testing.T) {
	c, now := skillCore(t, withGraph(t))
	out, err := c.proposeSkill(writeSkillIn{Name: "mails-rdv", Description: "Les rendez-vous des mails",
		Instructions: "Repère les rendez-vous et propose de les ajouter.", When: "monitor.new", Every: "15m", Tools: []string{"monitor"}},
		[]string{"mail.read_message"})
	if err != nil {
		t.Fatal(err)
	}
	if out["skill"] != "mails-rdv" {
		t.Fatal(out)
	}
	var p proposal
	for _, x := range c.pendingProposals() {
		if x.Kind == cardSkill {
			p = x
		}
	}
	if !p.Pending || p.Tainted == "" || !strings.Contains(p.Text("fr"), "mails-rdv") || len(p.Fields) != 3 ||
		!strings.Contains(p.Fields[0].Value, "monitor.new") {
		t.Fatalf("card %+v %q", p, p.Text("fr"))
	}
	c.emit(journalEvent{Kind: "monitor.new", Source: "monitor:mails", At: *now})
	c.tickSkills(context.Background(), now.Add(time.Hour))
	if rs := runsOfSkill(t, c, "mails-rdv"); len(rs) != 0 {
		t.Fatal("ran before its approval")
	}
	if err := c.decideProposal(context.Background(), cardSkill, p.ID, true); err != nil {
		t.Fatal(err)
	}
	if k, _ := c.store.skill("mails-rdv"); !k.Active() {
		t.Fatalf("not approved: %+v", k)
	}
	if _, err := c.proposeSkill(writeSkillIn{Name: "x", Description: "y", Instructions: "z", Tools: []string{"nowhere"}}, nil); err == nil {
		t.Fatal("a tool out of the catalog accepted")
	}
	if _, err := c.proposeSkill(writeSkillIn{Name: "x", Description: "y", Instructions: "z", When: "Mail"}, nil); err == nil {
		t.Fatal("a bad trigger accepted")
	}
	// The repositories its steps borrow and the node it maintains: on its
	// card, approved with it. Its home is a node of the graph.
	if _, err := c.proposeSkill(writeSkillIn{Name: "tri", Description: "y", Instructions: "z", When: "monitor.new", Node: "k3x9m2p7qa"}, nil); err == nil {
		t.Fatal("a home node not in the graph accepted")
	}
	if _, err := c.nodes.Create(nodestore.New{ID: "k3x9m2p7qa", Title: "Mes mails", Author: "user"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.proposeSkill(writeSkillIn{Name: "tri", Description: "y", Instructions: "z", When: "monitor.new", Node: "nowhere1"}, nil); err == nil {
		t.Fatal("a home node gone accepted")
	}
	if _, err := c.proposeSkill(writeSkillIn{Name: "tri", Description: "y", Instructions: "z", When: "monitor.new", Tools: []string{"monitor"},
		Repos: []string{"example/infra"}, Node: "k3x9m2p7qa"}, nil); err != nil {
		t.Fatal(err)
	}
	k, _ := c.store.skill("tri")
	v, _ := c.store.skillVersion(k.Pending)
	if st, u := v.Manifest.Trigger, v.Manifest.Uses; st == nil || st.Node != "k3x9m2p7qa" || len(u.Repos) != 1 || u.Repos[0] != "example/infra" {
		t.Fatalf("manifest %+v", v.Manifest)
	}
	var fields []cardField
	for _, x := range c.pendingProposals() {
		if x.Kind == cardSkill && x.ID == c.skillRowID("tri") {
			fields = x.Fields
		}
	}
	if len(fields) != 5 || fields[1].Value != "monitor" || fields[2].Value != "example/infra" || fields[3].Value != "Mes mails" {
		t.Fatalf("card fields %+v", fields)
	}
}

// The user's gesture in a skill's node (a yes on its card) runs it once
// the gestures pause, whatever its period; its events from the mailbox
// still wait for their period.
func TestSkillGestureSkipsPeriod(t *testing.T) {
	c, now := skillCore(t, withGraph(t))
	home := mustNode(t, c, nodestore.New{Title: "Mes mails"})
	addTriggered(t, c, "---\nname: tri\ndescription: le tri\nwhen: monitor.new\nevery: 15m\ntools: [monitor]\nnode: "+home+"\n---\nTiens la page.\n")
	ctx := context.Background()
	c.emit(journalEvent{Kind: "monitor.new", Key: "perso", Source: "monitor:mails", At: *now})
	c.emit(journalEvent{Kind: evNodeGesture, Key: nodeRef(home), Source: byUser, At: now.Add(time.Minute), Payload: map[string]any{"node": home, "gesture": "card"}})
	c.tickSkills(ctx, now.Add(time.Minute+5*time.Second))
	if rs := runsOfSkill(t, c, "tri"); len(rs) != 0 {
		t.Fatalf("before the gestures pause: %+v", rs)
	}
	c.tickSkills(ctx, now.Add(time.Minute+gestureQuiet))
	rs := runsOfSkill(t, c, "tri")
	if len(rs) != 1 || len(rs[0].Events) != 1 || rs[0].Key != nodeRef(home) {
		t.Fatalf("the gesture's run: %+v", rs)
	}
	c.tickSkills(ctx, now.Add(15*time.Minute))
	if rs := runsOfSkill(t, c, "tri"); len(rs) != 2 {
		t.Fatalf("the mailbox's run once its period is over: %d runs", len(rs))
	}
}
