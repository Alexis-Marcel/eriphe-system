package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// What the user does with the monitors (monitors.go), on their page
// (web_monitors.go): what they write is theirs, so it looks at once, with
// no card; they pause, resume and delete one, and try a tool before
// saving, to see what a path extracts.

// saveMonitor writes a monitor of the user's: new, or changed (a new
// baseline). A change the brain proposed on it is dropped: the user's
// version is the one that holds.
func (c *core) saveMonitor(name string, s monitorSpec) error {
	name = strings.ToLower(strings.TrimSpace(name))
	if !monitorNameRe.MatchString(name) {
		return errors.New("a name of lowercase letters, digits and dashes: getout-prod")
	}
	if err := s.check(); err != nil {
		return err
	}
	if why := c.monitorWhy(s); why != "" {
		return errors.New(why)
	}
	raw, _ := json.Marshal(s)
	now := time.Now().Unix()
	m, err := c.monitorNamed(name)
	switch {
	case err == sql.ErrNoRows:
		var n int
		c.store.db.QueryRow(`SELECT COUNT(*) FROM monitors`).Scan(&n)
		if n >= monitorsMax {
			return fmt.Errorf("%d monitors at most", monitorsMax)
		}
		_, err = c.store.db.Exec(`INSERT INTO monitors (name, state, spec, created, updated) VALUES (?, ?, ?, ?, ?)`,
			name, monitorOn, string(raw), now, now)
		return err
	case err != nil:
		return err
	case m.Spec.Way == wayListen:
		return fmt.Errorf("%q is an address: pick another name", name)
	}
	state := m.State
	if state == monitorProposed {
		state = monitorOn
	}
	_, err = c.store.db.Exec(`UPDATE monitors SET state = ?, spec = ?, pending = '', look = '{}', next_at = 0, tainted = '', updated = ? WHERE id = ?`,
		state, string(raw), now, m.ID)
	c.settleCards(cardMonitor) // the brain's proposal on it, dropped
	return err
}

// pauseMonitor stops or restarts a monitor's looks; restarted, it takes a
// new baseline, so what changed meanwhile is not told late.
func (c *core) pauseMonitor(name string, pause bool) error {
	m, err := c.monitorNamed(name)
	if err != nil {
		return err
	}
	if m.State == monitorProposed {
		return errors.New("a proposed monitor is approved or refused, not paused")
	}
	state := monitorOn
	if pause {
		state = monitorPaused
	}
	_, err = c.store.db.Exec(`UPDATE monitors SET state = ?, look = '{}', next_at = 0, updated = ? WHERE id = ?`, state, time.Now().Unix(), m.ID)
	return err
}

// deleteMonitor removes a monitor; its events stay in the journal.
func (c *core) deleteMonitor(name string) error {
	if m, err := c.monitorNamed(name); err == nil && m.Spec.Way == wayListen {
		if v := currentVault(); v != nil {
			v.remove(hookSecretName(m.ID))
		}
	}
	_, err := c.store.db.Exec(`DELETE FROM monitors WHERE name = ?`, name)
	c.settleCards(cardMonitor) // a proposal on it goes with it
	return err
}

// tryMonitor calls a spec's tool once and says what its path extracts,
// with the same checks as a look; nothing is kept.
func (c *core) tryMonitor(ctx context.Context, s monitorSpec) (string, error) {
	t, err := c.tryLook(ctx, s)
	return t.Said, err
}

// tried is what one try of a spec found: in words, and what a look would
// compare (the extracted value, the items' ids, the number).
type tried struct {
	Said string
	Got  any
	IDs  []string
	N    float64
}

func (c *core) tryLook(ctx context.Context, s monitorSpec) (tried, error) {
	var t tried
	if err := s.check(); err != nil {
		return t, err
	}
	if s.Way != wayPoll {
		return t, errors.New("only a monitor that polls is tried")
	}
	if why := c.monitorWhy(s); why != "" {
		return t, errors.New(why)
	}
	got, err := c.callMonitor(ctx, s)
	if err != nil {
		return t, err
	}
	t.Got = got
	switch s.Cond {
	case condNew:
		items, ok := got.([]any)
		if !ok {
			return t, fmt.Errorf("%q is not a list", cmpOr(s.Path, "the result"))
		}
		for _, it := range items {
			if v, err := extract(it, s.ID); err == nil && v != nil {
				t.IDs = append(t.IDs, valueText(v))
			}
		}
		t.Said = fmt.Sprintf("%d item(s), ids: %s", len(items), truncate(strings.Join(t.IDs, ", "), 400))
	case condCross:
		n, ok := number(got)
		if !ok {
			return t, fmt.Errorf("%q is not a number: %s", cmpOr(s.Path, "the result"), truncate(valueText(got), 80))
		}
		t.N, t.Said = n, fmt.Sprint(n)
	default:
		t.Said = truncate(valueText(got), 1000)
	}
	return t, nil
}

// triedLent tells whether a task's grant lends what a poll reads, and not
// held back (lend.go: nothing of a tool lent held is read before the
// user's yes): its tool, or its server for a resource.
func triedLent(grant []string, lent []ResourceRef, s monitorSpec) bool {
	if s.Tool != "" {
		return grantAllows(grant, s.Server, s.Tool) && !heldTool(lent, s.Server, s.Tool)
	}
	if !slices.Contains(grantServers(grant), s.Server) {
		return false
	}
	held := false // its server lent held only
	for _, e := range lent {
		if e.Kind != resTool || strings.SplitN(e.Ref, ".", 2)[0] != s.Server {
			continue
		}
		if !e.Hold {
			return true
		}
		held = true
	}
	return !held
}

// tryMonitorSaid is a task's try (skill_maker.go): a monitor of the
// user's (by name), or a draft spec, called once with nothing kept nor
// written. For a monitor that has looked, it also says whether a look now
// would find a change. It reads only what the task is lent (grant), and a
// server not trusted taints the task, as a call of its tool would.
func (c *core) tryMonitorSaid(ctx context.Context, task string, grant []string, lent []ResourceRef, name string, s monitorSpec) (map[string]any, error) {
	var m *monitor
	if name != "" && s.Server == "" {
		var err error
		if m, err = c.monitorNamed(name); err != nil {
			return nil, fmt.Errorf("no monitor %q (monitors)", name)
		}
		s = m.Spec
	}
	if s.Way == wayPoll && !triedLent(grant, lent, s) {
		return map[string]any{"works": false, "error": fmt.Sprintf("%s is not lent to you, or lent held back: you try only what you are lent outright; propose it with write_monitor, the user's yes on its card turns it on", s.source())}, nil
	}
	if s.Way == wayPoll && s.Tool != "" && (m == nil || m.State == monitorProposed) && c.monitorWhy(s) == "" {
		// A try is a call before any yes. A read on approval waits for the
		// user's on its card; a draft that reads the open web with arguments
		// no one approved, written or tried on a tainted turn, too.
		if !c.freeCall(claudeToolName(s.Server, s.Tool), s.Args) {
			return map[string]any{"works": false, "error": fmt.Sprintf("%s.%s is a read on approval: it is not tried before the user's yes, propose it with write_monitor, the user's yes on its card turns it on", s.Server, s.Tool)}, nil
		}
		if c.sourceWhy(s) != "" && (len(c.taskTaint(task)) > 0 || (m != nil && m.Tainted != "")) {
			return map[string]any{"works": false, "error": fmt.Sprintf("%s.%s reads the open web and you read outside content: it is not tried, propose it with write_monitor, the user's yes on its card turns it on", s.Server, s.Tool)}, nil
		}
	}
	if s.Way == wayPoll && c.monitorWhy(s) == "" && !c.trustsServer(s.Server) {
		c.taskRead(task, s.source())
	}
	t, err := c.tryLook(ctx, s)
	if err != nil {
		return map[string]any{"works": false, "error": err.Error()}, nil
	}
	out := map[string]any{"works": true, "extracts": t.Said}
	if s.Cond != condNew && s.Cond != condCross {
		// A value that moves by itself (a time, a counter) would be a
		// change at every look: a second look shows it.
		if t2, err := c.tryLook(ctx, s); err == nil && valueText(t2.Got) != valueText(t.Got) {
			out["moves_by_itself"] = "two looks a moment apart extracted different values: every look would tell a change. Narrow the path to what means something (data.*.metric, not data with its timestamps)."
		}
	}
	if m == nil || !m.Look.Known {
		return out, nil
	}
	switch s.Cond {
	case condNew:
		n := 0
		for _, id := range t.IDs {
			if !slices.Contains(m.Look.Seen, id) {
				n++
			}
		}
		out["new_since_last_look"] = n
	case condCross:
		hit := s.Above != nil && t.N > *s.Above || s.Below != nil && t.N < *s.Below
		out["holds"], out["held_at_last_look"] = hit, m.Look.Hit
	default:
		h := sha256.Sum256([]byte(valueText(t.Got)))
		out["changed_since_last_look"] = hex.EncodeToString(h[:]) != m.Look.Value
		out["last_value"] = m.Look.Shown
	}
	return out, nil
}

// monitorEvents are a monitor's last events, newest first.
func (c *core) monitorEvents(name string, limit int) []journalEvent {
	rows, err := c.store.db.Query(`SELECT id, kind, key, source, at, payload, external FROM event_journal
		WHERE source = ? ORDER BY id DESC LIMIT ?`, "monitor:"+name, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []journalEvent
	for rows.Next() {
		if e, err := scanEvent(rows); err == nil {
			out = append(out, e)
		}
	}
	return out
}

// monitorEventCount is how many events a monitor wrote since.
func (c *core) monitorEventCount(name string, since time.Time) int {
	var n int
	c.store.db.QueryRow(`SELECT COUNT(*) FROM event_journal WHERE source = ? AND at >= ?`, "monitor:"+name, since.Unix()).Scan(&n)
	return n
}

// skillsFollowing are the active skills whose when names the monitor.
func (c *core) skillsFollowing(name string) []string {
	var out []string
	for _, sk := range c.triggeredSkills() {
		monitorKind := slices.ContainsFunc(sk.Trigger.Kinds, func(k string) bool { return strings.HasPrefix(k, "monitor.") })
		if monitorKind && strings.EqualFold(sk.Trigger.Filters["key"], name) {
			out = append(out, sk.Name)
		}
	}
	return out
}

// monitorSources are what a monitor may look at now: the brain's free
// reads, as server.tool, then the catalog servers' resources, as server
// and URI (monitorSpec.source).
func (c *core) monitorSources() []string {
	var out []string
	for _, t := range c.lentTools() {
		if c.monitorWhy(monitorSpec{Way: wayPoll, Server: t.server, Tool: t.tool}) == "" {
			out = append(out, t.server+"."+t.tool)
		}
	}
	var res []string
	for name := range c.conf().Servers {
		if u := c.pool.get(name); u != nil {
			for _, uri := range u.resourceURIs() {
				res = append(res, monitorSpec{Server: name, Resource: uri}.source())
			}
		}
	}
	sort.Strings(res)
	return append(out, res...)
}

// sourceOf reads a source as monitorSources gives it into s.
func sourceOf(src string, s *monitorSpec) bool {
	src = strings.TrimSpace(src)
	if server, uri, ok := strings.Cut(src, " "); ok {
		s.Server, s.Resource = server, strings.TrimSpace(uri)
		return server != "" && s.Resource != ""
	}
	server, tool, ok := strings.Cut(src, ".")
	s.Server, s.Tool = server, tool
	return ok
}
