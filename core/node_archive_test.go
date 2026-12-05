package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// Eriphe archives nodes on the user's yes alone (#878): node_archive
// proposes one card for a whole tidy-up, which lists what goes, and its
// yes archives it, the brain recorded as who archived.

// archiveCore is a core with a graph: a node with one below it, and
// another node.
func archiveCore(t *testing.T) (c *core, top, child, other string) {
	t.Helper()
	c = graphCore(t)
	top = mustNode(t, c, nodestore.New{Title: "Vieux projet"})
	child = mustNode(t, c, nodestore.New{Title: "Ses notes", Parent: top})
	other = mustNode(t, c, nodestore.New{Title: "Doublon des courses"})
	return c, top, child, other
}

// proposeArchive is node_archive as the brain calls it: its card's ref.
func proposeArchive(t *testing.T, c *core, ids ...string) string {
	t.Helper()
	var list []any
	for _, id := range ids {
		list = append(list, id)
	}
	out := mustBrainNodes(t, c, "node_archive", map[string]any{"ids": list, "why": "Rangement du graphe."})
	ref, _ := out["card"].(string)
	if ref == "" {
		t.Fatalf("no card: %v", out)
	}
	return ref
}

func archivedNow(t *testing.T, c *core, id string) bool {
	t.Helper()
	sum, err := c.nodes.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return !sum.Archived.IsZero()
}

// The brain's call archives nothing: one card lists each node named (one
// under another named goes with it), how many go below, and says
// « Archiver ». Its yes archives them all, the brain as who archived; the
// archives say so; the card is approved, while another card waiting on
// an archived node goes with it.
func TestBrainArchivesOnTheUsersYes(t *testing.T) {
	c, top, child, other := archiveCore(t)
	waiting := proposalRef(cardRule, proposedRule(t, c, "banque", "").ID)
	c.cardRaisedFor(nodeRef(top), waiting)

	ref := proposeArchive(t, c, top, child, other)
	for _, id := range []string{top, child, other} {
		if archivedNow(t, c, id) {
			t.Fatalf("%s archived before the yes", id)
		}
	}
	kind, id, _ := parseProposalRef(ref)
	p := c.proposalOf(kind, id)
	if !p.Pending || p.Text("fr") != "Archiver ces 3 nœuds" || p.VerbIn("fr") != "Archiver" || p.Why != "Rangement du graphe." {
		t.Fatalf("the card: pending %v, %q, %q, why %q", p.Pending, p.Text("fr"), p.VerbIn("fr"), p.Why)
	}
	if got := strings.Join(p.SummaryIn("fr"), " | "); got != "Vieux projet · avec celui en dessous | Doublon des courses" {
		t.Errorf("its lines: %q", got)
	}

	x := cardOfRef(t, c, ref)
	if _, err := c.decideCard(context.Background(), x.ID, true, "web"); err != nil {
		t.Fatal(err)
	}
	c.yeses.Wait()
	for _, id := range []string{top, child, other} {
		if !archivedNow(t, c, id) {
			t.Errorf("%s not archived on the yes", id)
		}
	}
	if x := cardOfRef(t, c, ref); x.State != cardApproved {
		t.Errorf("the archive's card: %s", x.State)
	}
	if x := cardOfRef(t, c, waiting); x.State != cardGone || x.By != cardByArchive {
		t.Errorf("the card waiting on the archived node: %s by %q", x.State, x.By)
	}
	xs, err := c.nodes.Archives(0)
	if err != nil || len(xs) != 2 {
		t.Fatalf("archives %+v %v", xs, err)
	}
	for _, a := range xs {
		if a.By != byBrain {
			t.Errorf("%s archived by %q", a.Title, a.By)
		}
	}
}

// A no archives nothing; a card answered cannot be answered again.
func TestBrainArchiveNo(t *testing.T) {
	c, top, _, _ := archiveCore(t)
	ref := proposeArchive(t, c, top)
	x := cardOfRef(t, c, ref)
	if _, err := c.decideCard(context.Background(), x.ID, false, "web"); err != nil {
		t.Fatal(err)
	}
	c.yeses.Wait()
	if archivedNow(t, c, top) {
		t.Error("archived on a no")
	}
	if _, err := c.decideCard(context.Background(), x.ID, true, "web"); err == nil {
		t.Error("a card said no to was answered yes")
	}
	c.yeses.Wait()
	if archivedNow(t, c, top) {
		t.Error("archived after its no")
	}
}

// A node that came below one of the card's since it was raised is not
// archived unseen: nothing is, and the brain is told to propose again. A
// node the user archived meanwhile stays as it is.
func TestBrainArchiveNothingUnseen(t *testing.T) {
	c, top, _, other := archiveCore(t)
	ref := proposeArchive(t, c, top, other)
	late := mustNode(t, c, nodestore.New{Title: "Arrivé après", Parent: top})
	if err := c.archiveNode(context.Background(), other, byUser); err != nil {
		t.Fatal(err)
	}
	if _, err := c.decideCard(context.Background(), cardOfRef(t, c, ref).ID, true, "web"); err != nil {
		t.Fatal(err)
	}
	c.yeses.Wait()
	if archivedNow(t, c, top) || archivedNow(t, c, late) {
		t.Error("archived a node the card did not list")
	}
	_, id, _ := parseProposalRef(ref)
	if told := c.archiveTold(id, true); !strings.Contains(told.Text, "rien n'est archivé") || !strings.Contains(told.Text, "propose à nouveau") {
		t.Errorf("the brain is told %q", told.Text)
	}
	xs, _ := c.nodes.Archives(0)
	if len(xs) != 1 || xs[0].ID != other || xs[0].By != byUser {
		t.Errorf("archives %+v", xs)
	}
}

// What node_archive refuses: no why, a node not there, one archived
// already; and the brain never archives by itself (archiveNode takes the
// user alone).
func TestBrainArchiveRefuses(t *testing.T) {
	c, top, _, other := archiveCore(t)
	if _, msg := brainNodes(t, c, "node_archive", map[string]any{"ids": []any{top}}); msg == "" {
		t.Error("no why")
	}
	if _, msg := brainNodes(t, c, "node_archive", map[string]any{"ids": []any{"nothere"}, "why": "x"}); msg == "" {
		t.Error("a node not there")
	}
	if _, msg := brainNodes(t, c, "node_archive", map[string]any{"ids": []any{}, "why": "x"}); msg == "" {
		t.Error("no node")
	}
	if err := c.archiveNode(context.Background(), other, byUser); err != nil {
		t.Fatal(err)
	}
	if _, msg := brainNodes(t, c, "node_archive", map[string]any{"ids": []any{other}, "why": "x"}); msg == "" {
		t.Error("a node archived already")
	}
	if err := c.archiveNode(context.Background(), top, byBrain); err == nil || archivedNow(t, c, top) {
		t.Error("the brain archived a node without the user's yes")
	}
}

// Said in the bar of the node it archives, with work going on there: the
// card is that node's, its lines say the work that stops (a task over
// counts for nothing), and the yes archives it without a hang, the card
// approved, not withdrawn with its node; the brain is told once, the task
// stopped.
func TestBrainArchivesItsOwnNode(t *testing.T) {
	c, top, child, other := archiveCore(t)
	running := workIn(t, c, child, stateRunning)
	workIn(t, c, other, stateStopped)
	c.turnNode(top)
	ref := proposeArchive(t, c, top, other)
	if nodes := c.cardNodes(ref); len(nodes) != 1 || nodes[0] != top {
		t.Fatalf("the card's nodes: %v", nodes)
	}
	kind, id, _ := parseProposalRef(ref)
	lines := c.proposalOf(kind, id).SummaryIn("fr")
	if len(lines) != 3 || lines[2] != "Un travaille encore : son travail s'arrête" {
		t.Errorf("its lines: %q", lines)
	}
	before := c.store.lastMessageSeq()
	done := make(chan error, 1)
	go func() {
		_, err := c.decideCard(context.Background(), cardOfRef(t, c, ref).ID, true, "web")
		c.yeses.Wait()
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the yes hangs")
	}
	for _, id := range []string{top, child, other} {
		if !archivedNow(t, c, id) {
			t.Errorf("%s not archived", id)
		}
	}
	if x := cardOfRef(t, c, ref); x.State != cardApproved || x.By != "web" {
		t.Errorf("its card: %s by %q", x.State, x.By)
	}
	if told := toldSince(t, c, before); len(told) != 1 || !strings.Contains(told[0].Text, "les nœuds sont archivés") {
		t.Errorf("the brain was told %+v", told)
	}
	if c.store.get("brain_stopped:"+running) == "" {
		t.Errorf("task %s not stopped", running)
	}
}
