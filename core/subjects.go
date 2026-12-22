package main

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The subjects: what the user is brought, one at a time and in order. A
// subject is one thing awaited of them (an answer, a decision, a look), in
// words. It lies over the attention queue (attention.go) and changes nothing
// of it: an item is about one object, on its node, and is lit and sent as
// ever; a subject gathers the items it is about (its refs), may have none,
// and may be about no node.
//
// Two write here: the user's decisions, and whoever keeps the queue (its
// keeper). The user's always win, by code: each subject has a revision, a
// keeper's write names the one it read, and a write made on a revision
// older than the user's last decision is refused (errSubjectDecided). The
// keeper reads the subject again, with what the user said.
//
// The subject in front of the user does not move under their eyes: a
// keeper's change of it is held until their next message, or until another
// subject comes in front.
//
// What is urgent waits for no keeper: an item of weight 5 in no subject
// opens one at once, first. That one leaves with its items.

const subjectsSchema = `CREATE TABLE IF NOT EXISTS subjects (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	title    TEXT NOT NULL,
	awaits   TEXT NOT NULL DEFAULT '',   -- what is awaited of the user, one request
	show     TEXT NOT NULL DEFAULT '',   -- what to show them
	material TEXT NOT NULL DEFAULT '',   -- what it is shown from
	refs     TEXT NOT NULL DEFAULT '[]', -- the attention items and objects it is about
	node     TEXT NOT NULL DEFAULT '',
	weight   INTEGER NOT NULL,
	idea     INTEGER NOT NULL DEFAULT 0, -- a proposal nobody awaits: after what is awaited
	rank     INTEGER NOT NULL DEFAULT 0, -- its place among the open ones, from 1
	state    TEXT NOT NULL,              -- open, done, gone (closed by its keeper) or expired
	author   TEXT NOT NULL,
	created  INTEGER NOT NULL,
	changed  INTEGER NOT NULL,
	expires  INTEGER NOT NULL DEFAULT 0, -- unix: it leaves by itself then; 0 for never
	later    INTEGER NOT NULL DEFAULT 0, -- unix: the user put it off
	rev      INTEGER NOT NULL DEFAULT 1,
	decided  INTEGER NOT NULL DEFAULT 0, -- the revision the user's last decision made
	said     TEXT NOT NULL DEFAULT '',   -- the user's words of that decision
	held     TEXT NOT NULL DEFAULT ''    -- the keeper's change waiting while it is in front
);`

func init() {
	extraSchema = append(extraSchema, subjectsSchema)
	schemaFixes = append(schemaFixes, func(db *sql.DB) error { return addColumn(db, "subjects", "idea", `INTEGER NOT NULL DEFAULT 0`) })
}

// A subject's states.
const (
	subjectOpen    = "open"
	subjectDone    = "done"
	subjectGone    = "gone"
	subjectExpired = "expired"
)

const (
	subjectTitleMax    = 120 // runes
	subjectAwaitsMax   = 300
	subjectShowMax     = 1000
	subjectMaterialMax = 20_000
	subjectRefsMax     = 20

	byCore = "core" // the author of a subject eriphe-core opened itself
)

// subjectFrontKey holds the id of the subject in front of the user.
const subjectFrontKey = "subject_front"

// subjectRow is one.
type subjectRow struct {
	ID       int64     `json:"id"`
	Title    string    `json:"title"`
	Awaits   string    `json:"awaits,omitempty"`
	Show     string    `json:"show,omitempty"`
	Material string    `json:"material,omitempty"`
	Refs     []string  `json:"refs,omitempty"`
	Node     string    `json:"node,omitempty"`
	Weight   int       `json:"weight"`
	Idea     bool      `json:"idea,omitempty"`
	State    string    `json:"state"`
	Author   string    `json:"author"`
	Created  time.Time `json:"created"`
	Changed  time.Time `json:"changed"`
	Expires  time.Time `json:"expires,omitzero"`
	Later    time.Time `json:"later,omitzero"`
	Rev      int64     `json:"rev"`
	Decided  int64     `json:"decided,omitempty"`
	Said     string    `json:"said,omitempty"`

	held string
}

// subjectEdit is what a keeper changes of a subject: what is nil stays.
type subjectEdit struct {
	Title    *string    `json:"title,omitempty"`
	Awaits   *string    `json:"awaits,omitempty"`
	Show     *string    `json:"show,omitempty"`
	Material *string    `json:"material,omitempty"`
	Refs     *[]string  `json:"refs,omitempty"`
	Weight   *int       `json:"weight,omitempty"`
	Expires  *time.Time `json:"expires,omitempty"`
	Close    bool       `json:"close,omitempty"` // it needs nothing more of the user
}

var (
	errNoSubject      = errors.New("no such open subject")
	errSubjectDecided = errors.New("the user decided on this subject since you read it: read it again, their words hold")
)

const subjectCols = `id, title, awaits, show, material, refs, node, weight, idea, state, author, created, changed, expires, later, rev, decided, said, held`

func scanSubject(row interface{ Scan(...any) error }) (subjectRow, error) {
	var s subjectRow
	var refs string
	var created, changed, expires, later int64
	err := row.Scan(&s.ID, &s.Title, &s.Awaits, &s.Show, &s.Material, &refs, &s.Node, &s.Weight, &s.Idea, &s.State, &s.Author,
		&created, &changed, &expires, &later, &s.Rev, &s.Decided, &s.Said, &s.held)
	if err != nil {
		return s, err
	}
	json.Unmarshal([]byte(refs), &s.Refs)
	s.Created, s.Changed = time.Unix(created, 0), time.Unix(changed, 0)
	if expires > 0 {
		s.Expires = time.Unix(expires, 0)
	}
	if later > 0 {
		s.Later = time.Unix(later, 0)
	}
	return s, nil
}

// check trims a subject and tells what is wrong with it.
func (s *subjectRow) check() error {
	s.Title = truncate(oneLine(strings.TrimSpace(s.Title)), subjectTitleMax)
	s.Awaits = truncate(oneLine(strings.TrimSpace(s.Awaits)), subjectAwaitsMax)
	s.Show = truncate(strings.TrimSpace(s.Show), subjectShowMax)
	s.Material = strings.TrimSpace(s.Material)
	switch {
	case s.Title == "":
		return errors.New("a subject has a title")
	case s.Weight < 1 || s.Weight > 5:
		return fmt.Errorf("weight %d: from 1 to 5", s.Weight)
	case len([]rune(s.Material)) > subjectMaterialMax:
		return fmt.Errorf("the material is %d characters at most: refer to the node or the task that holds it", subjectMaterialMax)
	case len(s.Refs) > subjectRefsMax:
		return fmt.Errorf("%d refs at most", subjectRefsMax)
	}
	var refs []string
	for _, r := range s.Refs {
		r = strings.TrimSpace(r)
		if !validSubjectRef(r) {
			return fmt.Errorf("unknown ref %q", truncate(r, 60))
		}
		if !slices.Contains(refs, r) {
			refs = append(refs, r)
		}
	}
	s.Refs = refs
	if len(sceneCards(*s)) > 1 {
		return errors.New("one card: ref at most: each action to approve is a subject of its own, open another one")
	}
	return nil
}

// validSubjectRef tells a ref a subject may have: any an attention item may
// have, kind:id on one line (signal asks no more of its callers).
func validSubjectRef(ref string) bool {
	kind, id, ok := strings.Cut(ref, ":")
	return ok && kind != "" && id != "" && len(ref) <= signalRefMax && !strings.ContainsAny(ref, "\r\n")
}

// openSubject opens a subject, placed by its weight: after those that weigh
// as much. The urgent ones come first, the latest at their head.
func (c *core) openSubject(s subjectRow) (subjectRow, error) {
	if err := s.check(); err != nil {
		return s, err
	}
	if s.Idea {
		s.Weight = min(s.Weight, ideaWeight)
	}
	if s.Node != "" && c.nodes != nil && !c.onGraph(s.Node) {
		return s, fmt.Errorf("no node %s", s.Node)
	}
	c.subjectsMu.Lock()
	defer c.subjectsMu.Unlock()
	return c.insertSubject(s)
}

// insertSubject is openSubject with subjectsMu held, s checked.
func (c *core) insertSubject(s subjectRow) (subjectRow, error) {
	open, err := c.readSubjects()
	if err != nil {
		return s, err
	}
	if n := len(slices.DeleteFunc(slices.Clone(open), func(o subjectRow) bool { return !o.Idea })); s.Idea && n >= ideasMax {
		return s, fmt.Errorf("%d ideas wait already: close one first, or drop this one", n)
	}
	now := time.Now()
	refs, _ := json.Marshal(append([]string{}, s.Refs...))
	var expires int64
	if !s.Expires.IsZero() {
		if !s.Expires.After(now) {
			return s, errors.New("it expires in the past")
		}
		expires = s.Expires.Unix()
	}
	res, err := c.store.db.Exec(`INSERT INTO subjects (title, awaits, show, material, refs, node, weight, idea, state, author, created, changed, expires)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.Title, s.Awaits, s.Show, s.Material, string(refs), s.Node, s.Weight, s.Idea, subjectOpen, s.Author, now.Unix(), now.Unix(), expires)
	if err != nil {
		return s, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return s, err
	}
	at := slices.IndexFunc(open, func(o subjectRow) bool {
		return !o.Later.IsZero() || o.Weight < s.Weight || s.Weight == weightInterrupts
	})
	if at < 0 {
		at = len(open)
	}
	if err := c.rankSubjects(slices.Insert(subjectIDs(open), at, id)); err != nil {
		return s, err
	}
	c.bump()
	return c.subject(id)
}

func subjectIDs(list []subjectRow) []int64 {
	ids := make([]int64, 0, len(list)+1)
	for _, s := range list {
		ids = append(ids, s.ID)
	}
	return ids
}

// rankSubjects writes the order, in one transaction.
func (c *core) rankSubjects(ids []int64) error {
	tx, err := c.store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, id := range ids {
		if _, err := tx.Exec(`UPDATE subjects SET rank = ? WHERE id = ?`, i+1, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// subject reads one, open or not.
func (c *core) subject(id int64) (subjectRow, error) {
	s, err := scanSubject(c.store.db.QueryRow(`SELECT `+subjectCols+` FROM subjects WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return s, errNoSubject
	}
	return s, err
}

// openOne reads an open one.
func (c *core) openOne(id int64) (subjectRow, error) {
	s, err := c.subject(id)
	if err == nil && s.State != subjectOpen {
		return s, errNoSubject
	}
	return s, err
}

// readSubjects are the open subjects in order, those put off last.
func (c *core) readSubjects() ([]subjectRow, error) {
	rows, err := c.store.db.Query(`SELECT `+subjectCols+` FROM subjects WHERE state = ? ORDER BY later > 0, idea, rank, id`, subjectOpen)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []subjectRow{}
	for rows.Next() {
		s, err := scanSubject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// subjectsOpen are the subjects that wait, in order. Those past their time,
// and those eriphe-core opened whose items are all gone, leave here; never
// the one in front.
func (c *core) subjectsOpen() ([]subjectRow, error) {
	c.subjectsMu.Lock()
	defer c.subjectsMu.Unlock()
	all, err := c.readSubjects()
	if err != nil {
		return nil, err
	}
	waits := map[string]bool{}
	for _, it := range c.attentionOpen() {
		waits[it.Ref] = true
	}
	now, front := time.Now(), c.subjectFront()
	out := []subjectRow{}
	for _, s := range all {
		state := ""
		switch {
		case s.ID == front:
		case !s.Expires.IsZero() && !s.Expires.After(now):
			state = subjectExpired
		case s.Author == byCore && !slices.ContainsFunc(s.Refs, func(r string) bool { return waits[r] }):
			state = subjectGone
		}
		if state == "" {
			out = append(out, s)
			continue
		}
		if _, err := c.store.db.Exec(`UPDATE subjects SET state = ?, changed = ?, rev = rev + 1 WHERE id = ?`, state, now.Unix(), s.ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// subjectFront is the subject in front of the user; 0 for none.
func (c *core) subjectFront() int64 {
	id, _ := strconv.ParseInt(c.store.get(subjectFrontKey), 10, 64)
	return id
}

// bringSubject puts a subject in front of the user, 0 for none: what was
// held on the one it takes the place of is applied.
func (c *core) bringSubject(id int64) error {
	c.subjectsMu.Lock()
	defer c.subjectsMu.Unlock()
	if id != 0 {
		if _, err := c.openOne(id); err != nil {
			return err
		}
	}
	was := c.subjectFront()
	if was == id {
		return nil
	}
	if err := c.store.set(subjectFrontKey, strconv.FormatInt(id, 10)); err != nil {
		return err
	}
	c.noteShown(id) // talk.go
	if s, err := c.openOne(id); err == nil && s.Node != "" {
		c.nodesOpened([]string{s.Node}) // seen: what comes next on it may call the user again
	}
	c.bump()
	return c.releaseSubject(was)
}

// userSpoke applies what was held on the subject in front: the user wrote,
// what they see may move.
func (c *core) userSpoke() error {
	c.subjectsMu.Lock()
	defer c.subjectsMu.Unlock()
	front := c.subjectFront()
	err := c.releaseSubject(front)
	c.noteShown(front)
	return err
}

// releaseSubject applies the change held on a subject; subjectsMu held.
func (c *core) releaseSubject(id int64) error {
	if id == 0 {
		return nil
	}
	s, err := c.openOne(id)
	if errors.Is(err, errNoSubject) || err == nil && s.held == "" {
		return nil
	}
	if err != nil {
		return err
	}
	var e subjectEdit
	if err := json.Unmarshal([]byte(s.held), &e); err != nil {
		return err
	}
	return c.writeSubject(s, e)
}

// editSubject is a keeper's change of a subject, made on revision rev. It
// tells whether it is held, the subject being in front of the user.
func (c *core) editSubject(id, rev int64, e subjectEdit) (held bool, err error) {
	c.subjectsMu.Lock()
	defer c.subjectsMu.Unlock()
	s, err := c.openOne(id)
	if errors.Is(err, errNoSubject) && s.Decided > rev {
		return false, errSubjectDecided // the user closed it meanwhile
	}
	if err != nil {
		return false, err
	}
	if s.Decided > rev {
		return false, errSubjectDecided
	}
	if s.held != "" { // over what is held already: one change, the latest of each field
		var was subjectEdit
		if json.Unmarshal([]byte(s.held), &was) == nil {
			e = was.with(e)
		}
	}
	if err := e.apply(&s); err != nil { // refused now, not when it is released
		return false, err
	}
	if s.ID != c.subjectFront() {
		return false, c.saveSubject(s, e.Close)
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return false, err
	}
	_, err = c.store.db.Exec(`UPDATE subjects SET held = ? WHERE id = ?`, string(raw), id)
	return true, err
}

// with is e with what o changes over it.
func (e subjectEdit) with(o subjectEdit) subjectEdit {
	e.Title, e.Awaits, e.Show = cmp.Or(o.Title, e.Title), cmp.Or(o.Awaits, e.Awaits), cmp.Or(o.Show, e.Show)
	e.Material, e.Refs = cmp.Or(o.Material, e.Material), cmp.Or(o.Refs, e.Refs)
	e.Weight, e.Expires = cmp.Or(o.Weight, e.Weight), cmp.Or(o.Expires, e.Expires)
	e.Close = e.Close || o.Close
	return e
}

// apply changes s, and tells what is wrong with the result.
func (e subjectEdit) apply(s *subjectRow) error {
	set(&s.Title, e.Title)
	set(&s.Awaits, e.Awaits)
	set(&s.Show, e.Show)
	set(&s.Material, e.Material)
	set(&s.Refs, e.Refs)
	set(&s.Weight, e.Weight)
	set(&s.Expires, e.Expires)
	if s.Idea {
		s.Weight = min(s.Weight, ideaWeight)
	}
	return s.check()
}

func set[T any](to *T, from *T) {
	if from != nil {
		*to = *from
	}
}

func (c *core) writeSubject(s subjectRow, e subjectEdit) error {
	if err := e.apply(&s); err != nil {
		return err
	}
	return c.saveSubject(s, e.Close)
}

// saveSubject writes a subject changed by its keeper; it is the keeper's
// from then on. One the user put off stays so, unless something new came: it
// weighs more, or is about one more thing.
func (c *core) saveSubject(s subjectRow, closed bool) error {
	was, err := c.subject(s.ID)
	if err != nil {
		return err
	}
	var later int64
	if !s.Later.IsZero() && s.Weight <= was.Weight && !slices.ContainsFunc(s.Refs, func(r string) bool { return !slices.Contains(was.Refs, r) }) {
		later = s.Later.Unix()
	}
	refs, _ := json.Marshal(append([]string{}, s.Refs...))
	var expires int64
	if !s.Expires.IsZero() {
		expires = s.Expires.Unix()
	}
	state := subjectOpen
	if closed {
		state = subjectGone
	}
	_, err = c.store.db.Exec(`UPDATE subjects SET title = ?, awaits = ?, show = ?, material = ?, refs = ?, weight = ?, expires = ?,
			state = ?, author = ?, changed = ?, later = ?, rev = rev + 1, held = '' WHERE id = ?`,
		s.Title, s.Awaits, s.Show, s.Material, string(refs), s.Weight, expires, state, byKeeper, time.Now().Unix(), later, s.ID)
	if err == nil {
		if closed {
			c.settleItems(s.Refs)
		}
		c.bump()
	}
	return err
}

// settleItems takes off the attention queue what a subject closed was
// about; a card or a permission waits for its own yes or no.
func (c *core) settleItems(refs []string) {
	for _, r := range refs {
		if kind, _, _ := strings.Cut(r, ":"); kind != refCard && kind != "perm" {
			c.attentionDone(r)
		}
	}
}

// settleRead marks seen what the conductor read and made no subject of: in
// Flux nobody opens its node, and unseen, what comes on it next would not be
// sent. Called while the conductor is idle: it is done with what it was given.
func (c *core) settleRead() {
	if !c.conducts() {
		return
	}
	open, err := c.subjectsOpen()
	if err != nil {
		return
	}
	for _, it := range c.attentionOpen() {
		if kind, _, _ := strings.Cut(it.Ref, ":"); it.Node == "" || kind == refCard || kind == "perm" ||
			slices.ContainsFunc(open, func(s subjectRow) bool { return s.Node == it.Node || slices.Contains(s.Refs, it.Ref) }) {
			continue
		}
		var unread, read int
		c.store.db.QueryRow(`SELECT COUNT(CASE WHEN read = 0 THEN 1 END), COUNT(CASE WHEN read > 0 THEN 1 END) FROM arrivals WHERE kind = ? AND ref = ?`,
			arrivalAttention, it.Ref).Scan(&unread, &read)
		if unread > 0 || read == 0 {
			continue
		}
		c.store.db.Exec(`UPDATE attention SET seen = ? WHERE ref = ?`, c.nodesOpened([]string{it.Node}), it.Ref)
		c.nodeMoved(it.Node, false)
	}
}

// byKeeper is the author of what the queue's keeper wrote.
const byKeeper = "keeper"

// What the user decides of a subject.
const (
	decideDone     = "done"     // it needs nothing more of them
	decideLater    = "later"    // after the others
	decideAnswered = "answered" // they said what they want: its keeper follows
)

// decideSubject is the user's decision, with their words. It applies at
// once, whatever the keeper is doing, and drops what it had held.
func (c *core) decideSubject(id int64, do, said string) error {
	c.subjectsMu.Lock()
	defer c.subjectsMu.Unlock()
	was, err := c.openOne(id)
	if err != nil {
		return err
	}
	state, later := subjectOpen, int64(0)
	switch do {
	case decideDone:
		state = subjectDone
	case decideLater:
		later = time.Now().Unix()
	case decideAnswered:
	default:
		return fmt.Errorf("a decision is %s, %s or %s", decideDone, decideLater, decideAnswered)
	}
	_, err = c.store.db.Exec(`UPDATE subjects SET state = ?, later = ?, said = ?, changed = ?, rev = rev + 1, decided = rev + 1, held = '' WHERE id = ?`,
		state, later, truncate(strings.TrimSpace(said), subjectShowMax), time.Now().Unix(), id)
	if err == nil {
		if do == decideDone {
			c.settleItems(was.Refs)
		}
		c.bump()
		c.arrive(arrivalDecision, fmt.Sprintf("subject:%d", id), was.Node, fmt.Sprintf("Sur « %s » : %s. Ses mots : %s", was.Title, do, packQuote(cmpOr(strings.TrimSpace(said), "aucun"))))
	}
	return err
}

// orderSubjects puts the open subjects in the order of ids; those it does
// not name follow as they were, but for the urgent ones, which stay first.
func (c *core) orderSubjects(ids []int64) error {
	c.subjectsMu.Lock()
	defer c.subjectsMu.Unlock()
	open, err := c.readSubjects()
	if err != nil {
		return err
	}
	var first, named, rest []int64
	for _, id := range ids {
		if slices.ContainsFunc(open, func(s subjectRow) bool { return s.ID == id }) && !slices.Contains(named, id) {
			named = append(named, id) // one closed meanwhile is no error
		}
	}
	for _, s := range open {
		switch {
		case slices.Contains(named, s.ID):
		case s.Weight == weightInterrupts:
			first = append(first, s.ID)
		default:
			rest = append(rest, s.ID)
		}
	}
	return c.rankSubjects(slices.Concat(first, named, rest))
}

// urgentSubject opens a subject for an urgent item that no open one is
// about: it is first at once, before its keeper reads it.
func (c *core) urgentSubject(it signalIn, why string) {
	c.subjectsMu.Lock()
	defer c.subjectsMu.Unlock()
	open, err := c.readSubjects()
	if err != nil {
		log.Printf("subjects: urgent %s: %v", it.Ref, err)
		return
	}
	if slices.ContainsFunc(open, func(s subjectRow) bool { return slices.Contains(s.Refs, it.Ref) }) {
		return
	}
	s := subjectRow{Title: why, Show: it.Say, Refs: []string{it.Ref}, Node: it.Node, Weight: weightInterrupts, Author: byCore}
	if err = s.check(); err == nil {
		_, err = c.insertSubject(s)
	}
	if err != nil {
		log.Printf("subjects: urgent %s: %v", it.Ref, err)
	}
}
