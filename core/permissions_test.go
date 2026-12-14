package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// toldOf counts what a task was told of one request.
func toldOf(c *core, id, pid string) (yes, no int) {
	items, _ := c.store.inbox(id)
	for _, it := range items {
		if it.Data["id"] == pid {
			if it.Data["allow"] == true {
				yes++
			} else {
				no++
			}
		}
	}
	return yes, no
}

// yesOn answers the card that says what.
func yesOn(t *testing.T, c *core, what string, yes bool) {
	t.Helper()
	if _, err := c.decideCard(context.Background(), accessCard(t, c, what).ID, yes, "web"); err != nil {
		t.Fatal(err)
	}
}

// A task's call On approval is asked as it is: the yes lets that call go,
// once, and frees nothing.
func TestTaskCallIsAskedOnce(t *testing.T) {
	c := newMailCore(t, "")
	waitingTask(c, "t-1")
	for _, pid := range []string{"p-1", "p-2"} {
		if got := request(t, c, "t-1", pid, "move"); got != "user" {
			t.Fatalf("%s: %s", pid, got)
		}
	}
	if n := accessCards(t, c); n != 2 {
		t.Fatalf("%d cards for two calls", n)
	}
	yesOn(t, c, "", true) // the first
	if yes, no := toldOf(c, "t-1", "p-1"); yes != 1 || no != 0 {
		t.Errorf("the approved call: %d yes, %d no", yes, no)
	}
	if yes, no := toldOf(c, "t-1", "p-2"); yes+no != 0 {
		t.Error("the yes answered another call")
	}
	if n := accessCards(t, c); n != 1 {
		t.Errorf("%d cards left, one call still waits", n)
	}
	if g := c.store.accessGrants("t-1"); len(g) != 0 {
		t.Errorf("one call's yes granted %+v", g)
	}
	if got := request(t, c, "t-1", "p-3", "move"); got != "user" {
		t.Errorf("the same call made again: %s", got)
	}
	// Nothing was run by eriphe-core: the task makes its call.
	c.yeses.Wait()
	if s, _ := c.callState(1); s != "" {
		t.Errorf("eriphe-core ran it: %s", s)
	}
}

// The card of a call goes with its task: nothing would come of a yes.
func TestTaskCallCardGoesWithItsTask(t *testing.T) {
	c := newMailCore(t, "")
	waitingTask(c, "t-1")
	request(t, c, "t-1", "p-1", "move")
	c.store.updateTask("t-1", map[string]any{"state": stateStopped})
	x, _ := c.cardsWhere(`kind = ?`, cardAccess)
	if len(x) != 1 {
		t.Fatalf("cards %+v", x)
	}
	if _, p := c.liveCard(x[0]); p.Pending {
		t.Error("it still waits")
	}
}

// What a permission names: one tool, in one account, at the value it has now.
func TestPermissionNamed(t *testing.T) {
	c := newMailCore(t, "")
	n, err := c.permissionNeeds([]string{"mail.move", "mail.move", "mail.search_messages"})
	if err != nil || len(n) != 1 || n[0] != (accessNeed{"mail", catChange, "", "move"}) {
		t.Fatalf("needs %+v, %v", n, err)
	}
	for _, bad := range []string{"mail", "mail.*", "mail.nothing", "gone.move", "mail.move sam@example.org", ""} {
		if _, err := c.permissionNeeds([]string{bad}); err == nil {
			t.Errorf("%q is taken", bad)
		}
	}
	setLevel(t, c, "mail", accessReadOnly)
	if _, err := c.permissionNeeds([]string{"mail.move"}); err == nil {
		t.Error("a tool at Never is asked")
	}
}

// With several accounts, the account is named, and the permission is its own.
func TestPermissionOfOneAccount(t *testing.T) {
	c := newMailCore(t, "")
	cfg := c.conf()
	srv := cfg.Servers["mail"]
	srv.AccountAccess = map[string]string{"sam@example.org": accessReads, "pro@example.org": accessReads}
	u := c.pool.get("mail")
	u.mu.Lock()
	u.srv = srv
	u.mu.Unlock()
	cfg.Servers["mail"] = srv
	if _, err := c.permissionNeeds([]string{"mail.move"}); err == nil || !strings.Contains(err.Error(), "pro@example.org, sam@example.org") {
		t.Errorf("no account named: %v", err)
	}
	n, err := c.permissionNeeds([]string{"mail.move SAM@example.org"})
	if err != nil || len(n) != 1 || n[0].Account != "sam@example.org" {
		t.Fatalf("%+v, %v", n, err)
	}
	c.store.grantAccess("t-1", n[0])
	for account, want := range map[string]bool{"sam@example.org": true, "pro@example.org": false, "": false} {
		if got := c.accessGranted("t-1", accessNeed{"mail", catChange, account, "move"}); got != want {
			t.Errorf("%q: %v", account, got)
		}
	}
}

// At launch: lending a tool asks nothing, the permissions named are on one
// card, and a yes frees those tools alone.
func TestLaunchAsksThePermissionsNamed(t *testing.T) {
	c := newMailCore(t, "", withGraph(t))
	if n := c.accessStartNeeds([]ResourceRef{{Kind: resTool, Ref: "mail"}}); len(n) != 0 {
		t.Errorf("lending a tool asks %+v", n)
	}
	task := startedAs(t, c, runRequest{Prompt: "Range mes mails", askStart: true, Permissions: []string{"mail.move", "mail.search_messages"}})
	if !c.heldTask(task.ID) {
		t.Fatal("it started without the yes")
	}
	if !slices.ContainsFunc(task.Resources, func(e ResourceRef) bool { return e.Ref == "mail.move" }) {
		t.Errorf("the tool is not lent: %+v", task.Resources)
	}
	s, err := c.taskStart(1)
	if err != nil {
		t.Fatal(err)
	}
	if text := startText(s.Needs, "en"); !strings.Contains(text, "mail.move") || strings.Contains(text, "search_messages") {
		t.Errorf("text = %s", text)
	}
	if err := c.decideTaskStart(1, true); err != nil {
		t.Fatal(err)
	}
	c.store.updateTask(task.ID, map[string]any{"state": stateWaitingPermission})
	if got := request(t, c, task.ID, "p-1", "move"); got != "allowed" {
		t.Errorf("what was granted at launch: %s", got)
	}
	if got := request(t, c, task.ID, "p-2", "send"); got != "user" {
		t.Errorf("another tool: %s", got)
	}
	// Never wins over a permission.
	setLevel(t, c, "mail", accessReadOnly)
	if got := request(t, c, task.ID, "p-3", "move"); got == "allowed" {
		t.Error("a permission beat Never")
	}
}

// What a task holds goes on to the steps it opens when they name it,
// without a card: never what it does not hold, nor once it is over.
func TestStepGetsWhatItsLauncherHolds(t *testing.T) {
	c := newMailCore(t, "", withGraph(t))
	waitingTask(c, "t-m")
	c.store.grantAccess("t-m", accessNeed{"mail", catChange, "", "move"})
	step := func(permissions ...string) *TaskRow {
		return startedAs(t, c, runRequest{Prompt: "x", askStart: true, launcher: "t-m", Permissions: permissions})
	}
	child := step("mail.move")
	if c.heldTask(child.ID) || !c.accessGranted(child.ID, accessNeed{"mail", catChange, "", "move"}) {
		t.Error("a permission its launcher holds is asked again")
	}
	if none := step(); len(c.store.accessGrants(none.ID)) != 0 {
		t.Error("a step got a permission it did not name")
	}
	more := step("mail.move", "mail.send")
	if !c.heldTask(more.ID) {
		t.Fatal("more than its launcher holds, and no card")
	}
	if s, _ := c.taskStart(1); len(s.Needs) != 1 || s.Needs[0].Tool != "send" {
		t.Errorf("the card asks %+v", s.Needs)
	}
	c.store.updateTask("t-m", map[string]any{"state": stateStopped})
	if late := step("mail.move"); !c.heldTask(late.ID) {
		t.Error("a task that is over still hands on")
	}
}

// A step remembers the task that opened it, not the last one to write in
// its work.
func TestStepKeepsItsLauncher(t *testing.T) {
	c := graphCore(t)
	ctx := context.Background()
	work := workNode(t, c, "Le site est en ligne.")
	first, err := c.openSteps(ctx, work, []stepSpec{{Key: "a", Title: "A", Prompt: "Fais A."}}, 0, stepOpener{author: "skill:veille", task: "t-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.openSteps(ctx, work, []stepSpec{{Key: "b", Title: "B", Prompt: "Fais B."}}, 0, stepOpener{author: byBrain}); err != nil {
		t.Fatal(err)
	}
	if st, ok := c.nodeStep(first["a"]); !ok || st.Launcher != "t-1" {
		t.Errorf("step %+v", st)
	}
}

// A task asks to use a tool freely: one card, the calls that wait answered
// with it, the next ones not asked. It is told either way.
func TestAskPermission(t *testing.T) {
	c := newMailCore(t, "")
	waitingTask(c, "t-1")
	request(t, c, "t-1", "p-1", "move")
	ask := func(tool string) string {
		t.Helper()
		out, err := c.askPermission("t-1", askPermissionIn{Tool: tool})
		if err != nil {
			t.Fatal(err)
		}
		return out["state"].(string)
	}
	if got := ask("mail.search_messages"); got != "allowed" {
		t.Errorf("a free tool: %s", got)
	}
	for range 2 {
		if got := ask("mail.move"); got != "asked" {
			t.Fatalf("state %s", got)
		}
	}
	if n := accessCards(t, c); n != 2 { // the call's, the permission's
		t.Fatalf("%d cards", n)
	}
	if !c.asksPending("t-1") {
		t.Error("its turn's end would be taken for its end")
	}
	yesOn(t, c, "freely", true)
	if c.asksPending("t-1") {
		t.Error("it still waits")
	}
	if yes, _ := toldOf(c, "t-1", "p-1"); yes != 1 {
		t.Error("the call that waited is not answered")
	}
	if a, _ := c.accessAskOf(1); a.State != startApproved {
		t.Errorf("the call's own card still waits: %s", a.State)
	}
	if got := request(t, c, "t-1", "p-2", "move"); got != "allowed" {
		t.Errorf("after the yes: %s", got)
	}
	if got := ask("mail.move"); got != "allowed" {
		t.Errorf("asked again: %s", got)
	}
	if _, err := c.askPermission("t-1", askPermissionIn{Tool: "mail"}); err == nil {
		t.Error("a whole server is asked")
	}
	setLevel(t, c, "mail", accessReadOnly)
	if _, err := c.askPermission("t-1", askPermissionIn{Tool: "mail.send"}); err == nil {
		t.Error("a tool at Never is asked")
	}
}

// A no to a permission frees nothing and refuses no call that waits.
func TestPermissionRefused(t *testing.T) {
	c := newMailCore(t, "")
	waitingTask(c, "t-1")
	request(t, c, "t-1", "p-1", "move")
	if _, err := c.askPermission("t-1", askPermissionIn{Tool: "mail.move"}); err != nil {
		t.Fatal(err)
	}
	yesOn(t, c, "freely", false)
	if yes, no := toldOf(c, "t-1", "p-1"); yes+no != 0 {
		t.Error("the call that waits was answered")
	}
	if len(c.store.accessGrants("t-1")) != 0 {
		t.Error("a no granted it")
	}
}

// Grants made when they were a whole category free nothing now.
func TestOldGrantsAreDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	s, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP TABLE access_grants; CREATE TABLE access_grants (task_id TEXT, server TEXT, category TEXT, account TEXT, time INTEGER,
		PRIMARY KEY (task_id, server, category, account)); INSERT INTO access_grants VALUES ('t-1', 'mail', 'change', '', 1)`); err != nil {
		t.Fatal(err)
	}
	s.db.Close()
	if s, err = openStore(path); err != nil {
		t.Fatal(err)
	}
	if g := s.accessGrants("t-1"); len(g) != 0 {
		t.Errorf("kept %+v", g)
	}
	s.grantAccess("t-1", accessNeed{"mail", catChange, "", "move"})
	if g := s.accessGrants("t-1"); len(g) != 1 || g[0].Tool != "move" {
		t.Errorf("grants %+v", g)
	}
}

func startedAs(t *testing.T, c *core, r runRequest) *TaskRow {
	t.Helper()
	c.conf().Agents = map[string]Agent{"sonnet": {Runtime: "claude-code", Provider: "anthropic", Model: "sonnet"}}
	c.conf().DefaultAgent = "sonnet"
	c.store.registerDevice("box", hashSecret("x"))
	c.store.setDeviceStatus("box", true, []byte(`{"runtimes":["claude-code"],"cpus":8}`))
	task, err := c.runTask(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.store.task(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}
