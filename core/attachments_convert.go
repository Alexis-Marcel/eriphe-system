package main

import (
	"database/sql"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// Before #830, the files of a message were kept apart, in
// <data>/attachments/ and core.db's attachments table, in no backup.
// Each is copied once into a file node, as a message's file is made today
// (message_files.go): a part of the message's node, its origin the user,
// external when the message came through a channel the user did not
// trust. The message is given its file node (message_files), so the
// conversation names it. Nothing is deleted: the folder and the table are
// left as they are, read no more; a file the nodes' files refuse stays
// there, and the log says so. This is the only code that reads them.

// attachmentsConvertedKey is the kv key of the last attachment converted
// (its rowid): a restart goes on from there, never twice.
const attachmentsConvertedKey = "attachments.converted"

var oldAttachmentID = regexp.MustCompile(`^att_[0-9a-f]{32}$`)

// convertAttachments copies the files of the attachments table into file
// nodes, from where it stopped; it gives how many it made.
func (c *core) convertAttachments() (int, error) {
	if c.nodes == nil {
		return 0, nil
	}
	var table string
	if err := c.store.db.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'attachments'`).Scan(&table); err == sql.ErrNoRows {
		return 0, nil // a new install: nothing to convert
	} else if err != nil {
		return 0, err
	}
	last, _ := strconv.ParseInt(c.store.get(attachmentsConvertedKey), 10, 64)
	type old struct {
		row            int64
		id, name, node string
		seq            int
		messageKnown   bool
	}
	rows, err := c.store.db.Query(`SELECT a.rowid, a.id, a.seq, a.name, COALESCE(m.node, ''), m.seq IS NOT NULL
		FROM attachments a LEFT JOIN messages m ON m.seq = a.seq WHERE a.rowid > ? ORDER BY a.rowid`, last)
	if err != nil {
		return 0, err
	}
	var todo []old
	for rows.Next() {
		var o old
		if err := rows.Scan(&o.row, &o.id, &o.seq, &o.name, &o.node, &o.messageKnown); err != nil {
			rows.Close()
			return 0, err
		}
		todo = append(todo, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	made := 0
	for _, o := range todo {
		f, err := c.convertAttachment(o.id, o.name, o.node, o.seq, o.messageKnown)
		switch {
		case err != nil:
			log.Printf("attachments: %s (%q) left in %s: %v", o.id, o.name, c.oldAttachmentDir(), err)
		case o.messageKnown:
			if err := addMessageFile(c.store.db, o.seq, f); err != nil {
				return made, err
			}
			fallthrough
		default:
			made++
			log.Printf("attachments: %s (%q) copied into file node %s", o.id, o.name, f.Node)
		}
		if err := c.store.set(attachmentsConvertedKey, strconv.FormatInt(o.row, 10)); err != nil {
			return made, err
		}
	}
	return made, nil
}

// oldAttachmentDir is where the files of the messages were kept before
// #830.
func (c *core) oldAttachmentDir() string { return filepath.Join(c.store.dir, "attachments") }

// convertAttachment copies one old attachment into a file node.
func (c *core) convertAttachment(id, name, node string, seq int, messageKnown bool) (MessageFile, error) {
	if !oldAttachmentID.MatchString(id) {
		return MessageFile{}, fmt.Errorf("not an attachment's id")
	}
	path := filepath.Join(c.oldAttachmentDir(), id)
	head, err := readHead(path)
	if err != nil {
		return MessageFile{}, err
	}
	name = cleanFileName(name)
	ext, ok := messageFileExt(name, head)
	if !ok {
		return MessageFile{}, fmt.Errorf("a type the nodes' files do not take")
	}
	if node != "" {
		if sum, err := c.nodes.Get(node); err != nil || !sum.Archived.IsZero() {
			node = "" // its node is gone or archived: the file stands alone
		}
	}
	external := messageKnown && c.fromUntrusted(seq)
	r, err := os.Open(path)
	if err != nil {
		return MessageFile{}, err
	}
	defer r.Close()
	lang := c.userLang()
	d, err := c.nodes.CreateFile(nodestore.New{Title: c.nodes.FreeTitle(fileTitle(name, tr(lang, "file.untitled"))), Parent: node,
		Description: fmt.Sprintf(tr(lang, "file.description.sent"), c.conf().User),
		External:    external, TitleTrusted: !external,
		OpenedBy: &nodefile.Origin{By: nodefile.OpenedUser, Node: node, Msg: seq}, Author: byUser}, r, ext)
	if err != nil {
		return MessageFile{}, err
	}
	m := d.Node.Meta
	return MessageFile{Node: m.ID, Name: name, Type: m.FileType, Size: m.FileSize, Seq: seq}, nil
}

// readHead is a file's first 512 bytes, what its type is sniffed from.
func readHead(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, err
	}
	return head[:n], nil
}
