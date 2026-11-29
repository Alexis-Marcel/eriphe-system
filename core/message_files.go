package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// The files of a message (#830): what the user adds to a message in the
// workspace (a photo, a screenshot, a PDF, a text, a recording, a video)
// becomes a file node on arrival, as any file of the graph: its bytes in
// the nodes' files (nodestore.CreateFile), outside git, in the backup.
// Said in a node, the file node is a part of it (its parent, and its
// origin: the user, in that node); said at the home, it stands alone
// until the brain opens the subject and puts it there. The brain is told
// of each by a line of the message ([fichier joint : nœud …]) and reads it
// with node_read, as any node; a tool that takes a file is given its id
// (tool_files.go).
//
// What code keeps:
//   - a file is taken for what its bytes are (nodestore.FileExt), never
//     for the type the browser sent; a text only under a text's name;
//   - every file is checked before the first is kept: one refused, none
//     is, and the message is not sent;
//   - the user's own file is theirs, as their message: its node is not
//     external, its title trusted. A file that came from a source the user
//     did not vouch for (external) makes an external node: reading it, or
//     passing it to a tool, taints as reading any external node does;
//   - its name is kept for its title only: no folders, no invisible
//     characters, not too long.

const (
	maxAttached     = 5        // per message
	maxAttachedSize = 20 << 20 // per file
	maxFileName     = 120
)

const messageFilesSchema = `
CREATE TABLE IF NOT EXISTS message_files (
  seq INTEGER NOT NULL, node TEXT NOT NULL, name TEXT NOT NULL, type TEXT NOT NULL, size INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS message_files_seq ON message_files (seq);
`

func init() { extraSchema = append(extraSchema, messageFilesSchema) }

// MessageFile is a file of one of my messages: the file node that carries
// it, and its name, type and size as they were sent.
type MessageFile struct {
	Node string `json:"node"`
	Name string `json:"name"`
	Type string `json:"type"`
	Size int64  `json:"size"`
	Seq  int    `json:"-"` // the message it belongs to
}

// errFile is a file refused for what it is: the message says why, to me.
type errFile struct{ key, name string }

func (e errFile) Error() string { return e.key + ": " + e.name }

// textExts are the names a text is taken under, with the extension it is
// stored as.
var textExts = map[string]string{".txt": "txt", ".md": "md", ".markdown": "md", ".csv": "txt"}

// messageFileExt is the extension a file of a message is stored under,
// from its first bytes and its name, or false when it is not taken.
func messageFileExt(name string, head []byte) (string, bool) {
	ext, err := nodestore.FileExt(head, name)
	if err != nil {
		return "", false
	}
	if ext == "txt" || ext == "md" {
		ext, ok := textExts[strings.ToLower(filepath.Ext(name))]
		return ext, ok
	}
	return ext, true
}

// cleanFileName keeps a file's name for its title only: no folders, no
// invisible characters, not too long.
func cleanFileName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, `\`, "/"))
	name = strings.Map(func(r rune) rune {
		if invisible(r) || r == '\n' || r == '\r' || r == '\t' {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if r := []rune(name); len(r) > maxFileName {
		name = string(r[:maxFileName])
	}
	if name == "" || name == "." || name == "/" {
		name = "file"
	}
	return name
}

// fileTitle is a file node's title from the file's name, its extension
// left out: words a [[link]] can name; fallback when none are left.
func fileTitle(name, fallback string) string {
	base := strings.TrimSuffix(filepath.Base(strings.TrimSpace(name)), filepath.Ext(name))
	base = strings.Map(func(r rune) rune {
		if strings.ContainsRune("[]|#^\\\r\n\t", r) {
			return ' '
		}
		return r
	}, base)
	base = strings.Join(strings.Fields(base), " ")
	if base == "" || base == "." {
		base = fallback
	}
	return truncate(base, nodefile.TitleMax-4)
}

// incomingFile is a file of a message, checked, not kept yet.
type incomingFile struct {
	name, ext string
	size      int64
	open      func() (io.ReadCloser, error)
}

// checkMessageFiles checks the files of a message about to be sent, all
// of them, before any is kept.
func checkMessageFiles(files []*multipart.FileHeader) ([]incomingFile, error) {
	if len(files) > maxAttached {
		return nil, errFile{key: "chat.file.many"}
	}
	var out []incomingFile
	for _, fh := range files {
		name := cleanFileName(fh.Filename)
		if fh.Size > maxAttachedSize {
			return nil, errFile{key: "chat.file.toobig", name: name}
		}
		if fh.Size == 0 {
			return nil, errFile{key: "chat.file.empty", name: name}
		}
		f, err := fh.Open()
		if err != nil {
			return nil, err
		}
		head := make([]byte, 512)
		n, _ := io.ReadFull(f, head)
		ext, ok := messageFileExt(name, head[:n])
		if ok && (ext == "txt" || ext == "md") {
			// A text is UTF-8 throughout, as the nodes' files check it: a
			// bad byte refuses it here, before anything is kept.
			f.Seek(0, io.SeekStart)
			data, err := io.ReadAll(io.LimitReader(f, maxAttachedSize+1))
			ok = err == nil && utf8.Valid(data) && !bytes.ContainsRune(data, 0)
		}
		f.Close()
		if !ok {
			return nil, errFile{key: "chat.file.type", name: name}
		}
		out = append(out, incomingFile{name: name, ext: ext, size: fh.Size,
			open: func() (io.ReadCloser, error) { return fh.Open() }})
	}
	return out, nil
}

// keepMessageFiles makes a file node of each file of a message said in
// node ("" for the home): a part of that node, the user's own unless
// external. On an error, the file nodes already made are archived, as
// the user's (a node is never deleted).
func (c *core) keepMessageFiles(files []incomingFile, node string, external bool) ([]MessageFile, error) {
	if len(files) == 0 {
		return nil, nil
	}
	if c.nodes == nil {
		return nil, errFile{key: "chat.file.nograph"}
	}
	lang := c.userLang()
	var out []MessageFile
	fail := func(err error) ([]MessageFile, error) {
		c.archiveMessageFiles(out)
		return nil, err
	}
	for _, f := range files {
		r, err := f.open()
		if err != nil {
			return fail(err)
		}
		title := c.nodes.FreeTitle(fileTitle(f.name, tr(lang, "file.untitled")))
		d, err := c.nodes.CreateFile(nodestore.New{Title: title, Parent: node,
			Description: fmt.Sprintf(tr(lang, "file.description.sent"), c.conf().User),
			External:    external, TitleTrusted: !external,
			OpenedBy: &nodefile.Origin{By: nodefile.OpenedUser, Node: node}, Author: byUser}, r, f.ext)
		r.Close()
		if err != nil {
			log.Printf("message file %q: %v", f.name, err)
			return fail(errFile{key: "chat.file.type", name: f.name})
		}
		m := d.Node.Meta
		out = append(out, MessageFile{Node: m.ID, Name: f.name, Type: m.FileType, Size: m.FileSize})
		log.Printf("message file %s (%s) kept as file node %s", m.FileType, humanSize(m.FileSize), m.ID)
	}
	return out, nil
}

// archiveMessageFiles archives the file nodes of a message the user
// withdrew, or that could not be sent: their gesture, never a deletion.
func (c *core) archiveMessageFiles(files []MessageFile) {
	for _, f := range files {
		if err := c.archiveNode(context.Background(), f.Node, byUser); err != nil {
			log.Printf("message file %s: archiving: %v", f.Node, err)
		}
	}
}

// addUserMessage adds my message with its files, at once: the brain never
// sees the message without them. node is the node it is said to
// (node_turn.go), "" for the home.
func (s *Store) addUserMessage(text string, files []MessageFile, node string) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO messages (time, role, text, delivered, node) VALUES (?, ?, ?, 0, ?)`, time.Now().Unix(), roleUser, text, node)
	if err != nil {
		return 0, err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, f := range files {
		if err := addMessageFile(tx, int(seq), f); err != nil {
			return 0, err
		}
	}
	return seq, tx.Commit()
}

// addMessageFile records that message seq carries file node f.
func addMessageFile(q querier, seq int, f MessageFile) error {
	_, err := q.Exec(`INSERT INTO message_files (seq, node, name, type, size) VALUES (?, ?, ?, ?, ?)`, seq, f.Node, f.Name, f.Type, f.Size)
	return err
}

// withFiles fills in the files of the messages.
func (s *Store) withFiles(msgs []Message) error {
	if len(msgs) == 0 {
		return nil
	}
	rows, err := s.db.Query(`SELECT seq, node, name, type, size FROM message_files WHERE seq BETWEEN ? AND ? ORDER BY seq, rowid`,
		msgs[0].Seq, msgs[len(msgs)-1].Seq)
	if err != nil {
		return err
	}
	defer rows.Close()
	bySeq := map[int][]MessageFile{}
	for rows.Next() {
		var f MessageFile
		if err := rows.Scan(&f.Seq, &f.Node, &f.Name, &f.Type, &f.Size); err != nil {
			return err
		}
		bySeq[f.Seq] = append(bySeq[f.Seq], f)
	}
	for i := range msgs {
		msgs[i].Files = bySeq[msgs[i].Seq]
	}
	return rows.Err()
}

// fileLines are what the brain is told of a message's files: each file
// node, to read with node_read. A file of an external source is not
// named: its name may be someone else's words.
func (c *core) fileLines(files []MessageFile) string {
	var b strings.Builder
	for _, f := range files {
		if c.fileNodeExternal(f.Node) {
			fmt.Fprintf(&b, "\n[fichier joint : nœud %s, extérieur, %s, %s — node_read le lit]", f.Node, f.Type, humanSize(f.Size))
			continue
		}
		fmt.Fprintf(&b, "\n[fichier joint : nœud %s %q, %s, %s — node_read le lit]", f.Node, f.Name, f.Type, humanSize(f.Size))
	}
	return b.String()
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d B", n)
}
