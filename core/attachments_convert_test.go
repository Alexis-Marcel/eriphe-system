package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// The files of messages kept before #830 in <data>/attachments/ are
// copied once into file nodes, each a part of its message's node; the
// messages name them. The folder and the table stay as they were, and a
// second start converts nothing again.
func TestConvertAttachments(t *testing.T) {
	c := graphCore(t)
	if n, err := c.convertAttachments(); err != nil || n != 0 {
		t.Fatalf("a new install: %d %v", n, err)
	}
	node := mustNode(t, c, nodestore.New{Title: "Chemise bleue"})
	if _, err := c.store.db.Exec(`CREATE TABLE attachments (id TEXT PRIMARY KEY, seq INTEGER NOT NULL, name TEXT NOT NULL,
		type TEXT NOT NULL, size INTEGER NOT NULL, created INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	dir := c.oldAttachmentDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	photo, notes := pngBytes(t), []byte("2 œufs\n")
	old := []struct {
		id, name string
		data     []byte
		node     string
	}{
		{"att_00000000000000000000000000000001", "chemise.png", photo, node},
		{"att_00000000000000000000000000000002", "notes.txt", notes, ""},
		{"att_00000000000000000000000000000003", "page.html", []byte("<html></html>"), ""}, // a type no longer taken
		{"att_00000000000000000000000000000004", "gone.png", nil, ""},                      // its file is gone
	}
	var seqs []int
	for _, o := range old {
		seq, err := c.store.addNodeMessage(roleUser, "voici", "", o.node, true)
		if err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, int(seq))
		c.store.db.Exec(`INSERT INTO attachments (id, seq, name, type, size, created) VALUES (?, ?, ?, ?, ?, 0)`, o.id, seq, o.name, "x", len(o.data))
		if o.data != nil {
			os.WriteFile(filepath.Join(dir, o.id), o.data, 0o600)
		}
	}

	n, err := c.convertAttachments()
	if err != nil || n != 2 {
		t.Fatalf("converted %d, %v", n, err)
	}
	msgs, _ := c.store.messagesAfter(0, 10)
	if len(msgs) != 4 || len(msgs[0].Files) != 1 || len(msgs[1].Files) != 1 || len(msgs[2].Files) != 0 || len(msgs[3].Files) != 0 {
		t.Fatalf("messages: %s", fmtJSON(msgs))
	}
	for i, want := range [][]byte{photo, notes} {
		f := msgs[i].Files[0]
		r, m, err := c.nodes.NodeFile(f.Node)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(r)
		r.Close()
		if !bytes.Equal(got, want) || m.Parent != old[i].node || m.External || m.OpenedBy == nil || m.OpenedBy.Msg != seqs[i] {
			t.Errorf("%s: %+v", old[i].name, m)
		}
	}
	if m := mustMeta(t, c, msgs[0].Files[0].Node); m.Title != "chemise" || m.FileType != "image/png" {
		t.Errorf("the photo's node: %+v", m)
	}

	// Again: nothing more.
	if n, err := c.convertAttachments(); err != nil || n != 0 {
		t.Fatalf("again: %d %v", n, err)
	}
	if msgs, _ := c.store.messagesAfter(0, 10); len(msgs[0].Files) != 1 {
		t.Fatalf("again: %s", fmtJSON(msgs[0]))
	}
	// Nothing deleted: the folder and the table are as they were.
	for _, o := range old {
		raw, err := os.ReadFile(filepath.Join(dir, o.id))
		if o.data == nil {
			if err == nil {
				t.Errorf("%s appeared", o.id)
			}
			continue
		}
		if err != nil || !bytes.Equal(raw, o.data) {
			t.Errorf("%s: %v", o.id, err)
		}
	}
	var rows int
	c.store.db.QueryRow(`SELECT COUNT(*) FROM attachments`).Scan(&rows)
	if rows != len(old) {
		t.Errorf("the table holds %d rows", rows)
	}
}
