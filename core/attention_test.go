package main

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

func attentionOf(c *core, ref string) *attentionItem {
	items := c.attentionWhere(`ref = ?`, ref)
	if len(items) == 0 {
		return nil
	}
	return &items[0]
}

// attentionCore is a core with a graph, a pusher whose pushes a fake
// browser receives, and its clock at now in the user's zone.
func attentionCore(t *testing.T, now time.Time) (*core, *browser) {
	t.Helper()
	c := graphCore(t)
	p, err := newPusher(c.store)
	if err != nil {
		t.Fatal(err)
	}
	c.push = p
	b := newBrowser(t, p.pub)
	p.client = b.srv.Client()
	p.subscribe(b.sub("/push/1"))
	t.Cleanup(p.pending.Wait)
	c.store.set("notify_zone", "Europe/Paris")
	c.notifyClock = func() time.Time { return now }
	return c, b
}

func pushedCount(c *core, b *browser) int {
	c.push.pending.Wait()
	return len(b.received())
}

// A signal is about a node, where what it says is written: without one,
// or on a node that is not there, it is refused.
func TestSignalNeedsANode(t *testing.T) {
	c, _ := attentionCore(t, at(t, "2026-11-04", "10:00"))
	if _, err := c.signal(signalIn{Weight: 3, Why: "x"}); err == nil {
		t.Fatal("a signal without a node entered")
	}
	if _, err := c.signal(signalIn{Node: "nothere000", Weight: 3, Why: "x"}); err == nil {
		t.Fatal("a signal on no node entered")
	}
	id := workNode(t, c, "")
	if _, err := c.signal(signalIn{Node: id, Weight: 3}); err == nil {
		t.Fatal("a signal without why entered")
	}
}

// What enters lights its node on the graph at its weight, the heaviest
// of its items; opening the node puts it out; a card's stays until its
// card is answered.
func TestSignalLightsItsNode(t *testing.T) {
	c, _ := attentionCore(t, at(t, "2026-11-04", "10:00"))
	id := workNode(t, c, "")
	if g := c.graphRow(mustSum(t, c, id)); g.Attention != nil {
		t.Fatalf("lit before anything: %+v", g.Attention)
	}
	c.signal(signalIn{Node: id, Ref: "mail:1", Weight: 2, Why: "Une facture", Source: "skill:mail"})
	c.signal(signalIn{Node: id, Weight: 3, Why: "L'étude est prête", Source: "task:t-1"})
	g := c.graphRow(mustSum(t, c, id))
	if g.Attention == nil || g.Attention.Weight != 3 || g.Attention.Why != "L'étude est prête" || g.Attention.Act {
		t.Fatalf("attention %+v", g.Attention)
	}
	if !strings.Contains(c.attentionBlock(), "L'étude est prête") {
		t.Errorf("the brain does not read it: %q", c.attentionBlock())
	}
	c.attentionSeen([]string{id})
	if g := c.graphRow(mustSum(t, c, id)); g.Attention != nil {
		t.Fatalf("still lit once opened: %+v", g.Attention)
	}
	if c.attentionBlock() != "" {
		t.Error("the brain still reads what the user saw")
	}
}

// Items about the same ref merge while unseen: the heaviest weight, the
// latest why. Once seen, a new signal starts afresh.
func TestSignalMergeByRef(t *testing.T) {
	c, _ := attentionCore(t, at(t, "2026-11-04", "23:30")) // quiet: nothing sent
	id := workNode(t, c, "")
	c.signal(signalIn{Node: id, Weight: 4, Why: "a bill due today"})
	c.signal(signalIn{Node: id, Weight: 2, Why: "the bill, paid?"})
	if it := attentionOf(c, nodeRef(id)); it == nil || it.Weight != 4 || it.Why != "the bill, paid?" {
		t.Fatalf("merged %+v", it)
	}
	c.attentionSeen([]string{id})
	c.signal(signalIn{Node: id, Weight: 2, Why: "another bill"})
	if it := attentionOf(c, nodeRef(id)); it == nil || it.Weight != 2 || it.Seen {
		t.Fatalf("afresh %+v", it)
	}
	c.attentionDone(nodeRef(id))
	if attentionOf(c, nodeRef(id)) != nil {
		t.Error("an item done stays")
	}
}

// What is sent: 1 and 2 never (the graph only); 3 and 4 in the day, not
// in the quiet hours; 5 at any hour; what external content raised too, by
// its weight; once at a weight, again only heavier;
// what external content raised, never on its own weight.
func TestSignalSentByWeight(t *testing.T) {
	c, b := attentionCore(t, at(t, "2026-11-04", "10:00"))
	a, n, x := workNode(t, c, ""), workNode(t, c, ""), workNode(t, c, "")
	for w, want := range map[int]string{1: signalGraph, 2: signalGraph} {
		if out, _ := c.signal(signalIn{Node: a, Ref: "k:" + string(rune('0'+w)), Weight: w, Why: "léger"}); out.Outcome != want {
			t.Fatalf("weight %d: %+v", w, out)
		}
	}
	if pushedCount(c, b) != 0 {
		t.Fatal("a light thing was sent")
	}
	out, _ := c.signal(signalIn{Node: n, Weight: 3, Why: "L'étude est prête", Source: "task:t-1"})
	if out.Outcome != signalSent || pushedCount(c, b) != 1 {
		t.Fatalf("a 3 in the day: %+v", out)
	}
	got := b.received()[0]
	if got.Body != "L'étude est prête" || got.URL != nodeAt(n) {
		t.Fatalf("pushed %+v", got)
	}
	if out, _ := c.signal(signalIn{Node: n, Weight: 3, Why: "toujours prête"}); out.Outcome != signalGraph || pushedCount(c, b) != 1 {
		t.Fatalf("sent twice at one weight: %+v", out)
	}
	if out, _ := c.signal(signalIn{Node: n, Weight: 4, Why: "elle t'attend"}); out.Outcome != signalSent || pushedCount(c, b) != 2 {
		t.Fatalf("heavier, not sent: %+v", out)
	}
	if out, _ := c.signal(signalIn{Node: x, Weight: 3, Why: "La prod", Tainted: []string{"mail"}}); out.Outcome != signalSent || pushedCount(c, b) != 3 {
		t.Fatalf("external content not sent by its weight: %+v", out)
	}
	if it := attentionOf(c, nodeRef(x)); it == nil || it.Weight != weightProposal || !it.tainted {
		t.Fatalf("external item %+v", it)
	}

	c.notifyClock = func() time.Time { return at(t, "2026-11-04", "23:30") }
	night := workNode(t, c, "")
	if out, _ := c.signal(signalIn{Node: night, Weight: 4, Why: "une PR attend"}); out.Outcome != signalGraph || out.Reason != reasonQuiet {
		t.Fatalf("a 4 at night: %+v", out)
	}
	if out, _ := c.signal(signalIn{Node: night, Ref: "prod", Weight: 5, Why: "La prod est tombée"}); out.Outcome != signalSent || pushedCount(c, b) != 4 {
		t.Fatalf("a 5 at night: %+v", out)
	}
}

// The node brings the user back, not each of its items: a batch of cards
// raised on one node is sent once, until the user opens it; heavier, it is
// sent again.
func TestSignalOncePerNode(t *testing.T) {
	c, b := attentionCore(t, at(t, "2026-11-04", "10:00"))
	n := workNode(t, c, "")
	for i := range 30 {
		c.signal(signalIn{Node: n, Ref: cardItemRef(int64(i + 1)), Weight: 3, Why: "Accepter le changement", Asked: true})
	}
	if got := pushedCount(c, b); got != 1 {
		t.Fatalf("30 cards on one node sent %d times", got)
	}
	if out, _ := c.signal(signalIn{Node: n, Ref: "card:99", Weight: 4, Why: "une tâche attend", Asked: true}); out.Outcome != signalSent {
		t.Fatalf("heavier, not sent: %+v", out)
	}
	c.store.db.Exec(`UPDATE attention SET time = time - 10 WHERE node = ?`, n)
	c.attentionSeen([]string{n})
	if out, _ := c.signal(signalIn{Node: n, Ref: "card:100", Weight: 3, Why: "encore une", Asked: true}); out.Outcome != signalSent || pushedCount(c, b) != 3 {
		t.Fatalf("opened, then a new card not sent: %+v", out)
	}
}

// A node open in front of the user is seen: what is signalled there is
// shown, not sent.
func TestSignalInFrontIsSeen(t *testing.T) {
	c, b := attentionCore(t, at(t, "2026-11-04", "10:00"))
	id := workNode(t, c, "")
	c.push.seen("tab-1", true)
	c.store.set(espaceViewKey, `{"open":["`+id+`"]}`)
	out, _ := c.signal(signalIn{Node: id, Weight: 4, Why: "regarde"})
	if out.Outcome != signalGraph || pushedCount(c, b) != 0 {
		t.Fatalf("sent while in front: %+v", out)
	}
	if g := c.graphRow(mustSum(t, c, id)); g.Attention != nil {
		t.Fatalf("lit while in front: %+v", g.Attention)
	}
}

// A skill's urgent text goes at any hour, once a run, as a 5 on the
// run's node.
func TestSignalUrgentSkillAtNight(t *testing.T) {
	c, b := attentionCore(t, at(t, "2026-11-05", "03:00"))
	out, err := c.signal(signalIn{Node: workNode(t, c, ""), Ref: "skill:veille", Weight: weightInterrupts, Why: "Ton skill « veille » est urgent",
		Say: "La prod est en panne. Regarde Eriphe.", Source: notifyFromUrgent, Asked: true, Urgent: true})
	if err != nil || out.Outcome != signalSent || out.Reason != reasonWatch {
		t.Fatalf("%+v %v", out, err)
	}
	if pushedCount(c, b) != 1 || b.received()[0].Body != "La prod est en panne. Regarde Eriphe." {
		t.Fatalf("pushed %+v", b.received())
	}
}

// A receipt's attention block, as runs wrote before the signal tool, goes
// the one way: each ref on its node, an entry without refs on the run's.
func TestReceiptSignalsGoToNodes(t *testing.T) {
	c, _ := attentionCore(t, at(t, "2026-11-04", "23:30"))
	home, other := workNode(t, c, ""), workNode(t, c, "")
	n := c.attendSignals([]attentionSignal{
		{Weight: 3, Why: "Sixième coupure"},
		{Refs: []string{nodeRef(other), "project:site"}, Weight: 2, Why: "À lier"},
		{Refs: []string{"project:site"}, Weight: 4, Why: "Un projet"},
	}, nil, "", home, "skill:veille", nil)
	if n != 2 {
		t.Fatalf("%d items", n)
	}
	if it := attentionOf(c, nodeRef(home)); it == nil || it.Weight != 4 || it.Source != "skill:veille" {
		t.Fatalf("run's node %+v", it)
	}
	if it := attentionOf(c, nodeRef(other)); it == nil || it.Weight != 2 {
		t.Fatalf("other node %+v", it)
	}
}

// The user hears of a task they asked for once it ends, on its node, at
// 3 (failed: 4); never of a task anyone else launched.
func TestTaskEndedSignalsTheUser(t *testing.T) {
	c, _ := attentionCore(t, at(t, "2026-11-04", "23:30"))
	asked, other := workNode(t, c, ""), workNode(t, c, "")
	ta, err := c.runTask(t.Context(), runRequest{Title: "Étudier", Prompt: "Étudie.", inNode: asked})
	if err != nil {
		t.Fatal(err)
	}
	to, err := c.runTask(t.Context(), runRequest{Title: "Une étape", Prompt: "Fais.", inNode: other})
	if err != nil {
		t.Fatal(err)
	}
	c.store.db.Exec(`INSERT INTO task_launches (task, msg) VALUES (?, 12)`, ta.ID)
	c.signalTaskEnded(ta.ID, stateIdle)
	c.signalTaskEnded(to.ID, stateIdle)
	if it := attentionOf(c, "task:"+ta.ID); it == nil || it.Node != asked || it.Weight != weightProposal || !strings.Contains(it.Why, "Étudier") {
		t.Fatalf("asked task %+v", it)
	}
	if attentionOf(c, "task:"+to.ID) != nil {
		t.Fatal("the user heard of a task they did not ask for")
	}
	c.signalTaskEnded(ta.ID, stateFailed)
	if it := attentionOf(c, "task:"+ta.ID); it.Weight != weightBlocksATask {
		t.Fatalf("failed %+v", it)
	}
}

// What has no node is sent or not, and never waits in the queue; a
// permission no longer pending, and a question the user wrote after,
// leave it.
func TestAttentionLeavesTheQueue(t *testing.T) {
	c, _ := attentionCore(t, at(t, "2026-11-04", "10:00"))
	if _, err := c.signal(signalIn{Ref: "msg:1", Weight: 4, Why: "une question", home: true}); err != nil {
		t.Fatal(err)
	}
	if len(c.attentionOpen()) != 0 {
		t.Fatalf("an item on no node waits: %+v", c.attentionOpen())
	}
	id := workNode(t, c, "")
	c.signal(signalIn{Node: id, Ref: "perm:t-1:p-1", Weight: 4, Why: "une permission"})
	seq, _ := c.store.addMessage(roleBrain, "On publie ?", true)
	c.signal(signalIn{Node: id, Ref: fmt.Sprintf("msg:%d", seq), Weight: 4, Why: "On publie ?"})
	c.attentionAnswered(nil)
	if attentionOf(c, "perm:t-1:p-1") != nil {
		t.Error("an answered permission still lights its node")
	}
	if attentionOf(c, fmt.Sprintf("msg:%d", seq)) == nil {
		t.Fatal("a question gone before the user answered")
	}
	c.store.addMessage(roleUser, "Oui", false)
	c.attentionAnswered(nil)
	if attentionOf(c, fmt.Sprintf("msg:%d", seq)) != nil {
		t.Error("a question answered still lights its node")
	}
}

// What is pushed says it in the device's language.
func TestPushWordsInBothLanguages(t *testing.T) {
	w := inBothLangs("push.task.done", "Étudier")
	if w["fr"] != "Tâche finie : Étudier" || w["en"] != "Task done: Étudier" {
		t.Fatalf("%v", w)
	}
	setAssistantName("Iris")
	t.Cleanup(func() { setAssistantName("") })
	if w := waitsWords("On publie ?"); w["fr"] != "Iris attend ta réponse : On publie ?" || w["en"] != "Iris is waiting for your answer: On publie ?" {
		t.Fatalf("%v", w)
	}
}

// A card enters the queue with a weight by its kind: one a task or a
// node waits on, 4; what the user asked to be done, 3; a reminder, 2;
// the small things, 1.
func TestAttentionWeightByKind(t *testing.T) {
	for kind, want := range map[string]int{cardTaskStart: 4, cardAccess: 4, cardSkill: 3, cardMonitor: 3, cardCalls: 3, cardArchive: 3,
		cardIntention: 2, cardRule: 1, cardSetting: 1} {
		if got := cardWeight(kind); got != want {
			t.Errorf("%s: weight %d, want %d", kind, got, want)
		}
	}
}

func TestParseRef(t *testing.T) {
	for _, tc := range []struct{ in, kind, id string }{
		{"node:k3x9m2p7qa", refNode, "k3x9m2p7qa"},
		{"card:12", refCard, "12"},
		{"task:t-abc", refTask, "t-abc"},
		{"project:portfolio", "project", "portfolio"},
		{"pr:example/site#12", "pr", "example/site#12"},
		{"alert:7", "alert", "7"},
		{" task:t-1 ", refTask, "t-1"},
	} {
		r, err := parseRef(tc.in)
		if err != nil || r.Kind != tc.kind || r.ID != tc.id || r.String() != tc.kind+":"+tc.id {
			t.Errorf("%q: %+v %v", tc.in, r, err)
		}
	}
	for _, bad := range []string{"", "mail", "mail:", "mail:INBOX/42", "event:ev-1@example.org", "note:1", "agenda:2026-11-12", "agenda:12/11/2026",
		"node:X Y", "node:", "card:-1", "surface:agenda", "task:" + strings.Repeat("x", 1001)} {
		var e errBadRef
		if _, err := parseRef(bad); !errors.As(err, &e) {
			t.Errorf("%q parsed: %v", bad, err)
		}
	}
}

// A queue made before it lit nodes: what it held was delivered, and stays
// seen; its node is read from its ref or its about. The store opens it: the
// schema must not reach a column the fix has yet to add.
func TestAttentionToNodes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`CREATE TABLE attention (ref TEXT PRIMARY KEY, weight INTEGER NOT NULL, why TEXT NOT NULL DEFAULT '', say TEXT NOT NULL DEFAULT '',
		source TEXT NOT NULL DEFAULT '', time INTEGER NOT NULL, tainted INTEGER NOT NULL DEFAULT 0, delivered INTEGER NOT NULL DEFAULT 0,
		due INTEGER NOT NULL DEFAULT 0, about TEXT NOT NULL DEFAULT '');
		INSERT INTO attention (ref, weight, time, delivered, about) VALUES ('node:abc', 3, 100, 120, 'topic:x'), ('notification:4', 2, 200, 0, 'node:def'), ('card:9', 4, 300, 0, '')`); err != nil {
		t.Fatal(err)
	}
	old.Close()
	st, err := openStore(path)
	if err != nil {
		t.Fatal("open an old queue:", err)
	}
	defer st.db.Close()
	db := st.db
	has, _ := columns(db, "attention")
	if has["delivered"] || has["due"] || !has["node"] || !has["seen"] || !has["pushed"] {
		t.Fatalf("columns %v", has)
	}
	rows, _ := db.Query(`SELECT ref, node, seen FROM attention ORDER BY ref`)
	defer rows.Close()
	want := map[string]string{"card:9": "", "node:abc": "abc", "notification:4": "def"}
	for rows.Next() {
		var ref, node string
		var seen int64
		rows.Scan(&ref, &node, &seen)
		if want[ref] != node || seen == 0 {
			t.Errorf("%s: node %q seen %d", ref, node, seen)
		}
	}
	var index int
	db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'attention_node'`).Scan(&index)
	if index != 1 {
		t.Error("no index on the node")
	}
	if err := attentionToNodes(db); err != nil {
		t.Fatal("not idempotent:", err)
	}
}

// Nothing reaches the user but through the queue: the router's tell is
// called by the queue's sending alone (and the settings' test of a device).
func TestOnlyTheQueueTells(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	call := regexp.MustCompile(`\.tell\(`)
	allowed := map[string]bool{"notify.go": true, "web_push.go": true, "route_send.go": true}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if call.Match(raw) && !allowed[f] {
			t.Errorf("%s tells the user outside the attention queue", f)
		}
	}
	raw, _ := os.ReadFile("web_push.go")
	if n := strings.Count(string(raw), ".tell("); n != 1 || !strings.Contains(string(raw), "OnlyFor: id, Anyway: true") {
		t.Errorf("web_push.go tells %d time(s): only the test of a device may", n)
	}
	raw, _ = os.ReadFile("notify.go")
	if n := strings.Count(string(raw), ".tell("); n != 1 {
		t.Errorf("notify.go tells %d times: only sendNote may", n)
	}
}

func mustSum(t *testing.T, c *core, id string) nodestore.Summary {
	t.Helper()
	sum, err := c.nodes.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

// sendTest signals a node at a weight, as the brain would, and returns
// what the queue did: what tests of the router, the channels and the
// feedback read. A core without a graph takes any node.
// sendTest signals on a node, or with none as eriphe-core's own (a core
// without a graph).
func sendTest(t *testing.T, c *core, node, why string, weight int) signalOut {
	t.Helper()
	ref := "alert:test"
	if node != "" {
		ref = nodeRef(node)
	}
	out, err := c.signal(signalIn{Node: node, Ref: ref, Weight: weight, Why: why, Source: notifyFromBrain, home: node == ""})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
