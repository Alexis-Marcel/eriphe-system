package main

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
)

// A skill's trigger: what makes it run by itself (skill_runs.go). Its
// SKILL.md says it in its front matter, next to name and description:
//
//	when: monitor.new                        an event kind (event_journal.go)
//	when: monitor.received key=getout        with filters: the event's key, or a payload field
//	when: monitor.failed, monitor.recovered key=getout-prod   several kinds, the same filters
//	when: time weekdays 08:00                at times of day (rule_schedule.go's schedules)
//	when: time daily 06:00; user.returned away_minutes>=180
//	                                         both: a schedule, then by ; events (and their filters)
//	when: user.returned away_minutes>=180    a payload number compared: >= or <=
//	every: 15m                               batch: at most one task per period, with every event since
//	node: k3x9m2p7qa                         a standing node its runs work in (the view's: mails,
//	                                         a production app); without it, a node of each run's own
//
// Any skill, triggered or not, may also declare what it uses (skillUses):
//
//	model: haiku                             the agent its tasks run with (Settings → Agents)
//	tools: [mail, calendar]                  the catalog servers its tasks are lent
//	permissions: [mail.create_draft, agenda.create_event sam@example.org]
//	                                         the tools On approval it uses without asking, each in
//	                                         one account (permissions.go): every task that follows it
//	repos: [owner/name]                      its repositories: a run's steps may borrow them
//	                                         (node_steps.go), run_task lends the one (task_launch.go)
//
// Each is checked when the skill is added: a version with a bad trigger is
// refused. The user approves them with the rest of the skill, as one
// version: changing a trigger is a new version, read with its diff.

const (
	whenTime      = "time"
	minSkillEvery = 5 * time.Minute
	maxSkillEvery = 24 * time.Hour
	maxSkillTools = 10
	maxWhenKinds  = 5
)

// skillTrigger is a skill's parsed trigger.
type skillTrigger struct {
	Kind     string            // an event kind (the first), or whenTime
	Kinds    []string          // every event kind it runs on
	Filters  map[string]string // key=…, or a payload field=value
	Bounds   []filterBound     // a payload number compared: field>=n, field<=n
	Schedule *recurrence       // its times, alone (whenTime) or besides its events
	At       string            // the schedule as written, without time
	When     string            // as written
	Every    time.Duration     // 0: at once
	Urgent   string            // the fixed text of an urgent run (skill_cards.go)
	Node     string            // the standing node its runs work in; "" for a node of each run's own (skill_runs.go)
}

// skillUses is what a skill declares it uses, triggered or not: its runs'
// resources and agent, run_task's defaults when the brain names it
// (task_launch.go). The user approves them with the rest of the version.
type skillUses struct {
	Model string
	Tools []string // catalog servers
	Repos []string // owner/name
	// Permissions: "server.tool account" (permissions.go); the user approves
	// them with the version, for every task that follows it.
	Permissions []string
}

// parseSkillUses reads a front matter's model, tools and repos.
func parseSkillUses(model, tools, repos string) (skillUses, error) {
	u := skillUses{Model: strings.TrimSpace(model), Tools: frontList(tools)}
	if len(u.Tools) > maxSkillTools {
		return u, skillErr("skills.err.tools", tools)
	}
	for _, t := range u.Tools {
		if !serverName.MatchString(t) {
			return u, skillErr("skills.err.tools", t)
		}
	}
	for _, r := range frontList(repos) {
		repo := repoOf(r)
		if repo == "" {
			return u, skillErr("skills.err.repos", r)
		}
		if !slices.ContainsFunc(u.Repos, func(x string) bool { return strings.EqualFold(x, repo) }) {
			u.Repos = append(u.Repos, repo)
		}
	}
	if len(u.Repos) > maxSkillTools {
		return u, skillErr("skills.err.repos", repos)
	}
	return u, nil
}

// skillPermissionRe is a permission as a SKILL.md writes it: one tool, never a
// server nor a glob, and its account after a space.
var skillPermissionRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}\.[A-Za-z0-9_./-]{1,128}( [^\s,\[\]]{1,128}( [^\s,\[\]]{1,128}){0,5})?$`)

// parseSkillPermissions reads a front matter's permissions: a list in
// brackets, or a line each (lines).
func parseSkillPermissions(raw string, lines []string) ([]string, error) {
	if len(lines) == 0 {
		lines = strings.Split(strings.Trim(strings.TrimSpace(raw), "[]"), ",")
	}
	var out []string
	for _, l := range lines {
		p := strings.Join(strings.Fields(strings.Trim(strings.TrimSpace(l), `"'`)), " ")
		switch {
		case p == "" || slices.Contains(out, p):
		case !skillPermissionRe.MatchString(p):
			return nil, skillErr("skills.err.permissions", p)
		default:
			out = append(out, p)
		}
	}
	if len(out) > permissionsMax {
		return nil, skillErr("skills.err.permissions", raw)
	}
	return out, nil
}

// Text says what a skill uses in words, "" for nothing.
func (u skillUses) Text(lang string) string {
	var parts []string
	if u.Model != "" {
		parts = append(parts, fmt.Sprintf(tr(lang, "skills.uses.model"), u.Model))
	}
	if len(u.Tools) > 0 {
		parts = append(parts, fmt.Sprintf(tr(lang, "skills.uses.tools"), strings.Join(u.Tools, ", ")))
	}
	if len(u.Permissions) > 0 {
		parts = append(parts, fmt.Sprintf(tr(lang, "skills.uses.permissions"), strings.Join(u.Permissions, ", ")))
	}
	if len(u.Repos) > 0 {
		parts = append(parts, fmt.Sprintf(tr(lang, "skills.uses.repos"), strings.Join(u.Repos, ", ")))
	}
	return strings.Join(parts, " · ")
}

// filterBound is a filter on a number of the event's payload.
type filterBound struct {
	Field string
	Min   bool // >=; <= otherwise
	N     float64
}

var (
	skillEveryRe  = regexp.MustCompile(`^(\d{1,4})\s*(m|min|h|d|j)$`)
	filterFieldRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)
	boundRe       = regexp.MustCompile(`^([a-z][a-z0-9_]{0,30})(>=|<=)(-?\d{1,9}(?:\.\d{1,6})?)$`)
)

// splitWhen cuts a when into its schedule and its events: "time …; kinds
// filters". A when that is not both, as a schedule holding ; is, stays whole.
func splitWhen(when string) (at, events string) {
	first, rest, ok := strings.Cut(when, ";")
	first, rest = strings.TrimSpace(first), strings.TrimSpace(rest)
	if !ok || strings.Contains(rest, ";") {
		return "", when
	}
	words := strings.Fields(first)
	next := strings.Fields(rest)
	if len(words) == 0 || words[0] != whenTime || len(next) == 0 || next[0] == whenTime || !strings.Contains(next[0], ".") {
		return "", when
	}
	return strings.TrimSpace(strings.TrimPrefix(first, whenTime)), rest
}

// parseSkillTrigger reads a manifest's trigger keys; nil when it has none.
// Its other keys need it: a skill without when runs only when someone
// follows it.
func parseSkillTrigger(m skillManifest) (*skillTrigger, error) {
	if m.When == "" {
		for k, v := range map[string]string{"every": m.Every, "urgent": m.Urgent, "node": m.Node} {
			if v != "" {
				return nil, skillErr("skills.err.nowhen", k)
			}
		}
		return nil, nil
	}
	st := &skillTrigger{When: m.When}
	at, events := splitWhen(m.When)
	if at != "" {
		r, err := parseSchedule(at)
		if err != nil {
			return nil, skillErr("skills.err.when", m.When)
		}
		st.Schedule, st.At = &r, at
	}
	words := strings.Fields(events)
	if words[0] != whenTime {
		// The event kinds come first, by commas or spaces, then the filters.
		var kinds []string
		for len(words) > 0 && !strings.Contains(words[0], "=") {
			for _, k := range strings.Split(words[0], ",") {
				if k != "" && !slices.Contains(kinds, k) {
					kinds = append(kinds, k)
				}
			}
			words = words[1:]
		}
		if len(kinds) == 0 || len(kinds) > maxWhenKinds {
			return nil, skillErr("skills.err.when", m.When)
		}
		words = append([]string{kinds[0]}, words...)
		st.Kinds = kinds
	}
	st.Kind = words[0]
	switch {
	case st.Kind == whenTime:
		r, err := parseSchedule(strings.Join(words[1:], " "))
		if err != nil {
			return nil, skillErr("skills.err.when", m.When)
		}
		st.Schedule, st.At = &r, strings.Join(words[1:], " ")
	case slices.ContainsFunc(st.Kinds, func(k string) bool { return !eventKindRe.MatchString(k) || k == whenTime }):
		return nil, skillErr("skills.err.when", m.When)
	default:
		for _, w := range words[1:] {
			if b := boundRe.FindStringSubmatch(w); b != nil {
				n, _ := strconv.ParseFloat(b[3], 64)
				st.Bounds = append(st.Bounds, filterBound{Field: b[1], Min: b[2] == ">=", N: n})
				continue
			}
			k, v, ok := strings.Cut(w, "=")
			if !ok || !filterFieldRe.MatchString(k) || v == "" {
				return nil, skillErr("skills.err.when", m.When)
			}
			if st.Filters == nil {
				st.Filters = map[string]string{}
			}
			st.Filters[k] = v
		}
	}
	if m.Every != "" {
		d, err := parseSkillEvery(m.Every)
		if err != nil || st.Kind == whenTime {
			return nil, skillErr("skills.err.every", m.Every)
		}
		st.Every = d
	}
	if u := strings.TrimSpace(m.Urgent); u != "" {
		if utf8.RuneCountInString(u) > urgentTextMax || urlRe2.MatchString(u) {
			return nil, skillErr("skills.err.urgent", u)
		}
		st.Urgent = u
	}
	if s := strings.TrimSpace(m.Node); s != "" {
		if !nodefile.IDOK(s) {
			return nil, skillErr("skills.err.node", s)
		}
		st.Node = s
	}
	return st, nil
}

// parseSkillEvery reads 15m, 2h, 1d (or 1j), between 5 minutes and a day.
func parseSkillEvery(s string) (time.Duration, error) {
	m := skillEveryRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(s)))
	if m == nil {
		return 0, fmt.Errorf("every %q: a number and m, h or d", s)
	}
	n, _ := strconv.Atoi(m[1])
	d := time.Duration(n) * time.Minute
	switch m[2] {
	case "h":
		d = time.Duration(n) * time.Hour
	case "d", "j":
		d = time.Duration(n) * 24 * time.Hour
	}
	if d < minSkillEvery || d > maxSkillEvery {
		return 0, fmt.Errorf("every %q: between 5m and 1d", s)
	}
	return d, nil
}

// frontList reads a front matter list: [a, b], a, b, or its indented lines
// (parseSkillMD has joined them with spaces).
func frontList(s string) []string {
	s = strings.Trim(strings.TrimSpace(s), "[]")
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		if f = strings.Trim(strings.TrimSpace(f), `"'`); f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// matches tells whether an event fires the trigger.
func (st *skillTrigger) matches(e journalEvent) bool {
	if st.Kind == whenTime || !slices.Contains(st.Kinds, e.Kind) {
		return false
	}
	for k, want := range st.Filters {
		got := e.Key
		if k != "key" {
			v, ok := e.Payload[k]
			if !ok {
				return false
			}
			got = fmt.Sprint(v)
		}
		if !strings.EqualFold(got, want) {
			return false
		}
	}
	for _, b := range st.Bounds {
		v, ok := e.Payload[b.Field]
		if !ok {
			return false
		}
		n, err := strconv.ParseFloat(fmt.Sprint(v), 64)
		if err != nil || (b.Min && n < b.N) || (!b.Min && n > b.N) {
			return false
		}
	}
	return true
}

// Text says the trigger in words, for the skill's page and its card.
func (st *skillTrigger) Text(lang string) string {
	var parts []string
	if st.Schedule != nil {
		parts = append(parts, fmt.Sprintf(tr(lang, "skills.trigger.time"), st.At))
	}
	if st.Kind != whenTime {
		_, events := splitWhen(st.When)
		parts = append(parts, fmt.Sprintf(tr(lang, "skills.trigger.event"), events))
	}
	if st.Every > 0 {
		parts = append(parts, fmt.Sprintf(tr(lang, "skills.trigger.every"), span(st.Every)))
	}
	if st.Node != "" {
		parts = append(parts, fmt.Sprintf(tr(lang, "skills.trigger.node"), st.Node))
	}
	if st.Urgent != "" {
		parts = append(parts, fmt.Sprintf(tr(lang, "skills.trigger.urgent"), st.Urgent))
	}
	return strings.Join(parts, " · ")
}
