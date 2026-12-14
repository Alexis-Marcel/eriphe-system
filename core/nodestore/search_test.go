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

// The node whose title is the words asked comes first, whatever others
// hold them more often; case, accents and spaces aside.
func TestFindExactTitleFirst(t *testing.T) {
	e := newEnv(t)
	s, _ := e.open(t)
	defer s.Close()
	plan := mustCreate(t, s, New{Title: "Plan", Body: "Rien encore."})
	mustCreate(t, s, New{Title: "Plan du voyage", Description: "Le plan, jour par jour.", Body: "## Plan A\nUn plan.\n\n## Plan B\nUn autre plan, plan de secours.\n"})
	day := mustCreate(t, s, New{Title: "Ma journée", Body: "Vide."})
	mustCreate(t, s, New{Title: "Une journée type", Description: "La journée.", Body: "## Journée\nMa journée, ta journée.\n"})
	for q, want := range map[string]string{"plan": plan.Node.Meta.ID, " MA  journee": day.Node.Meta.ID} {
		if got, err := s.Find(q, false, 0); err != nil || len(got) != 2 || got[0].ID != want {
			t.Errorf("find %q: %+v, %v", q, got, err)
		}
	}
}

// Small words say nothing of what is looked for, unless there is no other.
func TestFindSmallWords(t *testing.T) {
	for q, want := range map[string]string{
		"qui répare les vélos":      `"répare"* OR "vélos"*`,
		"how are the bikes stored?": `"bikes"* OR "stored"*`,
		"IA":                        `"ia"`,
		"qui est":                   `"qui" OR "est"`,
		"le son":                    `"le" OR "son"`,
		"":                          "",
	} {
		if got := ftsQuery(q); got != want {
			t.Errorf("%q: %s, want %s", q, got, want)
		}
	}
}

// Under a node: only those below it, however deep, never itself.
func TestFindUnder(t *testing.T) {
	e := newEnv(t)
	s, _ := e.open(t)
	defer s.Close()
	house := mustCreate(t, s, New{Title: "Maison peinture"}).Node.Meta.ID
	works := mustCreate(t, s, New{Title: "Travaux", Parent: house}).Node.Meta.ID
	deep := mustCreate(t, s, New{Title: "Peinture du salon", Parent: works}).Node.Meta.ID
	mustCreate(t, s, New{Title: "Peinture à l'huile"})
	if got, err := s.Select(Query{Words: "peinture", Under: house}); err != nil || len(got) != 1 || got[0].ID != deep {
		t.Errorf("under: %+v, %v", got, err)
	}
	if got, err := s.Select(Query{Under: house}); err != nil || len(got) != 2 {
		t.Errorf("under, no words: %+v, %v", got, err)
	}
}

// Questions asked without knowing the titles, on a graph of a made-up
// shop: the node that answers is among the first five. When words no
// longer do it, this is where it shows.
func TestFindAnswersQuestions(t *testing.T) {
	e := newEnv(t)
	s, _ := e.open(t)
	defer s.Close()
	for _, n := range []New{
		{Title: "Boutique", Description: "Le domaine de la boutique de vélos : produit, équipe, code, infra.", Body: "- [[Code]]\n- [[Infra]]\n- [[Équipe]]\n"},
		{Title: "Code", Description: "Les dépôts et leurs conventions, les erreurs.", Body: "## Conventions\nUne branche par sujet.\n\n## Erreurs\nElles arrivent dans Sentry.\n"},
		{Title: "Infra", Description: "Où et comment tourne la boutique.", Body: "Trois serveurs, un cluster Kubernetes."},
		{Title: "Livraison", Description: "De la branche à la prod : images, promotion, retour arrière.", Body: "## Déploiement\nLa mise en prod passe par une PR de promotion.\n\n## Secrets\nDans un gestionnaire de secrets.\n"},
		{Title: "Observabilité", Description: "Logs, métriques, alertes et sondes.", Body: "## Logs\nLoki garde les logs de chaque service 30 jours.\n\n## Alertes\nUne sonde en panne alerte.\n"},
		{Title: "Accès", Description: "Qui entre où : SSH, kubectl, consoles.", Body: "## kubectl\nLe cluster Kubernetes s'ouvre avec le compte de l'entreprise.\n\n## SSH\nUne clé par personne.\n"},
		{Title: "Entrée réseau", Description: "DNS, répartiteur de charge, certificats.", Body: "## Certificats\nRenouvelés par DNS ; un certificat HTTPS expiré se voit aux sondes.\n"},
		{Title: "Base de données", Description: "Postgres, ses sauvegardes et ses comptes.", Body: "## Sauvegardes\nChaque nuit.\n\n## Comptes\nUn mot de passe par service.\n"},
		{Title: "Paiements", Description: "Le service d'encaissement : cartes, remboursements, factures.", Body: "Un remboursement part sous 5 jours."},
		{Title: "Notifications", Description: "E-mails et push sur le téléphone.", Body: "Les modèles sont dans le dépôt."},
		{Title: "Application mobile", Description: "L'app des clients, iOS et Android.", Body: "Publiée sur les deux stores."},
		{Title: "Équipe", Description: "Les personnes et leurs rôles.", Body: "## Fondateurs\nSam et Lina.\n\n## Développeurs\nNoa.\n"},
		{Title: "Marché", Description: "Les clients, la concurrence, les prix.", Body: "Une centaine de clients."},
		{Title: "Panne du 3", Description: "Coupure brève des sondes.", Body: "Le site est tombé 4 minutes, cause : le répartiteur. Pour qui, pour quoi : les clients, les sondes, les pages.\n"},
		{Title: "Panne du 9", Description: "Coupure brève des paiements.", Body: "Les paiements sont tombés 2 minutes. Qui a été touché, comment, pour combien : les clients du soir.\n"},
		{Title: "Ma cuisine", Description: "Les recettes et les courses.", Body: "Comment faire une tarte pour les invités qui sont là."},
	} {
		mustCreate(t, s, n)
	}
	for q, want := range map[string]string{
		"comment faire un déploiement en prod":          "Livraison",
		"où sont les logs d'un service":                 "Observabilité",
		"comment accéder au cluster kubernetes":         "Accès",
		"mot de passe de la base postgres":              "Base de données",
		"rembourser une carte":                          "Paiements",
		"certificat https expiré":                       "Entrée réseau",
		"qui sont les fondateurs":                       "Équipe",
		"push sur le téléphone":                         "Notifications",
		"publier l'app sur les stores":                  "Application mobile",
		"combien de clients avons-nous":                 "Marché",
		"où arrivent les erreurs sentry":                "Code",
		"which alerts fire when the site is down sonde": "Observabilité",
	} {
		got, err := s.Find(q, false, 5)
		if err != nil || !slices.ContainsFunc(got, func(f Found) bool { return f.Title == want }) {
			var titles []string
			for _, f := range got {
				titles = append(titles, f.Title)
			}
			t.Errorf("%q gives %q, not %q (%v)", q, titles, want, err)
		}
	}
}
