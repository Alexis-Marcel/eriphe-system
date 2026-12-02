package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// actPage is a page of mails with an action on its first heading: m1
// and m2 under it, m3 ticked, m4 under the next heading, m5 in a
// paragraph, a1 another server's item.
const actPage = `## À jeter
[Jeter ces mails](do:monitor/discard)

- [Facture de Sam][m1] : payée
- [Pub Maison Lune][m2] : publicité
- [x] [Lettre][m3]
- [Rendez-vous][a1]

Un [paragraphe][m5].

## À garder
- [Autre][m4]

[m1]: monitor:m1
[m2]: monitor:m2
[m3]: monitor:m3
[m4]: monitor:m4
[m5]: monitor:m5
[a1]: agenda:m1
`

// actLine names the do: line of actPage.
var actLine = nodefile.LineRef{Line: 2, Text: "[Jeter ces mails](do:monitor/discard)"}

// actCore is refsCore with a node whose page is body, written by author.
func actCore(t *testing.T, body, author string) (*core, *fakeMonitor, string) {
	t.Helper()
	c, fm, _ := refsCore(t)
	id := mustNode(t, c, nodestore.New{Title: "Tri", Body: body, Author: author})
	return c, fm, id
}

func actItemIDs(a pageAct) []string {
	var out []string
	for _, it := range a.Items {
		out = append(out, it.ID)
	}
	return out
}

func discarded(fm *fakeMonitor) []string {
	fm.mu.Lock()
	defer fm.mu.Unlock()
	return slices.Clone(fm.discarded)
}

// A do: acts on the references of its heading to its tool's server's
// items, the ticked ones left out, as their server reads them; its words
// are code's, never the link's.
func TestActComposedFromItsHeading(t *testing.T) {
	c, _, node := actCore(t, actPage, byBrain)
	a, err := c.composeAct(context.Background(), node, actLine, 0, true, "fr")
	if err != nil {
		t.Fatal(err)
	}
	if a.Refused != "" || !slices.Equal(actItemIDs(a), []string{"m1", "m2"}) {
		t.Fatalf("act %+v", a)
	}
	if a.Items[0].Row != 4 || a.Items[1].Row != 5 || a.Items[0].Title != "Facture de novembre" || a.Items[0].Misleading {
		t.Errorf("m1 %+v", a.Items[0])
	}
	if !a.Items[1].Misleading || a.Items[1].Title != "Les clés pour samedi" {
		t.Errorf("m2 %+v: Sam's mail, its label misleading", a.Items[1])
	}
	if len(a.Acts) != 2 || len(a.Verbs) != 2 {
		t.Fatalf("acts %q verbs %q", a.Acts, a.Verbs)
	}
	for _, s := range slices.Concat(a.Acts, a.Verbs) {
		if strings.Contains(s, "Jeter") || strings.Contains(s, "Pub") || strings.Contains(s, "Facture de Sam") {
			t.Errorf("%q says the page's words", s)
		}
	}
	if !strings.Contains(a.Acts[1], "2") {
		t.Errorf("for 2: %q", a.Acts[1])
	}
}

// Yes runs the items ticked that are still under the heading: one
// removed from the page since, or one added (never shown), does not run;
// the card is a calls card said yes to, on the node; the same items are
// not offered again.
func TestActYesRunsWhatIsStillThere(t *testing.T) {
	c, fm, node := actCore(t, actPage, byBrain)
	drawn, _ := c.composeAct(context.Background(), node, actLine, 0, false, "fr")
	body := strings.Replace(actPage, "- [Pub Maison Lune][m2] : publicité\n", "- [Nouveau][m4]\n", 1)
	if _, err := c.nodes.ChangeLast(node, byBrain, func(n *nodefile.Node) error { return n.AuthorBody(body) }); err != nil {
		t.Fatal(err)
	}
	ref, err := c.actYes(context.Background(), node, actLine, 0, actItemIDs(drawn), "web")
	if err != nil {
		t.Fatal(err)
	}
	c.yeses.Wait()
	if got := discarded(fm); !slices.Equal(got, []string{"m1"}) {
		t.Fatalf("discarded %v, want only m1", got)
	}
	kind, batch, _ := parseProposalRef(ref)
	asks := c.batchAsks(batch)
	if kind != cardCalls || len(asks) != 1 || asks[0].State != startApproved || asks[0].Node != node || asks[0].Labels[0].Title != "Facture de novembre" {
		t.Fatalf("card %s: %+v", ref, asks)
	}
	if xs, _ := c.cardsWhere(`ref = ?`, ref); len(xs) != 1 || xs[0].State != cardApproved {
		t.Errorf("its card %+v", xs)
	}
	if !slices.Contains(c.cardNodes(ref), node) {
		t.Errorf("the card is not the node's: %v", c.cardNodes(ref))
	}
	again, _ := c.composeAct(context.Background(), node, actLine, 0, false, "fr")
	if !slices.Equal(actItemIDs(again), []string{"m4"}) {
		t.Errorf("after the yes, it acts on %v", actItemIDs(again))
	}
	// Its card is its line's, never the foot's.
	if again.Card != ref {
		t.Errorf("its line's card %q, want %q", again.Card, ref)
	}
	pg, _ := (&web{c: c}).nodePageOf(node, 0, "fr")
	if !slices.Contains(pg.Placed, ref) || slices.ContainsFunc(pg.Cards, func(v proposalView) bool { return v.Ref == ref }) {
		t.Errorf("placed %v, at the foot %+v", pg.Placed, pg.Cards)
	}
	if _, err := c.actYes(context.Background(), node, actLine, 0, []string{"m1"}, "web"); !errors.Is(err, errActNone) {
		t.Errorf("m1 again: %v", err)
	}
}

// The items unticked stay: only those chosen run. A tool that takes one
// id runs once per item.
func TestActYesOnTheItemsChosen(t *testing.T) {
	body := strings.Replace(actPage, "do:monitor/discard", "do:monitor/silence", 1)
	c, fm, node := actCore(t, body, byBrain)
	line := nodefile.LineRef{Line: 2, Text: "[Jeter ces mails](do:monitor/silence)"}
	if _, err := c.actYes(context.Background(), node, line, 0, []string{"m2", "m3", "m4"}, "web"); err != nil {
		t.Fatal(err)
	}
	c.yeses.Wait()
	fm.mu.Lock()
	got := slices.Clone(fm.silenced)
	fm.mu.Unlock()
	if !slices.Equal(got, []string{"m2"}) {
		t.Fatalf("silenced %v, want m2 alone (m3 ticked, m4 elsewhere)", got)
	}

	c2, fm2, node2 := actCore(t, body, byBrain)
	if _, err := c2.actYes(context.Background(), node2, line, 0, []string{"m1", "m2"}, "web"); err != nil {
		t.Fatal(err)
	}
	c2.yeses.Wait()
	fm2.mu.Lock()
	got = slices.Clone(fm2.silenced)
	fm2.mu.Unlock()
	slices.Sort(got)
	if !slices.Equal(got, []string{"m1", "m2"}) {
		t.Fatalf("silenced %v: one call each", got)
	}
}

// A do: whose line its author wrote without the tool acts on nothing,
// even after the user ticked a box of the page (a version of the user's).
func TestActRefusedWhenItsAuthorLacksTheTool(t *testing.T) {
	c, fm, node := actCore(t, actPage, "task:t-none")
	if pr := c.pageProblems(mustRead(t, c, node), c.lentTool(nil)); !slices.ContainsFunc(pr, func(p nodefile.Problem) bool { return p.Code == nodefile.ProblemDoTool }) {
		t.Errorf("the write's check %v", pr)
	}
	body, _ := mustRead(t, c, node).Node.Body()
	out, err := nodefile.SetTask(body, nodefile.LineRef{Line: 6, Text: "[Lettre][m3]"}, nodefile.TaskOpen)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.nodes.ChangeLast(node, byUser, func(n *nodefile.Node) error { return n.AuthorBody(out) }); err != nil {
		t.Fatal(err)
	}
	a, _ := c.composeAct(context.Background(), node, actLine, 0, false, "fr")
	if a.Refused != actAuthor || len(a.Items) != 0 || a.Why == "" {
		t.Fatalf("act %+v", a)
	}
	if _, err := c.actYes(context.Background(), node, actLine, 0, []string{"m1"}, "web"); !errors.Is(err, errActRefused) {
		t.Fatalf("yes: %v", err)
	}
	if got := discarded(fm); len(got) != 0 {
		t.Fatalf("ran %v", got)
	}

	// The same line written by the user acts.
	c2, _, node2 := actCore(t, actPage, byUser)
	if a, _ := c2.composeAct(context.Background(), node2, actLine, 0, false, "fr"); a.Refused != "" {
		t.Errorf("the user's do: %+v", a)
	}
}

// Who wrote a do: is who wrote it under its heading: the same line copied
// under another by an author without the tool acts on nothing there; a
// page written again many times since keeps its author.
func TestActAuthorIsTheLinesUnderItsHeading(t *testing.T) {
	c, _, node := actCore(t, actPage, byBrain)
	copied := strings.Replace(actPage, "## À garder\n", "## À garder\n[Jeter ces mails](do:monitor/discard)\n\n", 1)
	if _, err := c.nodes.ChangeLast(node, "task:t-none", func(n *nodefile.Node) error { return n.AuthorBody(copied) }); err != nil {
		t.Fatal(err)
	}
	if a, _ := c.composeAct(context.Background(), node, actLine, 0, false, "fr"); a.Refused != "" {
		t.Errorf("the brain's do: %+v", a)
	}
	copy := nodefile.LineRef{Line: 12, Text: "[Jeter ces mails](do:monitor/discard)"}
	if a, err := c.composeAct(context.Background(), node, copy, 0, false, "fr"); err != nil || a.Refused != actAuthor {
		t.Errorf("the task's copy %+v %v", a, err)
	}
	for i := range 210 {
		body := copied + strings.Repeat("Une ligne.\n", i+1)
		if _, err := c.nodes.ChangeLast(node, "skill:tri", func(n *nodefile.Node) error { return n.AuthorBody(body) }); err != nil {
			t.Fatal(err)
		}
		if i == 100 {
			if a, _ := c.composeAct(context.Background(), node, actLine, 0, false, "fr"); a.Refused != "" { // known through version 100
				t.Fatalf("after 100 versions %+v", a)
			}
		}
	}
	if a, _ := c.composeAct(context.Background(), node, actLine, 0, false, "fr"); a.Refused != "" {
		t.Errorf("after 210 versions %+v", a)
	}
	c.actAuthors.Clear()
	if a, _ := c.composeAct(context.Background(), node, actLine, 0, false, "fr"); a.Refused != "" {
		t.Errorf("after 210 versions, read again %+v", a)
	}
}

// A skill has the tools its last run with a task was lent.
func TestActBySkill(t *testing.T) {
	c, _, node := actCore(t, actPage, "skill:tri")
	if a, _ := c.composeAct(context.Background(), node, actLine, 0, false, "fr"); a.Refused != actAuthor {
		t.Fatalf("a skill never run %+v", a)
	}
	run := func(skill, task, tools string) {
		if task != "" {
			if err := c.store.insertTask(&TaskRow{ID: task, Title: "Skill " + skill, Tools: tools, State: "done"}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := c.store.db.Exec(`INSERT INTO skill_runs (skill, sha, task, state, created) VALUES (?, 'sha1', ?, ?, ?)`, skill, task, skillRunDone, time.Now().Unix()); err != nil {
			t.Fatal(err)
		}
	}
	run("tri", "t-tri", "monitor")
	run("tri", "", "") // refused before its task started
	if a, _ := c.composeAct(context.Background(), node, actLine, 0, false, "fr"); a.Refused != "" {
		t.Errorf("a skill lent monitor %+v", a)
	}
	c2, _, node2 := actCore(t, actPage, "skill:autre")
	c = c2
	run("autre", "t-autre", "agenda")
	if a, _ := c2.composeAct(context.Background(), node2, actLine, 0, false, "fr"); a.Refused != actAuthor {
		t.Errorf("a skill lent agenda only %+v", a)
	}
}

// The access grid applies: a tool it never allows is refused before;
// one whose schema takes more than ids, or a do: out of its place, acts
// on nothing.
func TestActRefusedByGridSchemaOrPlace(t *testing.T) {
	c, fm, node := actCore(t, actPage, byBrain)
	c.pool.sync(setServer(c, "monitor", func(s *Server) { s.Exceptions = map[string]string{"discard": gridNever} }))
	waitStatus(t, c.pool.get("monitor"), statusReady)
	if a, _ := c.composeAct(context.Background(), node, actLine, 0, false, "fr"); a.Refused != actGrid {
		t.Errorf("grid never: %+v", a)
	}
	if _, err := c.actYes(context.Background(), node, actLine, 0, []string{"m1"}, "web"); !errors.Is(err, errActRefused) {
		t.Errorf("yes: %v", err)
	}
	if got := discarded(fm); len(got) != 0 {
		t.Fatalf("ran %v", got)
	}

	for body, want := range map[string]string{
		strings.Replace(actPage, "do:monitor/discard", "do:monitor/move", 1):           actCompose,
		strings.Replace(actPage, "do:monitor/discard", "do:monitor/nope", 1):           actTool,
		strings.Replace(actPage, "## À jeter\n[Jeter", "## À jeter\nVoici. [Jeter", 1): actPlace,
	} {
		c, _, node := actCore(t, body, byBrain)
		_, text, _ := strings.Cut(strings.Split(body, "\n")[1], "Voici. ")
		if text == "" {
			text = strings.Split(body, "\n")[1]
		}
		a, err := c.composeAct(context.Background(), node, nodefile.LineRef{Line: 2, Text: text}, 0, false, "fr")
		if err != nil || a.Refused != want {
			t.Errorf("%s: %+v %v", want, a, err)
		}
	}
}

// The workspace's do: card and its yes, over HTTP.
func TestActOverHTTP(t *testing.T) {
	c, fm, node := actCore(t, actPage, byBrain)
	tw := newTestWebFor(t, c)
	csrf := tw.setup()
	code, out := gesture(t, tw, csrf, "POST", "/api/nodes/"+node+"/do", actIn{Line: 2, Text: actLine.Text})
	if code != http.StatusOK || len(out["items"].([]any)) != 2 || out["tool"] != "monitor/discard" {
		t.Fatalf("do: %d %v", code, out)
	}
	if code, _ := gesture(t, tw, csrf, "POST", "/api/nodes/"+node+"/do", actIn{Line: 4, Text: "[Facture de Sam][m1]"}); code != http.StatusConflict {
		t.Errorf("a line that is no do: %d", code)
	}
	code, out = gesture(t, tw, csrf, "POST", "/api/nodes/"+node+"/do/yes", actIn{Line: 2, Text: actLine.Text, Items: []string{"m2"}})
	if code != http.StatusOK || !strings.HasPrefix(out["card"].(string), cardCalls+":") {
		t.Fatalf("yes: %d %v", code, out)
	}
	c.yeses.Wait()
	if got := discarded(fm); !slices.Equal(got, []string{"m2"}) {
		t.Fatalf("discarded %v", got)
	}
	if code, _ := gesture(t, tw, csrf, "POST", "/api/nodes/"+node+"/do/yes", actIn{Line: 2, Text: actLine.Text, Items: []string{"m4"}}); code != http.StatusConflict {
		t.Errorf("an item of another heading: %d", code)
	}
}

// The schema's argument of ids.
func TestActArg(t *testing.T) {
	obj := func(props map[string]any, req ...any) map[string]any {
		m := map[string]any{"type": "object", "properties": props}
		if len(req) > 0 {
			m["required"] = req
		}
		return m
	}
	str := map[string]any{"type": "string"}
	strs := map[string]any{"type": "array", "items": str}
	to := map[string]any{"to": "archive"}
	for _, tc := range []struct {
		schema map[string]any
		fixed  map[string]any
		arg    string
		list   bool
		bare   bool
		ok     bool
	}{
		{obj(map[string]any{"ids": strs, "account": str}, "ids"), nil, "ids", true, false, true},
		{obj(map[string]any{"ids": strs, "account": str}, "ids", "account"), nil, "ids", true, false, true}, // code names the account
		{obj(map[string]any{"uid": str}, "uid"), nil, "uid", false, false, true},
		{obj(map[string]any{"ids": map[string]any{"type": []any{"null", "array"}, "items": str}}), nil, "ids", true, false, true},
		{obj(map[string]any{"ids": strs, "to": str}, "ids", "to"), nil, "", false, false, false},
		{obj(map[string]any{"ids": strs, "to": str}, "ids", "to"), to, "ids", true, false, true},
		{obj(map[string]any{"version": str}), nil, "", false, true, true},
		{obj(map[string]any{"title": str, "start": str}, "title", "start"), map[string]any{"title": "Les clés", "start": "2026-12-05"}, "", false, true, true},
		{obj(map[string]any{"title": str, "account": str}, "title", "account"), map[string]any{"title": "x"}, "", false, false, false},
		{obj(map[string]any{"ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}}}, "ids"), nil, "", false, false, false},
	} {
		arg, list, bare, ok := actArg(tc.schema, tc.fixed)
		if arg != tc.arg || list != tc.list || bare != tc.bare || ok != tc.ok {
			t.Errorf("%v %v: %q %v %v %v", tc.schema, tc.fixed, arg, list, bare, ok)
		}
	}
}

func mustRead(t *testing.T, c *core, id string) *nodestore.Doc {
	t.Helper()
	d, err := c.nodes.Read(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// sentMoves are the move calls the fake ran: account, then ids, to.
func sentMoves(fm *fakeMonitor) []string {
	fm.mu.Lock()
	defer fm.mu.Unlock()
	var out []string
	for _, s := range fm.sent {
		if s["tool"] == "move" {
			ids, _ := s["ids"].([]string)
			out = append(out, fmt.Sprintf("%v:%s>%v", s["account"], strings.Join(ids, ","), s["to"]))
		}
	}
	slices.Sort(out)
	return out
}

// A do: takes fixed arguments after ?: each checked against its tool's
// input, said in code's words on its card (the tool's words for the value,
// the value as written beside), and passed to each call with the items'
// ids.
func TestActFixedArguments(t *testing.T) {
	body := strings.Replace(actPage, "do:monitor/discard", "do:monitor/move?to=archive", 1)
	c, fm, node := actCore(t, body, byBrain)
	line := nodefile.LineRef{Line: 2, Text: "[Jeter ces mails](do:monitor/move?to=archive)"}
	a, err := c.composeAct(context.Background(), node, line, 0, true, "fr")
	if err != nil || a.Refused != "" || a.Tool != "monitor/move" || !slices.Equal(actItemIDs(a), []string{"m1", "m2"}) {
		t.Fatalf("act %+v %v", a, err)
	}
	if len(a.Args) != 1 || a.Args[0] != (actArgWords{Name: "to", Value: "les archives", Raw: "archive"}) {
		t.Errorf("its arguments %+v", a.Args)
	}
	if !strings.Contains(a.Acts[1], "les archives") || strings.Contains(a.Acts[1], "Jeter") {
		t.Errorf("for 2: %q", a.Acts[1])
	}
	if pr := c.pageProblems(mustRead(t, c, node), c.brainHasTool); pr != nil {
		t.Errorf("the write's check %v", pr)
	}
	if _, err := c.actYes(context.Background(), node, line, 0, []string{"m1", "m2"}, "web"); err != nil {
		t.Fatal(err)
	}
	c.yeses.Wait()
	if got := sentMoves(fm); !slices.Equal(got, []string{":m1,m2>archive"}) {
		t.Fatalf("moves %v", got)
	}

	// An argument the tool does not take so acts on nothing, and the
	// write's check says it.
	for _, target := range []string{
		"monitor/move?to=archive&ids=m4",   // the items' ids
		"monitor/move?to=archive&nope=1",   // not declared
		"monitor/move?to",                  // no value
		"monitor/move?to=archive&to=x",     // twice
		"monitor/move?to=%zz",              // not percent-decoded
		"monitor/move?account=perso&to=1&", // an empty pair
		"monitor/silence?uid=m4",           // the one argument it takes ids by
	} {
		body := strings.Replace(actPage, "do:monitor/discard", "do:"+target, 1)
		c, _, node := actCore(t, body, byBrain)
		line := nodefile.LineRef{Line: 2, Text: "[Jeter ces mails](do:" + target + ")"}
		if a, err := c.composeAct(context.Background(), node, line, 0, false, "fr"); err != nil || a.Refused != actArgs || a.Why == "" || len(a.Items) != 0 {
			t.Errorf("%s: %+v %v", target, a, err)
		}
		pr := c.pageProblems(mustRead(t, c, node), c.brainHasTool)
		if !slices.ContainsFunc(pr, func(p nodefile.Problem) bool { return p.Code == nodefile.ProblemDoArg && p.Line == 2 }) {
			t.Errorf("%s: the write's check %v", target, pr)
		}
		for _, p := range pr {
			if strings.Contains(p.What, "nope") || strings.Contains(p.What, "m4") {
				t.Errorf("%s: the check repeats the page's words: %q", target, p.What)
			}
		}
	}
	// A required argument left unfixed: the check says it too.
	c2, _, node2 := actCore(t, strings.Replace(actPage, "do:monitor/discard", "do:monitor/move", 1), byBrain)
	if pr := c2.pageProblems(mustRead(t, c2, node2), c2.brainHasTool); !slices.ContainsFunc(pr, func(p nodefile.Problem) bool { return p.Code == nodefile.ProblemDoArg }) {
		t.Errorf("move without to: %v", pr)
	}
}

// Values take their schema's type: a number, true or false, one of an
// enum's values; nothing else, nor a list, nor the items' ids.
func TestFixedInput(t *testing.T) {
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"n":     map[string]any{"type": "integer"},
		"x":     map[string]any{"type": "number"},
		"on":    map[string]any{"type": "boolean"},
		"kind":  map[string]any{"type": "string", "enum": []any{"a", "b"}},
		"tags":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"title": map[string]any{"type": []any{"string", "null"}},
		"uid":   map[string]any{"type": "string"},
		"ids":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
	}, "required": []any{"uid"}}
	arg := func(k, v string) []nodefile.DoArg { return []nodefile.DoArg{{Name: k, Value: v}} }
	for _, tc := range []struct {
		args []nodefile.DoArg
		want any
		ok   bool
	}{
		{arg("n", "3"), int64(3), true},
		{arg("n", "3.5"), nil, false},
		{arg("x", "3.5"), 3.5, true},
		{arg("on", "true"), true, true},
		{arg("on", "1"), nil, false},
		{arg("kind", "b"), "b", true},
		{arg("kind", "c"), nil, false},
		{arg("tags", "a"), nil, false},
		{arg("title", "Les clés"), "Les clés", true},
		{arg("uid", "u1"), nil, false}, // the one argument it would take ids by
		{arg("ids", "m1"), nil, false},
		{arg("other", "m1"), nil, false},
	} {
		got, ok := fixedInput(schema, tc.args)
		if ok != tc.ok || ok && got[tc.args[0].Name] != tc.want {
			t.Errorf("%v: %v %v", tc.args, got, ok)
		}
	}
}

// A do: on an item's line acts on that line's items only; the same line
// ticked and unticked by the user keeps its author.
func TestActOnOneItemsLine(t *testing.T) {
	body := strings.Replace(actPage, "- [Pub Maison Lune][m2] : publicité\n", "- [ ] [Pub Maison Lune][m2] : publicité [Jeter](do:monitor/discard)\n", 1)
	c, fm, node := actCore(t, body, byBrain)
	line := nodefile.LineRef{Line: 5, Text: "- [ ] [Pub Maison Lune][m2] : publicité [Jeter](do:monitor/discard)"}
	a, err := c.composeAct(context.Background(), node, line, 0, true, "fr")
	if err != nil || a.Refused != "" || a.Item != 5 || !slices.Equal(actItemIDs(a), []string{"m2"}) || a.Items[0].Row != 5 {
		t.Fatalf("act %+v %v", a, err)
	}
	if pr := c.pageProblems(mustRead(t, c, node), c.brainHasTool); pr != nil {
		t.Errorf("the write's check %v", pr)
	}
	// The heading's do: still acts on its items, this one among them.
	if h, _ := c.composeAct(context.Background(), node, actLine, 0, false, "fr"); !slices.Equal(actItemIDs(h), []string{"m1", "m2"}) {
		t.Errorf("the heading's %+v", h)
	}
	if _, err := c.actYes(context.Background(), node, line, 0, []string{"m1", "m2"}, "web"); err != nil {
		t.Fatal(err)
	}
	c.yeses.Wait()
	if got := discarded(fm); !slices.Equal(got, []string{"m2"}) {
		t.Fatalf("discarded %v, want m2 alone", got)
	}

	// Written by a task without the tool, then ticked and unticked by the
	// user: still the task's line, acting on nothing.
	c2, fm2, node2 := actCore(t, body, "task:t-none")
	for _, state := range []string{nodefile.TaskDone, nodefile.TaskOpen} {
		cur, _ := mustRead(t, c2, node2).Node.Body()
		text := strings.Split(cur, "\n")[4]
		out, err := nodefile.SetTask(cur, nodefile.LineRef{Line: 5, Text: text}, state)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c2.nodes.ChangeLast(node2, byUser, func(n *nodefile.Node) error { return n.AuthorBody(out) }); err != nil {
			t.Fatal(err)
		}
	}
	if a, err := c2.composeAct(context.Background(), node2, line, 0, false, "fr"); err != nil || a.Refused != actAuthor {
		t.Fatalf("after the user's tick: %+v %v", a, err)
	}
	if _, err := c2.actYes(context.Background(), node2, line, 0, []string{"m2"}, "web"); !errors.Is(err, errActRefused) {
		t.Errorf("yes: %v", err)
	}
	if got := discarded(fm2); len(got) != 0 {
		t.Fatalf("ran %v", got)
	}

	// In an item's detail, or in a folded callout, it is out of place.
	for _, b := range []string{
		strings.Replace(actPage, "- [Pub Maison Lune][m2] : publicité\n", "- [Pub Maison Lune][m2] : publicité\n  [Jeter](do:monitor/discard)\n", 1),
		strings.Replace(actPage, "- [Pub Maison Lune][m2] : publicité\n", "> [!note]- Plié\n> - [Pub Maison Lune][m2] [Jeter](do:monitor/discard)\n", 1),
	} {
		c, _, node := actCore(t, b, byBrain)
		lines := strings.Split(b, "\n")
		ln := 3 + slices.IndexFunc(lines[2:], func(s string) bool { return strings.Contains(s, "[Jeter](do:") })
		text := lines[ln-1]
		if a, err := c.composeAct(context.Background(), node, nodefile.LineRef{Line: ln, Text: text}, 0, false, "fr"); err != nil || a.Refused != actPlace {
			t.Errorf("%q: %+v %v", text, a, err)
		}
	}
}

// Two do: links on one line are two actions, each named by its rank.
func TestActTwoOnOneLine(t *testing.T) {
	body := strings.Replace(actPage, "[Jeter ces mails](do:monitor/discard)", "[Jeter](do:monitor/discard) · [Archiver](do:monitor/move?to=archive)", 1)
	c, _, node := actCore(t, body, byBrain)
	line := nodefile.LineRef{Line: 2, Text: "[Jeter](do:monitor/discard) · [Archiver](do:monitor/move?to=archive)"}
	first, err1 := c.composeAct(context.Background(), node, line, 0, false, "fr")
	second, err2 := c.composeAct(context.Background(), node, line, 1, false, "fr")
	if err1 != nil || err2 != nil || first.Tool != "monitor/discard" || second.Tool != "monitor/move" || second.N != 1 {
		t.Fatalf("%+v %v / %+v %v", first, err1, second, err2)
	}
	if _, err := c.composeAct(context.Background(), node, line, 2, false, "fr"); !errors.Is(err, errNotAct) {
		t.Errorf("a third: %v", err)
	}
}

// A tool that takes the items' account is called once per account, each
// as its item's read says it, when the accounts' grids differ; a link
// that fixes the account acts on that account's items only; an item
// whose account could not be read is never guessed.
func TestActPerAccount(t *testing.T) {
	body := strings.Replace(actPage, "do:monitor/discard", "do:monitor/move?to=archive", 1)
	c, fm, node := actCore(t, body, byBrain)
	fm.mu.Lock()
	fm.got[0]["account"] = "perso@example.org"
	fm.got[1]["account"] = "pro@example.org"
	fm.mu.Unlock()
	c.pool.sync(setServer(c, "monitor", func(s *Server) {
		s.AccountGrids = map[string]accountGrid{
			"perso@example.org": {Grid: accessGrid{Read: gridFree, Change: gridFree, Delete: gridFree, Send: gridFree}},
			"pro@example.org":   {Grid: accessGrid{Read: gridFree, Change: gridApproval, Delete: gridApproval, Send: gridApproval}},
		}
	}))
	waitStatus(t, c.pool.get("monitor"), statusReady)
	line := nodefile.LineRef{Line: 2, Text: "[Jeter ces mails](do:monitor/move?to=archive)"}
	a, err := c.composeAct(context.Background(), node, line, 0, false, "fr")
	if err != nil || a.Refused != "" || !slices.Equal(actItemIDs(a), []string{"m1", "m2"}) {
		t.Fatalf("act %+v %v", a, err)
	}
	if _, err := c.actYes(context.Background(), node, line, 0, []string{"m1", "m2"}, "web"); err != nil {
		t.Fatal(err)
	}
	c.yeses.Wait()
	if got := sentMoves(fm); !slices.Equal(got, []string{"perso@example.org:m1>archive", "pro@example.org:m2>archive"}) {
		t.Fatalf("moves %v", got)
	}

	// The account fixed: the other account's item is not this link's.
	c2, fm2, node2 := actCore(t, strings.Replace(actPage, "do:monitor/discard", "do:monitor/move?to=archive&account=pro@example.org", 1), byBrain)
	fm2.mu.Lock()
	fm2.got[0]["account"] = "perso@example.org"
	fm2.got[1]["account"] = "pro@example.org"
	fm2.mu.Unlock()
	c2.pool.sync(setServer(c2, "monitor", func(s *Server) { s.AccountGrids = c.conf().Servers["monitor"].AccountGrids }))
	waitStatus(t, c2.pool.get("monitor"), statusReady)
	fline := nodefile.LineRef{Line: 2, Text: "[Jeter ces mails](do:monitor/move?to=archive&account=pro@example.org)"}
	if a, err := c2.composeAct(context.Background(), node2, fline, 0, false, "fr"); err != nil || a.Refused != "" || !slices.Equal(actItemIDs(a), []string{"m2"}) || len(a.Args) != 2 {
		t.Fatalf("account fixed %+v %v", a, err)
	}

	// An item whose account could not be read (m6's read fails): the
	// accounts differ, so it is left out rather than guessed; the others
	// stay. Alone, the action acts on nothing.
	unread := strings.Replace(actPage, "- [Pub Maison Lune][m2] : publicité\n", "- [Pub Maison Lune][m2] : publicité\n- [Inconnu][m6]\n", 1) + "[m6]: monitor:m6\n"
	c3, fm3, node3 := actCore(t, strings.Replace(unread, "do:monitor/discard", "do:monitor/move?to=archive", 1), byBrain)
	fm3.mu.Lock()
	fm3.got[0]["account"] = "perso@example.org"
	fm3.got[1]["account"] = "pro@example.org"
	fm3.mu.Unlock()
	c3.pool.sync(setServer(c3, "monitor", func(s *Server) { s.AccountGrids = c.conf().Servers["monitor"].AccountGrids }))
	waitStatus(t, c3.pool.get("monitor"), statusReady)
	if a, err := c3.composeAct(context.Background(), node3, line, 0, false, "fr"); err != nil || a.Refused != "" || !slices.Equal(actItemIDs(a), []string{"m1", "m2"}) {
		t.Fatalf("an unread account %+v %v", a, err)
	}
	alone := strings.Replace(strings.Replace(unread, "- [Facture de Sam][m1] : payée\n- [Pub Maison Lune][m2] : publicité\n", "", 1), "do:monitor/discard", "do:monitor/move?to=archive", 1)
	if _, err := c3.nodes.ChangeLast(node3, byBrain, func(n *nodefile.Node) error { return n.AuthorBody(alone) }); err != nil {
		t.Fatal(err)
	}
	if a, err := c3.composeAct(context.Background(), node3, line, 0, false, "fr"); err != nil || a.Refused != actAccount || a.Why == "" {
		t.Fatalf("an unread account alone %+v %v", a, err)
	}
}

// A tool whose required arguments are all fixed and that takes no ids
// acts on no item: one call of its fixed arguments, said by its words,
// not offered again once asked.
func TestActBare(t *testing.T) {
	body := strings.Replace(actPage, "- [Pub Maison Lune][m2] : publicité\n", "- [Pub Maison Lune][m2] : publicité [Noter](do:monitor/note?title=Les%20cl%C3%A9s&when=2026-12-05)\n", 1)
	c, fm, node := actCore(t, body, byBrain)
	line := nodefile.LineRef{Line: 5, Text: "- [Pub Maison Lune][m2] : publicité [Noter](do:monitor/note?title=Les%20cl%C3%A9s&when=2026-12-05)"}
	a, err := c.composeAct(context.Background(), node, line, 0, true, "fr")
	if err != nil || a.Refused != "" || !a.Bare || len(a.Items) != 0 || len(a.Acts) != 1 || len(a.Verbs) != 1 {
		t.Fatalf("act %+v %v", a, err)
	}
	if len(a.Args) != 2 || a.Args[0].Value != "Les clés" || a.Args[1].Name != "when" {
		t.Errorf("its arguments %+v", a.Args)
	}
	ref, err := c.actYes(context.Background(), node, line, 0, nil, "web")
	if err != nil {
		t.Fatal(err)
	}
	_, batch, _ := parseProposalRef(ref)
	if asks := c.batchAsks(batch); len(asks) != 1 || asks[0].Input != `{"title":"Les clés","when":"2026-12-05"}` {
		t.Fatalf("its call %+v", asks)
	}
	c.yeses.Wait()
	fm.mu.Lock()
	sent := slices.Clone(fm.sent)
	fm.mu.Unlock()
	if len(sent) != 1 || sent[0]["title"] != "Les clés" {
		t.Errorf("ran %v", sent)
	}
	if a, _ := c.composeAct(context.Background(), node, line, 0, false, "fr"); len(a.Acts) != 0 {
		t.Errorf("offered again %+v", a)
	}
	if _, err := c.actYes(context.Background(), node, line, 0, nil, "web"); !errors.Is(err, errActNone) {
		t.Errorf("a second yes: %v", err)
	}
}

func TestParseDo(t *testing.T) {
	for _, tc := range []struct {
		target, tool string
		args         []nodefile.DoArg
		ok           bool
	}{
		{"mail/trash", "mail/trash", nil, true},
		{"mail/trash?", "mail/trash", nil, true},
		{"mail/move?to=archive", "mail/move", []nodefile.DoArg{{Name: "to", Value: "archive"}}, true},
		{"calendar/create_event?title=Les%20cl%C3%A9s&start=2026-12-05T10:00", "calendar/create_event",
			[]nodefile.DoArg{{Name: "title", Value: "Les clés"}, {Name: "start", Value: "2026-12-05T10:00"}}, true},
		{"mail/move?to=a+b", "mail/move", []nodefile.DoArg{{Name: "to", Value: "a+b"}}, true},
		{"mail/move?to", "mail/move", nil, false},
		{"mail/move?=x", "mail/move", nil, false},
		{"mail/move?to=a&to=b", "mail/move", nil, false},
	} {
		tool, args, ok := nodefile.ParseDo(tc.target)
		if tool != tc.tool || ok != tc.ok || !slices.Equal(args, tc.args) {
			t.Errorf("%s: %q %v %v", tc.target, tool, args, ok)
		}
	}
}
