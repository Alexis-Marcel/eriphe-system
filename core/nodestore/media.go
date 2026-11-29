package nodestore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
)

// Format 4 → 5, the store's part (nodefile's format5.go is the file's):
// until format 4 a node's files were its media, in the repository
// (files/<id>/med_<32 hex>.<ext>, one commit each). At the start that
// converts a node from an older format, each of its media
//
//  1. is copied into the nodes' files (bytes.go), by its content address:
//     nothing is removed from the repository, files/ stays as it is, and
//     the history keeps it;
//  2. becomes a file node, unless one of its id is there already: its id
//     and title from nodefile.OldMediaOf (the same at every start), a
//     provisional description (« photo de Chemise »), the old node as its
//     origin (opened_by's node), external and archived as the old node is
//     (an external one's title not trusted: its words may be the page's);
//     its front matter names the copy.
//
// The file nodes are committed first, in a commit of their own (author
// Convert), then the old nodes converted, their media:<name> written as
// links to them: a stop between the two finds the file nodes there and
// converts the old nodes alone. A media whose bytes the nodes' files
// refuse (not the type its name says) leaves its node unconverted and
// reported: no link is written to a node that is not made. A media a node
// names that its folder does not hold is reported: its link waits for a
// node of that title. The folder of a node that is no more is copied too,
// and reported: no file node is made without its node's title.

// oldMediaDir is a format-4 node's media folder in the repository.
func oldMediaDir(owner string) string { return path.Join("files", owner) }

// mediaStep is what the conversion makes of the media: the file nodes to
// commit before the converted nodes.
type mediaStep struct {
	changes []change
	stamps  []stamp
	nodes   []indexed
	made    map[string]bool
}

// fileDescription is a file node's provisional description.
func (s *Store) fileDescription(kind, owner string) string {
	if s.opts.FileDescription != nil {
		return s.opts.FileDescription(kind, owner)
	}
	if kind == "pdf" {
		return "document of " + owner
	}
	return "photo of " + owner
}

// mediaNodes makes the file nodes of a node converted from format 4,
// whose bytes in that format are raw4 (om its front matter, converted), into step: each media of its
// folder copied, a file node made for each one exists does not hold. All
// or nothing: a copy refused makes none, and the node is not converted.
func (s *Store) mediaNodes(om nodefile.Meta, raw4 []byte, exists func(id string) bool, now time.Time, step *mediaStep, rep *Report) error {
	entries, err := os.ReadDir(filepath.Join(s.dir, filepath.FromSlash(oldMediaDir(om.ID))))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	present := map[string]bool{}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && nodefile.OldMediaName(e.Name()) {
			present[e.Name()] = true
			names = append(names, e.Name())
		}
	}
	media, err := nodefile.OldMediaOf(raw4, names)
	if err != nil {
		return err
	}
	var made []indexed
	var changes []change
	var lines []string
	for _, kv := range nodefile.KeptAside(raw4) {
		lines = append(lines, fmt.Sprintf("%s: its property %s is kept as %s (format 5 takes its name)", om.ID, kv[0], kv[1]))
	}
	for _, m := range media {
		at := oldMediaDir(om.ID) + "/" + m.Name
		if m.Named {
			lines = append(lines, fmt.Sprintf("%s: media:%s becomes [[%s]]", om.ID, m.Name, m.Title))
		}
		switch {
		case !present[m.Name]:
			lines = append(lines, fmt.Sprintf("%s: media:%s is named but %s is not in the repository: its link waits for a node titled « %s »", om.ID, m.Name, at, m.Title))
			continue
		case exists(m.ID) || step.made[m.ID]:
			lines = append(lines, fmt.Sprintf("%s: %s is file node %s already", om.ID, at, m.ID))
			continue
		}
		stored, kind, size, err := s.copyMedia(at)
		if err != nil {
			return fmt.Errorf("%s: %w; the node stays in its format until the file is mended (it is kept in the repository)", at, err)
		}
		lines = append(lines, fmt.Sprintf("%s: %s copied to nodes-files/%s/%s (%d bytes), kept in the repository", om.ID, at, stored[:2], stored, size))
		origin := &nodefile.Origin{By: nodefile.OpenedEriphe}
		if om.OpenedBy != nil {
			o := *om.OpenedBy
			origin = &o
		}
		origin.Node = om.ID
		n, err := nodefile.New(nodefile.Meta{
			Format: s.format(), ID: m.ID, Title: m.Title, Description: s.fileDescription(m.Kind, om.Title),
			File: stored, FileType: kind, FileSize: size, Created: now.Truncate(time.Second), Archived: om.Archived,
			External: om.External, OpenedBy: origin, // an external node's words may make its title: not trusted
		}, "")
		if err != nil {
			return fmt.Errorf("%s: its file node: %w", at, err)
		}
		raw, err := n.Bytes()
		if err != nil {
			return err
		}
		file := slug(m.Title) + "-" + m.ID + ".md"
		changes = append(changes, change{path: file, data: raw})
		made = append(made, indexed{n, file, raw, Version{N: 1, Author: Convert, At: now}})
		lines = append(lines, fmt.Sprintf("%s: file node %s « %s » made from %s (%s)", om.ID, m.ID, m.Title, at, file))
	}
	for _, x := range made {
		step.made[x.node.Meta.ID] = true
		step.stamps = append(step.stamps, stamp{x.node.Meta.ID, 1})
	}
	step.changes = append(step.changes, changes...)
	step.nodes = append(step.nodes, made...)
	rep.Files = append(rep.Files, lines...)
	return nil
}

// copyMedia copies a format-4 media file of the repository, at its path
// there, into the nodes' files, and gives the copy's name, media type and
// size. The repository's file is only read.
func (s *Store) copyMedia(at string) (string, string, int64, error) {
	f, err := os.Open(filepath.Join(s.dir, filepath.FromSlash(at)))
	if err != nil {
		return "", "", 0, err
	}
	defer f.Close()
	return s.storeFile(f, strings.TrimPrefix(path.Ext(at), "."))
}

// copyOrphanMedia copies into the nodes' files the media of a folder
// files/<id>/ whose node is not in seen (no file holds it): their bytes
// are kept twice, no file node is made.
func (s *Store) copyOrphanMedia(seen map[string]string, rep *Report) {
	dirs, err := os.ReadDir(filepath.Join(s.dir, "files"))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			rep.Files = append(rep.Files, "files/: "+err.Error())
		}
		return
	}
	for _, d := range dirs {
		if !d.IsDir() || seen[d.Name()] != "" {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(s.dir, "files", d.Name()))
		if err != nil {
			rep.Files = append(rep.Files, fmt.Sprintf("files/%s: %v", d.Name(), err))
			continue
		}
		for _, e := range entries {
			if !e.Type().IsRegular() || !nodefile.OldMediaName(e.Name()) {
				continue
			}
			at := oldMediaDir(d.Name()) + "/" + e.Name()
			if stored, _, size, err := s.copyMedia(at); err != nil {
				rep.Files = append(rep.Files, fmt.Sprintf("%s: no node %s, and not copied: %v; kept in the repository", at, d.Name(), err))
			} else {
				rep.Files = append(rep.Files, fmt.Sprintf("%s: no node %s; copied to nodes-files/%s/%s (%d bytes), kept in the repository", at, d.Name(), stored[:2], stored, size))
			}
		}
	}
}
