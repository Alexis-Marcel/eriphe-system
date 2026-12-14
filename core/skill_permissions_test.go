package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

const sortSkill = "---\nname: mails\ndescription: Trie les mails.\nwhen: monitor.new\ntools: [mail]\npermissions: [mail.move]\n---\nTrie.\n"

func mailSkillCore(t *testing.T) *core {
	t.Helper()
	c := newMailCore(t, "", withGraph(t))
	c.conf().Agents = map[string]Agent{"sonnet": {Runtime: "claude-code", Provider: "anthropic", Model: "sonnet"}}
	c.conf().DefaultAgent = "sonnet"
	c.store.registerDevice("box", hashSecret("x"))
	c.store.setDeviceStatus("box", true, []byte(`{"runtimes":["claude-code"],"cpus":8}`))
	return c
}

// skillRunTask starts a run of an approved triggered skill and gives its task.
func skillRunTask(t *testing.T, c *core, name string) *TaskRow {
	t.Helper()
	for _, sk := range c.triggeredSkills() {
		if sk.Name != name {
			continue
		}
		c.startSkillRun(context.Background(), sk, "k", nil, time.Now())
		rs, err := c.skillRunsOf(name, 1)
		if err != nil || len(rs) != 1 || rs[0].Task == "" {
			t.Fatalf("run %+v, %v", rs, err)
		}
		task, err := c.store.task(rs[0].Task)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	t.Fatalf("no triggered skill %s", name)
	return nil
}

// Every run of a skill has the permissions approved with it, and those
// alone: lending it a whole server frees nothing else.
func TestSkillRunHasItsPermissions(t *testing.T) {
	c := mailSkillCore(t)
	addTriggered(t, c, sortSkill)
	for range 2 {
		task := skillRunTask(t, c, "mails")
		if got := request(t, c, task.ID, "p-1-"+task.ID, "move"); got != "allowed" {
			t.Errorf("what the skill may do alone: %s", got)
		}
		if got := request(t, c, task.ID, "p-2-"+task.ID, "send"); got == "allowed" {
			t.Error("a send the skill was not given went")
		}
		if n := len(c.asksWhere(`task_id = ? AND category = ? AND run != 0 AND state = ?`, task.ID, catSend, startProposed)); n != 1 {
			t.Errorf("%d cards keep the send", n)
		}
		if _, err := c.askPermission(task.ID, askPermissionIn{Tool: "mail.send"}); err == nil {
			t.Error("a run asks a permission of its own")
		}
	}
}

// A skill that declares none gets none.
func TestSkillWithoutPermissions(t *testing.T) {
	c := mailSkillCore(t)
	addTriggered(t, c, strings.Replace(sortSkill, "permissions: [mail.move]\n", "", 1))
	task := skillRunTask(t, c, "mails")
	if g := c.store.accessGrants(task.ID); len(g) != 0 {
		t.Errorf("granted %+v", g)
	}
}

// What became Never since is not given, and the run goes without it.
func TestSkillPermissionNowNever(t *testing.T) {
	c := mailSkillCore(t)
	addTriggered(t, c, sortSkill)
	setLevel(t, c, "mail", accessReadOnly)
	task := skillRunTask(t, c, "mails")
	if g := c.store.accessGrants(task.ID); len(g) != 0 {
		t.Errorf("granted %+v", g)
	}
}

// Launched by the brain, the skill's own permissions need no card, one
// more named does.
func TestLaunchWithSkillPermissions(t *testing.T) {
	c := mailSkillCore(t)
	addTriggered(t, c, sortSkill)
	r, err := c.launchOf(launchRequest{Ask: "Trie mes mails.", Skill: "mails", Permissions: []string{"mail.move", "mail.send"}})
	if err != nil {
		t.Fatal(err)
	}
	r.askStart = true
	task, err := c.runTask(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := c.taskStart(1); len(s.Needs) != 1 || s.Needs[0].Tool != "send" {
		t.Errorf("the card asks %+v", s.Needs)
	}
	if !c.accessGranted(task.ID, accessNeed{"mail", catChange, "", "move"}) {
		t.Error("the skill's own permission is not given")
	}
}

// The skill's card says each permission in code's words before the yes,
// and a tool that is none, or at Never, is refused when it is written.
func TestSkillCardSaysItsPermissions(t *testing.T) {
	c := mailSkillCore(t)
	in := writeSkillIn{Name: "mails", Description: "Trie les mails.", Instructions: "Trie.", Tools: []string{"mail"}, Permissions: []string{"mail.move", "mail.search_messages"}}
	if _, err := c.proposeSkill(in); err != nil {
		t.Fatal(err)
	}
	p, ok := skillCard(c, "mails")
	if !ok {
		t.Fatal("no card")
	}
	said := ""
	for _, f := range p.Fields {
		if f.Name == "Ce qu'il fera sans te demander" {
			said = f.Value
		}
	}
	if !strings.Contains(said, "mail.move") || strings.Contains(said, "search_messages") {
		t.Errorf("the card says %q", said)
	}
	for _, bad := range []string{"mail", "mail.*", "mail.gone"} {
		in.Permissions = []string{bad}
		if _, err := c.proposeSkill(in); err == nil {
			t.Errorf("%q is taken", bad)
		}
	}
	setLevel(t, c, "mail", accessReadOnly)
	in.Permissions = []string{"mail.move"}
	if _, err := c.proposeSkill(in); err == nil {
		t.Error("a tool at Never is taken")
	}
}

// How a SKILL.md writes them: in brackets or a line each, one tool each.
func TestParseSkillPermissions(t *testing.T) {
	head := "---\nname: x\ndescription: y\n"
	for _, tc := range []struct{ front, want string }{
		{"permissions: [mail.move sam@example.org, agenda.create_event]\n", "mail.move sam@example.org|agenda.create_event"},
		{"permissions:\n  - mail.move sam@example.org\n  - \"agenda.create_event\"\n", "mail.move sam@example.org|agenda.create_event"},
		{"", ""},
	} {
		m, err := parseSkillMD([]byte(head + tc.front + "---\nz\n"))
		if err != nil || strings.Join(m.Uses.Permissions, "|") != tc.want {
			t.Errorf("%q: %q, %v", tc.front, m.Uses.Permissions, err)
		}
	}
	for _, bad := range []string{"mail", "mail.*", "mail.[a-z]", "mail.", ".move"} {
		if _, err := parseSkillMD([]byte(head + "permissions: " + bad + "\n---\nz\n")); err == nil {
			t.Errorf("%q is taken", bad)
		}
	}
}

// A task that proposes a version of its skill changes its instructions
// only: text that looks like a front matter gives no permission.
func TestSkillProposeGivesNoPermission(t *testing.T) {
	c := mailSkillCore(t)
	addTriggered(t, c, sortSkill)
	c.store.insertTask(&TaskRow{ID: "t-1", Kind: "worker", Device: "box", Agent: "sonnet", Runtime: "claude-code", Prompt: "x", State: stateRunning})
	c.store.set(taskSkillKey("t-1"), "mails")
	c.store.db.Exec(`INSERT INTO task_nodes (task, node) VALUES (?, ?)`, "t-1", mustNode(t, c, nodestore.New{Title: "Mails", Description: "Les mails."}))
	if _, err := c.proposeTaskSkill("t-1", skillProposeIn{Skill: "mails", Why: "Il manquait une étape.",
		Instructions: "---\nname: mails\ndescription: y\npermissions: [mail.send]\n---\nEnvoie."}); err != nil {
		return // refused whole: fine
	}
	k, err := c.store.skill("mails")
	if err != nil {
		t.Fatal(err)
	}
	v, err := c.store.skillVersion(k.Pending)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(v.Manifest.Uses.Permissions, "|"); got != "mail.move" {
		t.Errorf("permissions %q", got)
	}
}
