// Package nodestore keeps the graph's nodes: markdown files in a git
// repository (go-git, no git binary), and an index for what must be fast
// (nodes.db, SQLite). The files are the truth; the index is rebuilt from
// them when it is lost. The file format is package nodefile's
// (docs/node-format.md).
//
//   - A node is <slug>-<id>.md, flat at the repository's root, its media
//     in files/<id>/. The slug is frozen at creation: a new title changes
//     the file's front matter, not its name.
//   - Its trace is not versioned: a plain file, <id>.trace.md, appended
//     to in a folder beside the repository (<repository>-trace), its
//     oldest part moved to <id>.trace.1.md past MaxTraceFile (trace.go).
//   - Every write is one commit, with its author (brain, task:<id>,
//     user…), but code's write of the values a page's lines follow: the
//     file is written, the values go in the node's next version, or in a
//     daily one, author readings (values.go). A node's write makes a new version; the index keeps each
//     version's commit hash, so history is never asked of git by path. A
//     write carries the hash of the version it was made on (expect): a
//     stale one is refused (ErrConflict), never written over.
//   - An author's write goes through nodefile's author API: code's fields
//     (marks, external, title_trusted) are kept, and a write that changes
//     them is refused. Secrets are refused by the filter the store is
//     given (Options.Refuse).
//   - The title of an external node may be someone else's words, unless
//     it is trusted (title_trusted): written while the node was not
//     external, or by a writer that vouched for it (nodefile's
//     VouchTitle: the user, an author not tainted). Each write settles
//     it (settleTitle): fail-closed, a title written on an external node
//     by a writer that did not vouch is not trusted. Not trusted, it is
//     shown as it is and marked so (TitleExternal), never replaced.
//   - At start, the files are compared to the index: a file changed
//     outside Eriphe is committed as a version of its own (author
//     "outside"), reindexed and reported.
//   - Nodes are the user's notes and are never lost. No code removes the
//     repository, a node's file, its trace (but a trace's oldest part past
//     MaxTraceFile) or its history (no prune, reset nor force; Pack packs the
//     objects a branch reaches, as git gc without prune); a node
//     is only archived, by the user or on their yes. A file of an older
//     format is converted at start in a version of its own (author
//     "convert"), the old one kept in the history and read converted; a
//     file of a newer format stops the store, untouched
//     (nodefile.Upgrade). The index may be rebuilt from the files at any
//     time. The guard test core/nodes_guard_test.go holds the rule.
package nodestore

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	git "github.com/go-git/go-git/v5"
	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
	_ "modernc.org/sqlite"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
)

// Limits of a node: its file's bytes, its trace.
const (
	MaxBytes = 512 << 10
	// MaxTrace is the most bytes one append to a trace adds.
	MaxTrace = 256 << 10
	// MaxTraceFile is the most bytes of a trace's file: past it, the
	// file becomes its older part, <id>.trace.1.md, the one before
	// dropped.
	MaxTraceFile = 2 << 20
)

// Outside is the author of a version made from a file changed outside
// Eriphe, found at start.
const Outside = "outside"

// Convert is the author of a version made at start by converting a file
// of an older format into today's.
const Convert = "convert"

var (
	// ErrConflict: the write was made on a version that is no longer the
	// last one.
	ErrConflict = errors.New("the node changed since the version this write was made on")
	// ErrNotFound: no node has this id.
	ErrNotFound = errors.New("no such node")
	// ErrArchived: an archived node is not written any more.
	ErrArchived = errors.New("the node is archived")
	// ErrCycle: a node never goes under itself, nor under a node below it.
	ErrCycle = errors.New("a node cannot go under itself")
)

// Options are a store's.
type Options struct {
	// Refuse tells why a text an author writes is refused (a secret, say);
	// nil when it is not. nil: nothing is refused.
	Refuse func(text string) error
	// Now is the clock; time.Now by default.
	Now func() time.Time
	// NewID makes a node's id; random by default.
	NewID func() string
	// Snapshots give what code kept outside a format-2 file for its blocks
	// (their sources' last values, their items' notes): a file converted
	// at start writes them in its page (nodefile.ConversionsWith). nil:
	// none. Called from several goroutines.
	Snapshots nodefile.Snapshots
	// MaxBytes is the largest file PutBytes takes; 0: DefaultMaxBytes.
	MaxBytes int64
	// FileDescription is the description of a file node a format-4
	// node's media becomes at its conversion (media.go), in the user's
	// language: kind is image or pdf, owner the node's title. nil: an
	// English one.
	FileDescription func(kind, owner string) string

	// conversions are the file format's (nodefile.Conversions by
	// default); a test gives its own.
	conversions []nodefile.Conversion
	// atStart are the conversions of the files converted at start: with
	// the snapshots (a version of the history is converted without).
	atStart []nodefile.Conversion
}

// What changed of a node, as Watch tells it.
const (
	ChangedDoc   = "doc"   // a new version of its file
	ChangedTrace = "trace" // its trace grew
	// ChangedLinked: the nodes that link to it, or sit under it, changed
	// (one of them was written, moved, archived): what counts them reads
	// it again.
	ChangedLinked = "linked"
)

// Change is a node that changed, and what of it.
type Change struct {
	ID   string
	What string // ChangedDoc or ChangedTrace
}

// Store is the graph's nodes.
type Store struct {
	dir    string // the repository
	traces string // the traces' folder, beside it
	files  string // the files' bytes, beside it (bytes.go)
	db     *sql.DB
	repo   *git.Repository
	opts   Options

	// One write at a time: the repository's worktree is not shared. A
	// read of the repository waits for a write.
	mu sync.RWMutex
	// One append to the traces at a time: a file moved to its older part
	// is never appended to meanwhile.
	traceMu sync.Mutex
	// One stored file placed at a time: one in place is never written
	// over.
	filesMu sync.Mutex

	watch func(Change) // Watch's
}

// Watch calls fn after each change of a node, the store's lock held: fn
// must not call the store. One watcher; nil stops it.
func (s *Store) Watch(fn func(Change)) {
	s.mu.Lock()
	s.watch = fn
	s.mu.Unlock()
}

// changed tells the watcher, the lock held.
func (s *Store) changed(what string, ids ...string) {
	if s.watch == nil {
		return
	}
	for _, id := range ids {
		s.watch(Change{ID: id, What: what})
	}
}

// Report is what a start found.
type Report struct {
	Rebuilt bool // the index was made again from the files
	// OldSchema is the older schema the index was at, made again at
	// today's (Rebuilt); 0 when it was not.
	OldSchema int
	Behind    bool     // the index was behind the repository: its versions were read again from the log
	Changed   []string // nodes whose file was changed outside Eriphe
	Gone      []string // nodes whose file was removed outside Eriphe
	Broken    []string // files that do not read as a node: "<file>: <why>"
	// Converted are the nodes whose file was of an older format,
	// converted to today's in a version of their own (author Convert).
	Converted []string
	// Files say what the conversion to format 5 did with the media of
	// format 4 (media.go), a line each: a media copied into the nodes'
	// files, a file node made, a media left.
	Files []string
}

// Version is one of a node's versions.
type Version struct {
	N      int
	Hash   string // the commit that made it
	Author string
	At     time.Time
}

// Doc is a node as read: its file at a version.
type Doc struct {
	Node    *nodefile.Node
	Raw     []byte
	File    string
	Version Version // the version read
	Last    int     // the last version's n
}

// Summary is what the index holds of a node.
type Summary struct {
	ID          string
	File        string
	Title       string
	Description string // what it is about, one line (nodefile's Meta.Description)
	FileType    string // the media type of the file it carries (format 5's file_type), "" for a note
	Parent      string
	Created     time.Time
	Updated     time.Time
	Done        time.Time
	Archived    time.Time
	External    bool
	// TitleTrusted: external, its title is not someone else's words
	// (nodefile's Meta.TitleTrusted).
	TitleTrusted bool
	// OpenedBy is who wanted it (nodefile's Meta.OpenedBy.By): "" when
	// not known.
	OpenedBy string
	Version  int
	Links    []string // the nodes it links to: its text's [[links]], resolved, and its front matter's
}

// Unasked tells a node the user did not ask for: opened by a skill or
// after an event (nodefile.Origin.Unasked).
func (x Summary) Unasked() bool { return nodefile.UnaskedBy(x.OpenedBy) }

// TitleExternal tells whether its title may be someone else's words: an
// external node's, not trusted.
func (x Summary) TitleExternal() bool { return x.External && !x.TitleTrusted }

// Open opens the store: the repository in dir, the index at index (kept
// outside dir), the traces in dir's sibling <dir>-trace, the files'
// bytes in <dir>-files. The index is
// made from the files when it is missing; the files changed outside
// Eriphe are committed and reported.
func Open(dir, index string, opts Options) (*Store, Report, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.NewID == nil {
		opts.NewID = randomID
	}
	opts.atStart = opts.conversions
	if opts.conversions == nil {
		opts.conversions = nodefile.Conversions()
		opts.atStart = nodefile.ConversionsWith(opts.Snapshots)
	}
	if rel, err := filepath.Rel(dir, index); err == nil && !strings.HasPrefix(rel, "..") {
		return nil, Report{}, errors.New("the index is kept outside the repository")
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, Report{}, fmt.Errorf("repository: %w", err)
	}
	if err := checkRepo(repo); err != nil {
		return nil, Report{}, fmt.Errorf("repository %s: %w; put it back from a backup (nodes-<day>.bundle: git clone it) and keep the broken one aside", dir, err)
	}
	traces := filepath.Clean(dir) + "-trace"
	files := filepath.Clean(dir) + "-files"
	for _, d := range []string{filepath.Dir(index), traces, files} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, Report{}, err
		}
	}
	db, fresh, old, err := openIndex(index)
	if err != nil {
		return nil, Report{}, fmt.Errorf("index: %w", err)
	}
	s := &Store{dir: dir, traces: traces, files: files, db: db, repo: repo, opts: opts}
	rep, err := s.reconcile(fresh)
	rep.OldSchema = old
	if err != nil {
		db.Close()
		return nil, rep, err
	}
	return s, rep, nil
}

// Close closes the index.
func (s *Store) Close() error { return s.db.Close() }

// format is the file format the store writes: the one after its last
// conversion.
func (s *Store) format() int { return len(s.opts.conversions) + 1 }

// upgrade brings a file to the store's format, in memory.
func (s *Store) upgrade(raw []byte) ([]byte, error) {
	return nodefile.Upgrade(raw, s.opts.conversions)
}

// parse reads a node's file, in today's format: one of an older format
// (a version from before a conversion) is converted in memory first. A
// file in today's format is parsed once.
func (s *Store) parse(raw []byte) (*nodefile.Node, []byte, error) {
	if n, err := nodefile.Parse(raw); err == nil && n.Meta.Format == s.format() {
		return n, raw, nil
	}
	raw, err := s.upgrade(raw)
	if err != nil {
		return nil, nil, err
	}
	n, err := nodefile.Parse(raw)
	return n, raw, err
}

// randomID is a new node's id: 10 letters and digits.
func randomID() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 10)
	rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

// NewID is an id no node has yet, for a node to create later with it
// (New.ID): a card shows what its yes creates.
func (s *Store) NewID() string {
	id := s.opts.NewID()
	for range 8 {
		if _, err := s.summary(id); errors.Is(err, ErrNotFound) {
			break
		}
		id = s.opts.NewID()
	}
	return id // Create says so if it is taken
}

// slug is a file name's part from a title: lowercase ASCII letters and
// digits, words joined by a dash, 40 characters at most.
func slug(title string) string {
	t := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	folded, _, _ := transform.String(t, strings.ToLower(title))
	var b strings.Builder
	dash := false
	for _, r := range folded {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
			if b.Len() >= 40 {
				break
			}
			continue
		}
		dash = true
	}
	if b.Len() == 0 {
		return "node"
	}
	return strings.TrimRight(b.String(), "-")
}

// New is a node to create.
type New struct {
	ID          string // its id when it was given beforehand (a card that shows it); a new one when empty
	Title       string
	Parent      string
	Links       []string
	Description string
	Tags        []string // its tags, # left out (nodefile.TagsKey)
	Body        string   // the author's: text and blocks, short forms accepted
	External    bool     // code's: it holds someone else's words, and so do its blocks
	// TitleTrusted: its maker stands for its title even when External
	// (the user approved it on a card that showed it).
	TitleTrusted bool
	// OpenedBy: who opened it, as code knows it (nodefile.Origin).
	OpenedBy *nodefile.Origin
	Author   string
}

// Create makes a node: its file, its first version.
func (s *Store) Create(nw New) (*Doc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.prepare(nw)
	if err != nil {
		return nil, err
	}
	file := slug(n.Meta.Title) + "-" + n.Meta.ID + ".md"
	return s.save(n, file, nil, nw.Author, "create")
}

// Check tells whether Create would make the node, and makes nothing: a
// card that shows a node before it exists is never one that cannot be
// answered yes.
func (s *Store) Check(nw New) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.prepare(nw)
	if err != nil {
		return err
	}
	raw, err := n.Bytes()
	if err != nil {
		return err
	}
	if len(raw) > MaxBytes {
		return fmt.Errorf("a node is %d KiB at most, this one would be %d KiB", MaxBytes>>10, len(raw)>>10)
	}
	return nil
}

// prepare checks a node to create and builds it.
func (s *Store) prepare(nw New) (*nodefile.Node, error) {
	if err := s.refuse(nw.Title, nw.Description, nw.Body); err != nil {
		return nil, err
	}
	if nw.Parent != "" {
		if _, err := s.summary(nw.Parent); err != nil {
			return nil, fmt.Errorf("parent %s: %w", nw.Parent, err)
		}
	}
	for _, l := range nw.Links {
		if _, err := s.summary(l); err != nil {
			return nil, fmt.Errorf("link %s: %w", l, err)
		}
	}
	id := nw.ID
	if id == "" {
		id = s.opts.NewID()
	} else if !nodefile.IDOK(id) {
		return nil, fmt.Errorf("id %q: lowercase letters and digits, 32 at most", id)
	}
	if _, err := s.summary(id); err == nil {
		return nil, fmt.Errorf("id %s is taken", id)
	}
	now := s.opts.Now().Truncate(time.Second)
	n, err := nodefile.New(nodefile.Meta{
		ID: id, Title: strings.TrimSpace(nw.Title), Parent: nw.Parent, Links: nw.Links,
		Description: nw.Description, Created: now, External: nw.External, OpenedBy: nw.OpenedBy,
	}, "")
	if err != nil {
		return nil, err
	}
	if len(nw.Tags) > 0 {
		if err := n.Meta.SetProp(nodefile.TagsKey, nw.Tags); err != nil {
			return nil, err
		}
	}
	if err := n.AuthorBody(nw.Body); err != nil {
		return nil, err
	}
	if nw.TitleTrusted {
		n.VouchTitle()
	}
	return n, nil
}

// change applies fn to a node's last version and writes it, when expect
// names that version (an author's write always names one).
func (s *Store) change(id, expect, author, op string, fn func(*nodefile.Node) error) (*Doc, error) {
	cur, err := s.read(id, 0)
	if err != nil {
		return nil, err
	}
	if !cur.Node.Meta.Archived.IsZero() {
		return nil, fmt.Errorf("%s: %w", id, ErrArchived)
	}
	if expect == "" {
		return nil, errors.New("expect is needed: the hash of the version this write was made on")
	}
	if expect != cur.Version.Hash && !s.onlyCodeSince(cur, expect) {
		return nil, fmt.Errorf("%w: written on %s, the last version is v%d (%s)", ErrConflict, short(expect), cur.Version.N, short(cur.Version.Hash))
	}
	n, err := nodefile.Parse(cur.Raw)
	if err != nil {
		return nil, err
	}
	if err := fn(n); err != nil {
		return nil, err
	}
	if err := s.keepHeard(cur, expect, n); err != nil {
		return nil, err
	}
	if err := n.Validate(); err != nil {
		return nil, err
	}
	return s.save(n, cur.File, cur, author, op)
}

// Change is code's write of a node: fn changes its last version, which
// expect names, as code does what no author may (a block's or the
// node's external, its title or description). The node's id, parent, creation,
// done and archived are never changed this way. The store's filter runs
// over the node written.
func (s *Store) Change(id, expect, author string, fn func(*nodefile.Node) error) (*Doc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.change(id, expect, author, "change", s.keepPlace(fn))
}

// ChangeLast is Change on the node's last version, whichever it is: for
// a change that checks itself what it changes (a line found by its text,
// refused when it is gone), so it needs no version.
func (s *Store) ChangeLast(id, author string, fn func(*nodefile.Node) error) (*Doc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.read(id, 0)
	if err != nil {
		return nil, err
	}
	return s.change(id, cur.Version.Hash, author, "change", s.keepPlace(fn))
}

// keepPlace is fn, refused when it changes the node's id, parent,
// creation, done or archived, then the store's filter over what it
// wrote.
func (s *Store) keepPlace(fn func(*nodefile.Node) error) func(*nodefile.Node) error {
	return func(n *nodefile.Node) error {
		was := n.Meta
		if err := fn(n); err != nil {
			return err
		}
		m := n.Meta
		if m.ID != was.ID || m.Parent != was.Parent || !m.Created.Equal(was.Created) || !m.Done.Equal(was.Done) || !m.Archived.Equal(was.Archived) {
			return errors.New("a node's id, parent, creation, done and archived are not changed by a write")
		}
		if m.File != was.File || m.FileType != was.FileType || m.FileSize != was.FileSize {
			return errors.New("a node's file is changed by SetFile only")
		}
		raw, err := n.Bytes()
		if err != nil {
			return err
		}
		return s.refuse(string(raw))
	}
}

// onlyCodeSince tells whether a node's versions since the one whose hash
// is expect changed only code's fields (the user's marks, external): a
// write made on that version then applies on the last one, code's fields
// kept.
func (s *Store) onlyCodeSince(cur *Doc, expect string) bool {
	var n int
	if s.db.QueryRow(`SELECT n FROM node_versions WHERE id = ? AND hash = ?`, cur.Node.Meta.ID, expect).Scan(&n) != nil || n >= cur.Version.N {
		return false
	}
	// The versions compared, not the file: values code wrote since the
	// last one (values.go) are no author's.
	was, err := s.nodeAt(expect, cur.File)
	if err != nil {
		return false
	}
	last, err := s.nodeAt(cur.Version.Hash, cur.File)
	if err != nil {
		return false
	}
	a, err1 := was.AuthorBytes()
	b, err2 := last.AuthorBytes()
	return err1 == nil && err2 == nil && bytes.Equal(a, b)
}

func short(hash string) string {
	if len(hash) > 10 {
		return hash[:10]
	}
	return hash
}

// save writes a node as its next version, prev its last (nil for a new
// node), and indexes it. A node alike prev is not written again.
func (s *Store) save(n *nodefile.Node, file string, prev *Doc, author, op string) (*Doc, error) {
	if strings.TrimSpace(author) == "" {
		return nil, errors.New("a write has an author")
	}
	var was *nodefile.Node
	if prev != nil {
		was = prev.Node
	}
	settleTitle(n, was)
	n.Meta.Format = s.format()
	raw, err := n.Bytes()
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxBytes {
		return nil, fmt.Errorf("a node is %d KiB at most, this one would be %d KiB", MaxBytes>>10, len(raw)>>10)
	}
	if prev != nil && string(raw) == string(prev.Raw) {
		return prev, nil
	}
	num := 1
	if prev != nil {
		num = prev.Last + 1
	}
	now := s.opts.Now()
	hash, err := s.commit(fmt.Sprintf("%s %s: %s", op, n.Meta.ID, n.Meta.Title), author, now,
		[]change{{path: file, data: raw}}, []stamp{{n.Meta.ID, num}})
	if err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	v := Version{N: num, Hash: hash, Author: author, At: now}
	if err := s.indexVersions(now, []indexed{{n, file, raw, v}}); err != nil {
		return nil, err
	}
	s.changed(ChangedDoc, n.Meta.ID)
	return &Doc{Node: n, Raw: raw, File: file, Version: v, Last: num}, nil
}

// settleTitle sets whether a node's title is trusted, as it is written
// over prev (nil for a new node): never said of a node not external; a
// title its writer vouched for is trusted; one unchanged keeps what it
// was (trusted when written before the node was external); any other,
// written on an external node, may be someone else's words.
func settleTitle(n, prev *nodefile.Node) {
	m := &n.Meta
	switch {
	case !m.External:
		m.TitleTrusted = false
	case n.TitleVouched():
		m.TitleTrusted = true
	case prev != nil && prev.Meta.Title == m.Title:
		m.TitleTrusted = !prev.Meta.External || prev.Meta.TitleTrusted
	default:
		m.TitleTrusted = false
	}
}

// indexed is a node version to index.
type indexed struct {
	node *nodefile.Node
	file string
	raw  []byte
	v    Version
}

// indexVersions indexes node versions just committed, in one transaction.
func (s *Store) indexVersions(now time.Time, xs []indexed) error {
	if len(xs) == 0 {
		return nil
	}
	tx, err := begin(s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	near := map[string]bool{} // the nodes each one linked or sat under, before and after
	for _, x := range xs {
		neighbours(tx, x.node.Meta.ID, near)
		if err := s.indexNode(tx, x.node, x.file, x.raw, x.v.N, now); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO node_versions (id, n, hash, author, at) VALUES (?, ?, ?, ?, ?)`,
			x.node.Meta.ID, x.v.N, x.v.Hash, x.v.Author, x.v.At.Unix()); err != nil {
			return err
		}
		// Its values code wrote are in this version (values.go).
		if _, err := tx.Exec(`DELETE FROM node_pending WHERE id = ?`, x.node.Meta.ID); err != nil {
			return err
		}
	}
	if err := setIndexed(tx, xs[len(xs)-1].v.Hash); err != nil {
		return err
	}
	// A node that got a title others' text links: their links resolve.
	linked, err := resolveRefs(tx)
	if err != nil {
		return err
	}
	for _, x := range xs { // after: its text's links resolved
		neighbours(tx, x.node.Meta.ID, near)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.changed(ChangedDoc, linked...)
	for _, x := range xs {
		delete(near, x.node.Meta.ID) // told as written
	}
	s.changed(ChangedLinked, slices.Sorted(maps.Keys(near))...)
	return nil
}

// setIndexed keeps the last commit the index holds (meta.head): a start
// that finds the repository further replays the log (reconcile).
func setIndexed(tx execer, hash string) error {
	_, err := tx.Exec(`INSERT OR REPLACE INTO meta (key, value) VALUES ('head', ?)`, hash)
	return err
}

// refuse runs the store's filter over what an author writes.
func (s *Store) refuse(parts ...string) error {
	if s.opts.Refuse == nil {
		return nil
	}
	if err := s.opts.Refuse(strings.Join(parts, "\n")); err != nil {
		return fmt.Errorf("refused: %w", err)
	}
	return nil
}

// Read reads a node at a version: n, 0 for the last one.
func (s *Store) Read(id string, version int) (*Doc, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.read(id, version)
}

func (s *Store) read(id string, version int) (*Doc, error) {
	sum, err := s.summary(id)
	if err != nil {
		return nil, err
	}
	n := version
	if n == 0 {
		n = sum.Version
	}
	if n < 0 || n > sum.Version {
		return nil, fmt.Errorf("%s has versions 1 to %d, not %d", id, sum.Version, version)
	}
	var v Version
	var at int64
	err = s.db.QueryRow(`SELECT n, hash, author, at FROM node_versions WHERE id = ? AND n = ?`, id, n).Scan(&v.N, &v.Hash, &v.Author, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%s: version %d is not in the index", id, n)
	}
	if err != nil {
		return nil, err
	}
	v.At = time.Unix(at, 0)
	var raw []byte
	if version == 0 {
		raw, err = os.ReadFile(filepath.Join(s.dir, sum.File))
	} else {
		raw, err = s.fileAt(v.Hash, sum.File)
	}
	if err != nil {
		return nil, err
	}
	// A version from before a conversion reads in today's format.
	node, raw, err := s.parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", sum.File, err)
	}
	return &Doc{Node: node, Raw: raw, File: sum.File, Version: v, Last: sum.Version}, nil
}

// Versions are a node's versions, the first first.
func (s *Store) Versions(id string) ([]Version, error) {
	rows, err := s.db.Query(`SELECT n, hash, author, at FROM node_versions WHERE id = ? ORDER BY n`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Version
	for rows.Next() {
		var v Version
		var at int64
		if err := rows.Scan(&v.N, &v.Hash, &v.Author, &at); err != nil {
			return nil, err
		}
		v.At = time.Unix(at, 0)
		out = append(out, v)
	}
	return out, rows.Err()
}

// Archive archives a node and, in the same commit, every node below it
// not archived yet. Archived nodes leave the graph and stay findable.
func (s *Store) Archive(id, author string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(author) == "" {
		return errors.New("a write has an author")
	}
	ids, err := s.below(id)
	if err != nil {
		return err
	}
	now := s.opts.Now().Truncate(time.Second)
	var changes []change
	var stamps []stamp
	var xs []indexed
	for _, nid := range ids {
		cur, err := s.read(nid, 0)
		if err != nil {
			return err
		}
		if !cur.Node.Meta.Archived.IsZero() {
			continue
		}
		cur.Node.Meta.Archived = now
		raw, err := cur.Node.Bytes()
		if err != nil {
			return err
		}
		changes = append(changes, change{path: cur.File, data: raw})
		stamps = append(stamps, stamp{nid, cur.Last + 1})
		xs = append(xs, indexed{cur.Node, cur.File, raw, Version{N: cur.Last + 1, Author: author, At: now}})
	}
	if len(changes) == 0 {
		return nil
	}
	hash, err := s.commit(fmt.Sprintf("archive %s", id), author, now, changes, stamps)
	if err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	for i := range xs {
		xs[i].v.Hash = hash
	}
	if err := s.indexVersions(now, xs); err != nil {
		return err
	}
	for _, x := range xs {
		s.changed(ChangedDoc, x.node.Meta.ID)
	}
	return nil
}

// Children are a node's children, archived ones included, the oldest
// first.
func (s *Store) Children(id string) ([]Summary, error) { return s.children(id) }

func (s *Store) children(id string) ([]Summary, error) {
	return s.summaries(`WHERE parent = ? ORDER BY created, id`, id)
}

// Find finds nodes by words of their title, description, tags or content, the
// best first, each with its best passages; archived ones only when asked.
func (s *Store) Find(query string, archived bool, limit int) ([]Found, error) {
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}
	return s.Select(Query{Words: query, Archived: archived, Limit: limit})
}

// Get is what the index holds of a node.
func (s *Store) Get(id string) (Summary, error) { return s.summary(id) }

func (s *Store) summary(id string) (Summary, error) {
	xs, err := s.summaries(`WHERE n.id = ?`, id)
	if err != nil {
		return Summary{}, err
	}
	if len(xs) == 0 {
		return Summary{}, fmt.Errorf("%s: %w", id, ErrNotFound)
	}
	return xs[0], nil
}

func (s *Store) summaries(where string, args ...any) ([]Summary, error) {
	rows, err := s.db.Query(`SELECT n.id, n.file, n.title, n.description, n.file_type, n.parent, n.created, n.updated,
		n.done, n.archived, n.external, n.title_trusted, n.opened_by, n.version,
		(SELECT group_concat(t, ' ') FROM (SELECT l.target AS t FROM node_links l WHERE l.id = n.id
		  UNION SELECT r.target FROM node_refs r WHERE r.id = n.id AND r.target != '' AND r.target != n.id)) FROM nodes n `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Summary
	for rows.Next() {
		var x Summary
		var created, updated, done, archived int64
		var links sql.NullString
		if err := rows.Scan(&x.ID, &x.File, &x.Title, &x.Description, &x.FileType, &x.Parent, &created, &updated,
			&done, &archived, &x.External, &x.TitleTrusted, &x.OpenedBy, &x.Version, &links); err != nil {
			return nil, err
		}
		x.Links = strings.Fields(links.String)
		x.Created, x.Updated, x.Done, x.Archived = time.Unix(created, 0), time.Unix(updated, 0), timeOr0(done), timeOr0(archived)
		out = append(out, x)
	}
	return out, rows.Err()
}
