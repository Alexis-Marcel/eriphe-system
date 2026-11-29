package nodestore

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/passage"
)

const threeSections = "## Section 1\nLe début du voyage.\n\n## Section 2\nUne girafe au loin.\n\n## Section 3\nLe retour.\n"

// A word of a section is found at that section's anchor, with an excerpt
// that holds it.
func TestFindGivesThePassage(t *testing.T) {
	e := newEnv(t)
	s, _ := e.open(t)
	defer s.Close()
	a := mustCreate(t, s, New{Title: "Voyage", Description: "Le récit du voyage", Body: threeSections})
	got, err := s.Find("girafe", false, 0)
	if err != nil || len(got) != 1 || got[0].ID != a.Node.Meta.ID {
		t.Fatalf("find = %+v, %v", got, err)
	}
	f := got[0]
	if f.Rank <= 0 || len(f.Passages) != 1 {
		t.Fatalf("found = %+v", f)
	}
	p := f.Passages[0]
	if p.Anchor != "#Section 2" || p.Label != "Section 2" || !p.Heading || !strings.Contains(p.Snippet, "**girafe**") || strings.Contains(p.Snippet, "retour") {
		t.Errorf("passage = %+v", p)
	}
	// Its title and goal are found at the node: no passage holds them.
	if got, _ := s.Find("récit", false, 0); len(got) != 1 || len(got[0].Passages) != 0 || got[0].Rank <= 0 {
		t.Errorf("by its description: %+v", got)
	}
	// Its tags too.
	setProps(t, s, a.Node.Meta.ID, map[string]any{"tags": []any{"voyage/afrique"}})
	if got, _ := s.Find("afrique", false, 0); len(got) != 1 {
		t.Errorf("by its tag: %+v", got)
	}
}

// One node whose every section holds the words gives its best three, and
// the others are still found.
func TestFindGroupsByNode(t *testing.T) {
	e := newEnv(t)
	s, _ := e.open(t)
	defer s.Close()
	var b strings.Builder
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&b, "## Jour %d\nUn baobab, encore.\n\n", i)
	}
	mustCreate(t, s, New{Title: "Carnet", Body: b.String()})
	other := mustCreate(t, s, New{Title: "Arbres", Body: "## Afrique\nLe baobab et le karité.\n"})
	got, err := s.Find("baobab", false, 0)
	if err != nil || len(got) != 2 {
		t.Fatalf("find = %+v, %v", got, err)
	}
	for _, f := range got {
		if len(f.Passages) > passagesShown || len(f.Passages) == 0 {
			t.Errorf("%s gives %d passages", f.ID, len(f.Passages))
		}
		if f.ID == other.Node.Meta.ID && f.Passages[0].Anchor != "#Afrique" {
			t.Errorf("other = %+v", f.Passages)
		}
	}
	// Words in its title and in a passage put a node first.
	if got, _ := s.Find("arbres baobab", false, 0); len(got) != 2 || got[0].ID != other.Node.Meta.ID {
		t.Errorf("title and passage first: %+v", got)
	}
}

// A file's passages, as an extractor gives them (a PDF's pages), are
// found at their page: #page=7, and read there alone.
func TestFindAFilesPage(t *testing.T) {
	e := newEnv(t)
	s, _ := e.open(t)
	defer s.Close()
	a := mustCreate(t, s, New{Title: "Contrat", Body: "Le contrat signé."})
	var pages []passage.Passage
	for i := 1; i <= 10; i++ {
		text := fmt.Sprintf("Article %d, rien de notable.\n", i)
		if i == 7 {
			text = "Article 7 : la clause de résiliation.\n"
		}
		pages = append(pages, passage.Passage{Anchor: passage.PageAnchor(i), Label: fmt.Sprintf("page %d", i), Text: text})
	}
	all := append(s.passagesOf(a.Node), pages...)
	tx, err := begin(s.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := indexPassages(tx, a.Node.Meta.ID, all); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got, err := s.Find("résiliation", false, 0)
	if err != nil || len(got) != 1 || len(got[0].Passages) != 1 {
		t.Fatalf("find = %+v, %v", got, err)
	}
	if p := got[0].Passages[0]; p.Anchor != "#page=7" || p.Heading || !strings.Contains(p.Snippet, "**résiliation**") {
		t.Errorf("page = %+v", p)
	}
	text, anchor, _, ok := passage.At(all, "#page=7")
	if !ok || anchor != "#page=7" || text != pages[6].Text {
		t.Errorf("read at #page=7 = %q", text)
	}
}

// Words, filters and a sort together: the nodes that hold the words and
// pass, each with its passages.
func TestSelectWordsAndFilters(t *testing.T) {
	e := newEnv(t)
	s, _ := e.open(t)
	defer s.Close()
	a := mustCreate(t, s, New{Title: "Tarte", Body: "## Pâte\nBeurre et farine.\n"})
	b := mustCreate(t, s, New{Title: "Gâteau", Body: "## Base\nBeurre, sucre.\n"})
	mustCreate(t, s, New{Title: "Huile", Body: "Pas de beurre ici."})
	for id, temps := range map[string]float64{a.Node.Meta.ID: 40, b.Node.Meta.ID: 20} {
		setProps(t, s, id, map[string]any{"temps": temps})
	}
	got, err := s.Select(Query{Words: "beurre", Where: []Cond{{Key: "temps", Op: "exists"}}, Sort: "temps"})
	if err != nil || ids(got) != b.Node.Meta.ID+" "+a.Node.Meta.ID {
		t.Fatalf("select = %s, %v", ids(got), err)
	}
	if got[0].Passages[0].Anchor != "#Base" || got[1].Passages[0].Anchor != "#Pâte" {
		t.Errorf("passages = %+v / %+v", got[0].Passages, got[1].Passages)
	}
}

// An external node's content may be someone else's words: the find says
// so (ContentExternal), and code withholds it.
func TestFindMarksExternalContent(t *testing.T) {
	e := newEnv(t)
	s, _ := e.open(t)
	defer s.Close()
	mustCreate(t, s, New{Title: "Mail reçu", Body: "## Objet\nUne facture impayée.\n", External: true})
	mustCreate(t, s, New{Title: "Note", Body: "## Rappel\nPayer la facture.\n"})
	got, _ := s.Find("facture", false, 0)
	if len(got) != 2 {
		t.Fatalf("find = %+v", got)
	}
	for _, f := range got {
		if f.ContentExternal != (f.Title == "Mail reçu") {
			t.Errorf("%s: content external %v", f.Title, f.ContentExternal)
		}
	}
}

// An index made again from the files finds the same, at the same places.
func TestFindAfterRebuild(t *testing.T) {
	e := newEnv(t)
	s, _ := e.open(t)
	mustCreate(t, s, New{Title: "Voyage", Body: threeSections})
	mustCreate(t, s, New{Title: "Girafes", Description: "Tout sur les girafes", Body: "## Taille\nCinq mètres.\n"})
	before, err := s.Find("girafe", false, 0)
	if err != nil || len(before) != 2 {
		t.Fatalf("find = %+v, %v", before, err)
	}
	s.Close()
	for _, f := range []string{e.index, e.index + "-wal", e.index + "-shm"} {
		os.Remove(f)
	}
	s, _ = e.open(t)
	defer s.Close()
	after, err := s.Find("girafe", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("after = %+v", after)
	}
	for i := range before {
		if before[i].ID != after[i].ID || before[i].Rank != after[i].Rank || !reflect.DeepEqual(before[i].Passages, after[i].Passages) {
			t.Errorf("%d: %+v, was %+v", i, after[i], before[i])
		}
	}
}

// A link to a passage, [[Title#Heading]], links the node of that title; a
// title that holds a # is linked by its whole name first.
func TestAnchoredLinks(t *testing.T) {
	e := newEnv(t)
	s, _ := e.open(t)
	defer s.Close()
	plan := mustCreate(t, s, New{Title: "Plan", Body: "## Budget\nMille.\n"})
	issue := mustCreate(t, s, New{Title: "Issue #12", Body: "Un bug."})
	mustCreate(t, s, New{Title: "Issue", Body: "Les issues."})
	n := mustCreate(t, s, New{Title: "Notes", Body: "Voir [[Plan#Budget]], [[Plan#page=2]] et [[Issue #12]]."})
	sum, err := s.Get(n.Node.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{plan.Node.Meta.ID, issue.Node.Meta.ID}; !slices.Equal(slices.Sorted(slices.Values(sum.Links)), slices.Sorted(slices.Values(want))) {
		t.Errorf("links = %v", sum.Links)
	}
	found, err := s.Resolve(n.Node.Meta.ID, []string{"Plan#Budget", "Issue #12", "Plan#Nope", "Ailleurs#Budget"})
	if err != nil {
		t.Fatal(err)
	}
	if found["Plan#Budget"].ID != plan.Node.Meta.ID || found["Plan#Nope"].ID != plan.Node.Meta.ID || found["Issue #12"].ID != issue.Node.Meta.ID {
		t.Errorf("resolved = %+v", found)
	}
	if _, ok := found["Ailleurs#Budget"]; ok {
		t.Error("a title no node has resolves to nothing")
	}
	// Waiting, then resolved once its node is there.
	w := mustCreate(t, s, New{Title: "Après", Body: "Voir [[Devis#Total]]."})
	devis := mustCreate(t, s, New{Title: "Devis", Body: "## Total\n"})
	if sum, _ := s.Get(w.Node.Meta.ID); strings.Join(sum.Links, " ") != devis.Node.Meta.ID {
		t.Errorf("waiting link not resolved: %v", sum.Links)
	}
}
