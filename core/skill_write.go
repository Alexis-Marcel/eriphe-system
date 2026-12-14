package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// write_skill: a task writes a skill, or a new version of one, when the
// user asks for a behaviour ("when I get a mail with an appointment, …"):
// the brain launches it with make_skills (skill_maker.go), as writing a
// skill is work, never a gesture of the brain's. Nothing runs before the
// user approves it: the version waits, and a card shows it (kind skill),
// with its trigger in words and its instructions; Settings → Skills shows
// its diff.

const (
	cardSkill       = "skill"
	skillFromEriphe = "eriphe" // a skills row's source: written by Eriphe (a task)
	skillBodyMax    = 20000
)

type writeSkillIn struct {
	Name         string          `json:"name" jsonschema:"lowercase letters, digits and hyphens: mails-rdv"`
	Description  string          `json:"description" jsonschema:"when it applies, with the user's choices: the card shows it"`
	Instructions string          `json:"instructions" jsonschema:"what to do, in French, markdown: its runs see only this and the events"`
	When         string          `json:"when,omitempty" jsonschema:"what runs it: event kinds and filters (monitor.new key=mails-recus; monitor.changed, monitor.crossed, monitor.failed, monitor.recovered, monitor.received key=…; task.ended, node.done, user.returned away_minutes>=180), several kinds by commas sharing them; or time and a schedule (time weekdays 08:00, time every 2h 08:00-20:00); or both, by ; (time daily 06:00; user.returned away_minutes>=180). Empty: followed only when asked"`
	Every        string          `json:"every,omitempty" jsonschema:"with an event when: at most one run per period (15m, 1h), given its events"`
	Model        string          `json:"model,omitempty" jsonschema:"an agent of list_agents for its runs (a small one to sort); empty for the default"`
	Tools        []string        `json:"tools,omitempty" jsonschema:"the catalog servers its runs are lent (list_tools); each call still follows the user's grid"`
	Permissions  []string        `json:"permissions,omitempty" jsonschema:"tools On approval every run may use without asking, \"server.tool\" and the account after a space: only what the user said it may do alone, never a send they did not name. Any other call On approval is asked, for that one time"`
	Urgent       string          `json:"urgent,omitempty" jsonschema:"with when: a fixed message (160 characters, no link) sent at any hour when a run weighs something 5"`
	Repos        []string        `json:"repos,omitempty" jsonschema:"repositories (list_repos): run_task lends one, runs' steps borrow them"`
	Node         string          `json:"node,omitempty" jsonschema:"with when: its home, the node it maintains: its runs work in it; empty: each in a node of its own"`
	Monitor      *writeMonitorIn `json:"monitor,omitempty" jsonschema:"write_monitor's fields: a new monitor its when keys on, made by the same yes"`
}

// writtenSkillMD writes a SKILL.md from the tool's input.
func writtenSkillMD(in writeSkillIn) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "name: %s\n", strings.TrimSpace(in.Name))
	fmt.Fprintf(&b, "description: %s\n", oneLine(in.Description))
	if w := oneLine(in.When); w != "" {
		fmt.Fprintf(&b, "when: %s\n", w)
	}
	if e := oneLine(in.Every); e != "" {
		fmt.Fprintf(&b, "every: %s\n", e)
	}
	if m := oneLine(in.Model); m != "" {
		fmt.Fprintf(&b, "model: %s\n", m)
	}
	if len(in.Tools) > 0 {
		fmt.Fprintf(&b, "tools: [%s]\n", strings.Join(in.Tools, ", "))
	}
	if len(in.Permissions) > 0 {
		fmt.Fprintf(&b, "permissions: [%s]\n", strings.Join(in.Permissions, ", "))
	}
	if u := oneLine(in.Urgent); u != "" {
		fmt.Fprintf(&b, "urgent: %s\n", u)
	}
	if len(in.Repos) > 0 {
		fmt.Fprintf(&b, "repos: [%s]\n", strings.Join(in.Repos, ", "))
	}
	if s := oneLine(in.Node); s != "" {
		fmt.Fprintf(&b, "node: %s\n", s)
	}
	b.WriteString("---\n\n")
	b.WriteString(strings.TrimSpace(in.Instructions))
	b.WriteString("\n")
	return b.String()
}

// checkSkill checks a skill a task writes, and gives its SKILL.md.
func (c *core) checkSkill(in writeSkillIn) (string, skillManifest, error) {
	if strings.TrimSpace(in.Instructions) == "" {
		return "", skillManifest{}, fmt.Errorf("instructions are needed")
	}
	if len(in.Instructions) > skillBodyMax {
		return "", skillManifest{}, fmt.Errorf("instructions of %d bytes: %d at most", len(in.Instructions), skillBodyMax)
	}
	if m := strings.TrimSpace(in.Model); m != "" {
		if _, _, err := c.conf().agent(m); err != nil {
			return "", skillManifest{}, fmt.Errorf("model %q: %w", m, err)
		}
	}
	for _, t := range in.Tools {
		if _, ok := c.conf().Servers[t]; !ok && !providedServer(t) {
			return "", skillManifest{}, fmt.Errorf("tool %q is not a catalog server (list_tools)", t)
		}
	}
	permissions, err := c.permissionNeeds(in.Permissions)
	if err != nil {
		return "", skillManifest{}, err
	}
	in.Permissions = nil // as resolved: the account named, what is free left out
	for _, n := range permissions {
		in.Permissions = append(in.Permissions, n.Where())
	}
	md := writtenSkillMD(in)
	m, err := parseSkillMD([]byte(md))
	if err != nil {
		return "", skillManifest{}, skillErrText(err)
	}
	return md, m, nil
}

// skillErrText is a skill's error in the brain's words.
func skillErrText(err error) error {
	if se, ok := err.(*skillError); ok {
		return fmt.Errorf("%s", fmt.Sprintf(tr("en", se.Key), se.Arg))
	}
	return err
}

// writeSkill proposes a skill's version: raise puts its card where it
// waits (taskRaise) and gives its ref.
func (c *core) writeSkill(in writeSkillIn, raise func(kind string, id int64) string) (map[string]any, error) {
	md, m, err := c.checkSkill(in)
	if err != nil {
		return nil, err
	}
	if home := strings.TrimSpace(in.Node); home != "" {
		if _, err := c.homeNode(home); err != nil {
			return nil, fmt.Errorf("node: %w", err)
		}
	}
	var mon *skillMonitorSpec
	if in.Monitor != nil {
		if mon, err = c.checkSkillMonitor(*in.Monitor, m); err != nil {
			return nil, fmt.Errorf("monitor: %w", err)
		}
	}
	k, changed, err := c.proposeSkillVersion([]skillFile{{Path: "SKILL.md", Data: []byte(md)}}, mon)
	if err != nil {
		return nil, err
	}
	if !changed {
		if mon != nil {
			return nil, errors.New("the skill is approved as it is: propose its monitor alone (write_monitor)")
		}
		return map[string]any{"result": "the same as the version already approved: nothing to approve"}, nil
	}
	card := raise(cardSkill, c.skillRowID(k.Name))
	out := map[string]any{"result": "written; it waits for the user's approval on its card, then runs as it says",
		"skill": k.Name, "card": card, "see": "/settings/skills/" + k.Name}
	if mon != nil {
		out["result"] = "written with its monitor; one yes on its card makes both"
	}
	return out, nil
}

// proposeSkillVersion adds a version written by Eriphe, a task's
// (write_skill, or skill_propose, skill_propose.go): it waits
// for the user's yes on its card (kind skill), with the monitor it brings (nil: none). changed is false
// when it is the version approved already: nothing waits.
func (c *core) proposeSkillVersion(files []skillFile, mon *skillMonitorSpec) (k *Skill, changed bool, err error) {
	k, changed, err = c.store.addSkillVersion(files, skillFromEriphe)
	if err != nil {
		return nil, false, skillErrText(err)
	}
	if !changed {
		return k, false, nil
	}
	kept := "" // the last write says it: written again without one, the version brings none
	if mon != nil {
		raw, _ := json.Marshal(mon)
		kept = string(raw)
	}
	c.store.set(skillMonitorKey(k.Name, k.Pending), kept)
	c.skillCardUnlinked(k.Name)
	return k, true, nil
}

// skillCardUnlinked takes a skill's card off the nodes it was linked to:
// its ref names the skill, not one version, so a new version waits only
// in the node of the turn or task that proposes it (cardRaisedFor), never
// where an earlier one was.
func (c *core) skillCardUnlinked(name string) {
	ref := proposalRef(cardSkill, c.skillRowID(name))
	nodes := c.cardNodes(ref)
	c.store.db.Exec(`DELETE FROM node_cards WHERE ref = ?`, ref)
	for _, id := range nodes {
		c.nodeMoved(id, false)
	}
}

// skillMonitorKey keeps the monitor a skill's version brings, waiting
// with it on its card: one yes makes both (skillMonitorMade).
func skillMonitorKey(name, sha string) string { return "skill_monitor:" + name + ":" + sha }

// skillMonitorSpec is a monitor a skill brings: its name and its spec.
type skillMonitorSpec struct {
	Name string      `json:"name"`
	Spec monitorSpec `json:"spec"`
}

// checkSkillMonitor checks the monitor a skill brings: a new one, checked
// as write_monitor's, that the skill's when keys on.
func (c *core) checkSkillMonitor(in writeMonitorIn, m skillManifest) (*skillMonitorSpec, error) {
	spec, err := in.spec()
	if err != nil {
		return nil, err
	}
	name, err := c.checkMonitor(in.Name, &spec)
	if err != nil {
		return nil, err
	}
	if _, err := c.monitorNamed(name); err == nil {
		return nil, fmt.Errorf("%q is a monitor already: leave monitor out, when keys on it by its name", name)
	}
	if m.Trigger == nil || skillMonitor(m.Trigger) != name {
		return nil, fmt.Errorf("the skill runs on its events: when keys on it (monitor.new key=%s, or monitor.changed …)", name)
	}
	return &skillMonitorSpec{Name: name, Spec: spec}, nil
}

// skillMonitorOf is the monitor a skill's version brings, nil for none.
func (c *core) skillMonitorOf(name, sha string) *skillMonitorSpec {
	raw := c.store.get(skillMonitorKey(name, sha))
	if raw == "" {
		return nil
	}
	var s skillMonitorSpec
	if json.Unmarshal([]byte(raw), &s) != nil {
		return nil
	}
	return &s
}

// skillMonitorMade makes the monitor a skill's version brings, on, as the
// user's yes to the version approves it too; undo takes it back when the
// version's approval then fails. Nothing to make: undo does nothing.
func (c *core) skillMonitorMade(name, sha string) (undo func(), err error) {
	undo = func() {}
	s := c.skillMonitorOf(name, sha)
	if s == nil {
		return undo, nil
	}
	if _, err := c.monitorNamed(s.Name); err == nil {
		return undo, fmt.Errorf("the monitor %q exists already", s.Name)
	}
	var n int
	c.store.db.QueryRow(`SELECT COUNT(*) FROM monitors`).Scan(&n)
	if n >= monitorsMax {
		return undo, fmt.Errorf("the monitor: %d monitors at most", monitorsMax)
	}
	kept := c.store.get(skillMonitorKey(name, sha))
	raw, _ := json.Marshal(s.Spec)
	now := time.Now().Unix()
	res, err := c.store.db.Exec(`INSERT INTO monitors (name, state, spec, created, updated) VALUES (?, ?, ?, ?, ?)`,
		s.Name, monitorOn, string(raw), now, now)
	if err != nil {
		return undo, fmt.Errorf("the monitor: %w", err)
	}
	id, _ := res.LastInsertId()
	c.store.set(skillMonitorKey(name, sha), "") // made: a version approved again makes none
	return func() {
		c.store.db.Exec(`DELETE FROM monitors WHERE id = ?`, id)
		c.store.set(skillMonitorKey(name, sha), kept)
	}, nil
}

func (c *core) skillRowID(name string) int64 {
	var id int64
	c.store.db.QueryRow(`SELECT rowid FROM skills WHERE name = ?`, name).Scan(&id)
	return id
}

// skillProposal is the card of a skill Eriphe wrote: pending while its
// version written by Eriphe waits.
func (c *core) skillProposal(p proposal) proposal {
	var name, pending, approved, source string
	err := c.store.db.QueryRow(`SELECT name, pending, approved, source FROM skills WHERE rowid = ?`, p.ID).Scan(&name, &pending, &approved, &source)
	if err == sql.ErrNoRows || err != nil {
		return p
	}
	if pending == "" || source != skillFromEriphe { // written by the brain
		if approved != "" {
			p.Outcome = cardApproved
		}
		return p
	}
	v, err := c.store.skillVersion(pending)
	if err != nil {
		return p
	}
	m := v.Manifest
	p.Pending, p.Why = true, m.Description
	p.text = func(lang string) string {
		if approved != "" {
			return fmt.Sprintf(tr(lang, "card.skill.update"), name)
		}
		return fmt.Sprintf(tr(lang, "card.skill.new"), name)
	}
	mon := c.skillMonitorOf(name, pending)
	by := c.skillProposedBy(name, pending)
	p.fields = func(lang string) []cardField {
		fs := c.skillFields(m, lang)
		if mon != nil { // made by the same yes
			mf := append([]cardField{{Name: fmt.Sprintf(tr(lang, "card.skill.monitor"), mon.Name), Value: mon.Spec.Text(lang)}}, mon.Spec.argsFields(lang)...)
			fs = slices.Insert(fs, 0, mf...)
		}
		if by != nil { // a task that followed it: why
			fs = slices.Insert(fs, 0, cardField{Name: tr(lang, "card.skill.by"), Value: by.Why})
		}
		return fs
	}
	p.Fields = p.fields("fr")
	return p
}

// skillFields are what a skill's card shows of it: when it runs, what it
// uses (its tools, repositories and agent, any skill's: the user approves
// them here, as its runs' steps borrow its repositories with no card of
// their own, node_steps.go), the node its runs work in, its instructions.
func (c *core) skillFields(m skillManifest, lang string) []cardField {
	var fs []cardField
	st := m.Trigger
	if st != nil {
		fs = append(fs, cardField{Name: tr(lang, "card.skill.when"), Value: st.Text(lang)})
	}
	if u := m.Uses; len(u.Tools) > 0 {
		fs = append(fs, cardField{Name: tr(lang, "card.skill.tools"), Value: strings.Join(u.Tools, ", ")})
	}
	if u := m.Uses; len(u.Permissions) > 0 {
		fs = append(fs, cardField{Name: tr(lang, "card.skill.permissions"), Value: c.skillPermissionWords(u.Permissions, lang)})
	}
	if u := m.Uses; len(u.Repos) > 0 {
		fs = append(fs, cardField{Name: tr(lang, "card.skill.repos"), Value: strings.Join(u.Repos, ", ")})
	}
	if m.Uses.Model != "" {
		fs = append(fs, cardField{Name: tr(lang, "card.skill.model"), Value: m.Uses.Model})
	}
	if st != nil && st.Node != "" {
		title := st.Node
		if c.nodes != nil {
			if sum, err := c.nodes.Get(st.Node); err == nil {
				title = sum.Title
			}
		}
		fs = append(fs, cardField{Name: tr(lang, "card.skill.node"), Value: title})
	}
	return append(fs, cardField{Name: tr(lang, "card.skill.instructions"), Value: truncate(m.Body, cardValueMax), Detail: true, Markdown: true})
}

// decideSkill approves or rejects the version the card showed.
func (c *core) decideSkill(id int64, approve bool) error {
	var name, pending string
	if err := c.store.db.QueryRow(`SELECT name, pending FROM skills WHERE rowid = ?`, id).Scan(&name, &pending); err != nil {
		return errCardDecided
	}
	if !approve {
		return c.store.rejectSkill(name)
	}
	undo, err := c.skillMonitorMade(name, pending)
	if err != nil {
		return err
	}
	if err := c.store.approveSkill(name, pending); err != nil {
		undo()
		return err
	}
	c.store.set(skillFiredKey+name, "") // a time trigger starts from its next time
	return nil
}
