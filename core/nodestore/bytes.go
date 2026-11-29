package nodestore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
)

// The nodes' files: the bytes a node may carry (an image, a PDF, a text,
// a recording, a video), kept outside the repository in the folder beside
// it, <dir>-files (nodes-files/), each under its content address:
// <first 2 hex>/<sha256>.<ext>. go-git reads whole blobs in memory and
// the nightly bundle copies the whole repository: large bytes stay out of
// it. A file is immutable and never deleted: there is no removal, and
// putting bytes already there gives the same name, the file untouched.
// Written and read as streams, never whole in memory.

// DefaultMaxBytes is the largest file the store takes when
// Options.MaxBytes is not set: 500 MiB.
const DefaultMaxBytes int64 = 500 << 20

// BytesExts are the extensions a stored file may have (nodefile's).
var BytesExts = nodefile.FileExts

// ValidBytesName tells whether name is a stored file's name: its SHA-256
// in hex, its extension (nodefile.ValidFileName).
func ValidBytesName(name string) bool { return nodefile.ValidFileName(name) }

// ErrTooLarge: the stream is past the store's limit (Options.MaxBytes).
var ErrTooLarge = errors.New("the file is too large")

// bytesPath is a stored file's path, from its name (checked first).
func (s *Store) bytesPath(name string) string {
	return filepath.Join(s.files, name[:2], name)
}

// maxBytes is the largest file the store takes.
func (s *Store) maxBytes() int64 {
	if s.opts.MaxBytes > 0 {
		return s.opts.MaxBytes
	}
	return DefaultMaxBytes
}

// MaxFileBytes is the largest file the store takes (Options.MaxBytes,
// DefaultMaxBytes when not set): a put said to be larger is refused
// before its first byte.
func (s *Store) MaxFileBytes() int64 { return s.maxBytes() }

// PutBytes stores the stream r, a file of the type ext says (one of
// BytesExts), and gives its name. The type is read from its first bytes
// and must agree with ext (txt and md are both UTF-8 text; mp4, m4a and
// mov are all ISO media files); an SVG is refused, as is anything else.
// r is read once, through a temporary file in the files' folder hashed as
// it is written; past the limit it is refused. The file then takes its
// content address, unless it is there already: the same bytes give the
// same name, the file in place untouched. A refused or failed put leaves
// no temporary file.
func (s *Store) PutBytes(r io.Reader, ext string) (string, error) {
	head := make([]byte, 512)
	n, err := io.ReadFull(r, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}
	head = head[:n]
	kind, err := sniffBytes(head)
	if err != nil {
		return "", err
	}
	if !kindTakes(kind, ext) {
		return "", fmt.Errorf("the file reads as %s, not %s", kind, ext)
	}
	tmp, err := os.CreateTemp(s.files, ".put-*.tmp")
	if err != nil {
		return "", err
	}
	name, err := s.putTemp(tmp, io.MultiReader(bytes.NewReader(head), r), kind, ext)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = s.placeBytes(tmp.Name(), name)
	}
	os.Remove(tmp.Name())
	if err != nil {
		return "", err
	}
	return name, nil
}

// putTemp writes r into tmp, hashed as it goes, and gives the file's name.
func (s *Store) putTemp(tmp *os.File, r io.Reader, kind, ext string) (string, error) {
	sum := sha256.New()
	var w io.Writer = io.MultiWriter(tmp, sum)
	var text *utf8Check
	if kind == kindText {
		text = &utf8Check{}
		w = io.MultiWriter(w, text)
	}
	max := s.maxBytes()
	n, err := io.Copy(w, io.LimitReader(r, max+1))
	if err != nil {
		return "", err
	}
	if n > max {
		return "", fmt.Errorf("%w: past %d MiB", ErrTooLarge, max>>20)
	}
	if text != nil {
		if err := text.end(); err != nil {
			return "", err
		}
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)) + "." + ext, nil
}

// placeBytes gives the temporary file tmp its content address, name's,
// unless a file is there already: the same bytes. Under the files' lock,
// so a file in place is never written over.
func (s *Store) placeBytes(tmp, name string) error {
	path := s.bytesPath(name)
	s.filesMu.Lock()
	defer s.filesMu.Unlock()
	if _, err := os.Lstat(path); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// OpenBytes opens a stored file by its name, to be read as a stream (and
// sought, for a range), and gives its size. The caller closes it.
func (s *Store) OpenBytes(name string) (io.ReadSeekCloser, int64, error) {
	if !ValidBytesName(name) {
		return nil, 0, fmt.Errorf("%q is not a file's name", name)
	}
	f, err := os.Open(s.bytesPath(name))
	if err != nil {
		return nil, 0, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, fi.Size(), nil
}

// The kinds sniffBytes tells: an extension, or one of these, which more
// than one extension shares.
const (
	kindText = "text"      // txt, md
	kindISO  = "iso media" // mp4, m4a, mov
)

// kindTakes tells whether a file of kind may be stored as ext.
func kindTakes(kind, ext string) bool {
	switch kind {
	case kindText:
		return ext == "txt" || ext == "md"
	case kindISO:
		return ext == "mp4" || ext == "m4a" || ext == "mov"
	}
	return kind == ext
}

// FileExt is the extension a file is stored under (one of BytesExts),
// from its first bytes (up to 512) and, where they do not tell, its name:
// a text is md for a .md or .markdown name, else txt; an ISO media file
// is m4a or mov by its name or its brand, else mp4. An error for what
// the store does not take (PutBytes still checks the whole file).
func FileExt(head []byte, name string) (string, error) {
	kind, err := sniffBytes(head)
	if err != nil {
		return "", err
	}
	ext := strings.ToLower(filepath.Ext(name))
	switch kind {
	case kindText:
		if ext == ".md" || ext == ".markdown" {
			return "md", nil
		}
		return "txt", nil
	case kindISO:
		brand := ""
		if len(head) >= 12 && string(head[4:8]) == "ftyp" {
			brand = string(head[8:12])
		}
		switch {
		case ext == ".m4a" || brand == "M4A ":
			return "m4a", nil
		case ext == ".mov" || brand == "qt  ":
			return "mov", nil
		}
		return "mp4", nil
	}
	return kind, nil
}

// sniffBytes tells a file's kind from its first bytes (up to 512): an
// error for an empty file, an SVG and any type not taken.
func sniffBytes(h []byte) (string, error) {
	at := func(off int, magic string) bool {
		return len(h) >= off+len(magic) && string(h[off:off+len(magic)]) == magic
	}
	switch {
	case len(h) == 0:
		return "", errors.New("the file is empty")
	case at(0, "\x89PNG\r\n\x1a\n"):
		return "png", nil
	case at(0, "\xff\xd8\xff"):
		return "jpg", nil
	case at(0, "GIF87a"), at(0, "GIF89a"):
		return "gif", nil
	case at(0, "RIFF") && at(8, "WEBP"):
		return "webp", nil
	case at(0, "RIFF") && at(8, "WAVE"):
		return "wav", nil
	case at(0, "%PDF-"):
		return "pdf", nil
	case at(0, "OggS"):
		return "ogg", nil
	case at(0, "ID3"), mp3Frame(h):
		return "mp3", nil
	case at(4, "ftyp"), at(4, "moov"), at(4, "mdat"), at(4, "wide"):
		return kindISO, nil
	case at(0, "\x1a\x45\xdf\xa3"):
		// EBML: WebM says so in its header; another Matroska is not taken.
		if bytes.Contains(h, []byte("webm")) {
			return "webm", nil
		}
		return "", errors.New("a Matroska file that is not WebM is not taken")
	}
	if isText(h) {
		if looksSVG(h) {
			return "", errors.New("an SVG file is not taken")
		}
		return kindText, nil
	}
	return "", errors.New("the file's type is not taken")
}

// mp3Frame tells an MPEG audio frame header (no ID3 tag before it): the
// frame sync, a version and a layer that are not reserved.
func mp3Frame(h []byte) bool {
	return len(h) >= 3 && h[0] == 0xff && h[1]&0xe0 == 0xe0 &&
		(h[1]>>3)&3 != 1 && (h[1]>>1)&3 != 0 && h[2]>>4 != 0xf
}

// isText tells UTF-8 text without NUL: the head may end inside a rune.
func isText(h []byte) bool {
	if bytes.IndexByte(h, 0) >= 0 {
		return false
	}
	for i := 0; i < utf8.UTFMax && len(h) > 0 && !utf8.Valid(h); i++ {
		h = h[:len(h)-1]
	}
	return len(h) > 0 && utf8.Valid(h)
}

// looksSVG tells a text that is SVG, or XML that may be: markup from its
// first character (after a BOM and spaces) that is XML or names <svg. A
// note that mentions <svg in its words is text.
func looksSVG(h []byte) bool {
	t := strings.ToLower(strings.TrimLeft(strings.TrimPrefix(string(h), "\ufeff"), " \t\r\n"))
	return strings.HasPrefix(t, "<?xml") || strings.HasPrefix(t, "<") && strings.Contains(t, "<svg")
}

// utf8Check checks a stream is UTF-8 without NUL, across its writes,
// without a copy of them: a rune cut between two writes waits in buf.
type utf8Check struct {
	buf [utf8.UTFMax]byte
	n   int
}

var errNotUTF8 = errors.New("the text is not UTF-8")

func (c *utf8Check) Write(p []byte) (int, error) {
	if bytes.IndexByte(p, 0) >= 0 {
		return 0, errors.New("the text holds a NUL byte")
	}
	q := p
	if c.n > 0 {
		// Finish the rune the last write cut.
		var b [2 * utf8.UTFMax]byte
		k := copy(b[:], c.buf[:c.n])
		k += copy(b[k:], p[:min(len(p), utf8.UTFMax-c.n)])
		if !utf8.FullRune(b[:k]) {
			c.n = copy(c.buf[:], b[:k])
			return len(p), nil
		}
		r, size := utf8.DecodeRune(b[:k])
		if r == utf8.RuneError && size <= 1 {
			return 0, errNotUTF8
		}
		q = p[size-c.n:]
		c.n = 0
	}
	// Keep a rune cut at the end for the next write.
	cut := len(q)
	for i := 1; i < utf8.UTFMax && i <= len(q); i++ {
		if utf8.RuneStart(q[len(q)-i]) {
			if !utf8.FullRune(q[len(q)-i:]) {
				cut = len(q) - i
			}
			break
		}
	}
	if !utf8.Valid(q[:cut]) {
		return 0, errNotUTF8
	}
	c.n = copy(c.buf[:], q[cut:])
	return len(p), nil
}

// end tells a stream that ended inside a rune.
func (c *utf8Check) end() error {
	if c.n > 0 {
		return errNotUTF8
	}
	return nil
}

// mirrorBytes copies into the backup's mirror, <backups>/nodes-files/,
// each stored file it lacks, by the same address: incremental, a file
// copied once. The mirror is never pruned: the files are never deleted.
// A copy is written aside and checked against its address before it
// takes its name; a file already in the mirror is not written again.
func (s *Store) mirrorBytes(backups string) error {
	mirror := filepath.Join(backups, "nodes-files")
	shards, err := os.ReadDir(s.files)
	if err != nil {
		return err
	}
	for _, sh := range shards {
		if !sh.IsDir() {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(s.files, sh.Name()))
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := e.Name()
			if !e.Type().IsRegular() || !ValidBytesName(name) || name[:2] != sh.Name() {
				continue
			}
			to := filepath.Join(mirror, name[:2], name)
			if _, err := os.Lstat(to); err == nil {
				continue
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			if err := copyBytes(s.bytesPath(name), to, name); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	return nil
}

// copyBytes copies the stored file from to its mirror's path to, through
// a temporary file beside it, its SHA-256 checked against name's.
func copyBytes(from, to, name string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(filepath.Dir(to), ".copy-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, sum), src)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(sum.Sum(nil)); !strings.HasPrefix(name, got+".") {
		return fmt.Errorf("its bytes do not match its address (sha256 %s)", got)
	}
	if _, err := os.Lstat(to); err == nil {
		return nil
	}
	return os.Rename(tmp.Name(), to)
}
