package nodestore

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
)

// A node may carry one file (nodefile's file.go): its bytes in the nodes'
// files (bytes.go), its name, type and size in its front matter, written
// by code only, here. Replacing it writes another name: the node's
// history keeps the names it carried, and the bytes are never deleted.

// ErrNoFile: the node carries no file.
var ErrNoFile = errors.New("the node carries no file")

// ErrFileMissing: the file a node names is not in the nodes' files (a
// name written by hand, a folder put back without it). Reported, never a
// crash: the node still reads.
var ErrFileMissing = errors.New("the node's file is not in the nodes' files")

// storeFile puts r, a file of type ext, in the nodes' files, and gives its
// name, media type and size.
func (s *Store) storeFile(r io.Reader, ext string) (name, kind string, size int64, err error) {
	if name, err = s.PutBytes(r, ext); err != nil {
		return "", "", 0, err
	}
	f, size, err := s.OpenBytes(name)
	if err != nil {
		return "", "", 0, err
	}
	f.Close()
	return name, nodefile.FileType(name), size, nil
}

// carry writes a stored file in a node's front matter.
func carry(m *nodefile.Meta, name, kind string, size int64) {
	m.File, m.FileType, m.FileSize = name, kind, size
}

// CreateFile makes a node that carries a file: r, of the type ext says
// (one of BytesExts), is stored first (bytes.go), then the node made as
// Create makes it, its front matter naming the file.
func (s *Store) CreateFile(nw New, r io.Reader, ext string) (*Doc, error) {
	name, kind, size, err := s.storeFile(r, ext)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.prepare(nw)
	if err != nil {
		return nil, err
	}
	carry(&n.Meta, name, kind, size)
	file := slug(n.Meta.Title) + "-" + n.Meta.ID + ".md"
	return s.save(n, file, nil, nw.Author, "create")
}

// SetFile replaces the file node id carries (or gives it one) with r, of
// the type ext says, on its version expect: a new version whose front
// matter names the new file, marked external when external (the new
// content may be someone else's; never unmarked). The file it carried
// stays in the nodes' files, named by the versions before.
func (s *Store) SetFile(id, expect, author string, r io.Reader, ext string, external bool) (*Doc, error) {
	name, kind, size, err := s.storeFile(r, ext)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.change(id, expect, author, "file", func(n *nodefile.Node) error {
		carry(&n.Meta, name, kind, size)
		if external {
			n.Meta.External = true
		}
		return nil
	})
}

// NodeFile opens the file node id carries at its last version, to be read
// as a stream (and sought), with its front matter (its name, type and
// size). ErrNoFile when it carries none, ErrFileMissing when its bytes are
// not in the nodes' files. The caller closes it.
func (s *Store) NodeFile(id string) (io.ReadSeekCloser, nodefile.Meta, error) {
	d, err := s.Read(id, 0)
	if err != nil {
		return nil, nodefile.Meta{}, err
	}
	m := d.Node.Meta
	if m.File == "" {
		return nil, m, fmt.Errorf("%s: %w", id, ErrNoFile)
	}
	f, _, err := s.OpenBytes(m.File)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, m, fmt.Errorf("%s: %w (%s)", id, ErrFileMissing, m.File)
	}
	if err != nil {
		return nil, m, err
	}
	return f, m, nil
}

// FreeTitle is base, or base with « 2 », « 3 »… when a node has that
// title already: a file node a link names by its title opens that one.
func (s *Store) FreeTitle(base string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	base = strings.TrimSpace(base)
	for n := 1; ; n++ {
		t := base
		if n > 1 {
			t = fmt.Sprintf("%s %d", base, n)
		}
		if id, err := byTitleKey(s.db, nodefile.LinkKey(t), ""); err != nil || id == "" {
			return t
		}
	}
}
