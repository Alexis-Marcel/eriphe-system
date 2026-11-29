package nodestore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// genReader is a generated stream of size bytes: head, then filler. It
// holds nothing but head.
type genReader struct {
	head      []byte
	off, size int64
	failAt    int64 // > 0: a read error once past it
}

func (g *genReader) Read(p []byte) (int, error) {
	if g.failAt > 0 && g.off >= g.failAt {
		return 0, errors.New("the stream broke")
	}
	if g.off >= g.size {
		return 0, io.EOF
	}
	n := int64(len(p))
	if rest := g.size - g.off; n > rest {
		n = rest
	}
	for i := int64(0); i < n; {
		at := g.off + i
		if at < int64(len(g.head)) {
			i += int64(copy(p[i:n], g.head[at:]))
		} else {
			i += int64(copy(p[i:n], pattern[at%int64(len(pattern)):]))
		}
	}
	g.off += n
	return int(n), nil
}

// pattern is genReader's filler, 4093 bytes (a prime: no block repeats
// at a power of two).
var pattern = func() []byte {
	b := make([]byte, 4093)
	for i := range b {
		b[i] = byte(i*7 + i>>5)
	}
	return b
}()

const mp4Head = "\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isomiso2"

// heads are the first bytes of each type the store takes.
var heads = map[string]string{
	"png":  "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR",
	"jpg":  "\xff\xd8\xff\xe0\x00\x10JFIF\x00",
	"gif":  "GIF89a\x01\x00\x01\x00",
	"webp": "RIFF\x24\x00\x00\x00WEBPVP8 ",
	"pdf":  "%PDF-1.7\n%\xe2\xe3\xcf\xd3\n",
	"txt":  "Liste des courses : pâtes, œufs, café.\n",
	"md":   "# Réunion du 8\n\nÀ revoir : le devis.\n",
	"mp3":  "ID3\x04\x00\x00\x00\x00\x00\x00",
	"m4a":  "\x00\x00\x00\x20ftypM4A \x00\x00\x00\x00M4A mp42isom",
	"wav":  "RIFF\x24\x08\x00\x00WAVEfmt ",
	"ogg":  "OggS\x00\x02\x00\x00\x00\x00",
	"mp4":  mp4Head,
	"webm": "\x1a\x45\xdf\xa3\x9f\x42\x86\x81\x01\x42\xf7\x81\x01\x42\x82\x84webm",
	"mov":  "\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  ",
}

func filler(head string, n int) []byte {
	b := []byte(head)
	for len(b) < n {
		b = append(b, byte(len(b)*13))
	}
	return b
}

// sha is the name the store gives raw as ext.
func sha(raw []byte, ext string) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]) + "." + ext
}

// leftovers are the temporary files under the files' folder.
func leftovers(t *testing.T, s *Store) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(s.files, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".tmp") {
			out = append(out, path)
		}
		return err
	})
	return out
}

// Each type taken is stored at its content address and reads back.
func TestPutBytesTakesEachType(t *testing.T) {
	s, _ := newEnv(t).open(t)
	if _, err := os.Stat(filepath.Join(filepath.Dir(s.dir), "nodes-files")); err != nil {
		t.Fatalf("the files' folder beside the repository: %v", err)
	}
	for ext, head := range heads {
		raw := []byte(head)
		if ext != "txt" && ext != "md" {
			raw = filler(head, 2000)
		}
		name, err := s.PutBytes(bytes.NewReader(raw), ext)
		if err != nil {
			t.Errorf("%s: %v", ext, err)
			continue
		}
		if name != sha(raw, ext) || !ValidBytesName(name) {
			t.Errorf("%s: named %s", ext, name)
		}
		if _, err := os.Stat(filepath.Join(s.files, name[:2], name)); err != nil {
			t.Errorf("%s: not at its address: %v", ext, err)
		}
		f, size, err := s.OpenBytes(name)
		if err != nil {
			t.Errorf("%s: %v", ext, err)
			continue
		}
		got, _ := io.ReadAll(f)
		f.Close()
		if !bytes.Equal(got, raw) || size != int64(len(raw)) {
			t.Errorf("%s: does not read back", ext)
		}
	}
	// An MPEG frame with no ID3 tag is MP3 too; text may be labelled md
	// or txt, an ISO media file mp4, m4a or mov.
	for _, c := range []struct {
		raw []byte
		ext string
	}{
		{filler("\xff\xfb\x90\x64\x00", 600), "mp3"},
		{[]byte(heads["md"]), "txt"},
		{[]byte(heads["txt"]), "md"},
		{filler(mp4Head, 600), "m4a"},
		{filler(heads["m4a"], 600), "mp4"},
		{filler(heads["mov"], 600), "mp4"},
		{[]byte("Pour un logo, écrire `<svg>` à la main ?\n"), "md"},
	} {
		if _, err := s.PutBytes(bytes.NewReader(c.raw), c.ext); err != nil {
			t.Errorf("%q as %s: %v", c.raw[:4], c.ext, err)
		}
	}
	if left := leftovers(t, s); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

// A type not taken, one mislabelled, an SVG, an empty file and a text
// that is not UTF-8 are refused, and leave nothing.
func TestPutBytesRefuses(t *testing.T) {
	s, _ := newEnv(t).open(t)
	long := strings.Repeat("Une ligne en français, déjà là. ", 100)
	for _, c := range []struct {
		why string
		raw []byte
		ext string
	}{
		{"a PNG labelled JPEG", filler(heads["png"], 100), "jpg"},
		{"a PDF labelled PNG", filler(heads["pdf"], 100), "png"},
		{"a text labelled PDF", []byte(heads["txt"]), "pdf"},
		{"an MP4 labelled WebM", filler(mp4Head, 100), "webm"},
		{"an SVG", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), "txt"},
		{"an SVG with a prolog", []byte("\ufeff<?xml version=\"1.0\"?>\n<svg></svg>"), "md"},
		{"an SVG by its extension", []byte(`<svg></svg>`), "svg"},
		{"an SVG after a comment", []byte("<!-- made by hand -->\n<SVG viewBox=\"0 0 1 1\"></SVG>"), "txt"},
		{"an unknown binary", []byte("\x00\x01\x02\x03binary"), "txt"},
		{"an executable", filler("\x7fELF\x02\x01\x01", 100), "mp4"},
		{"a Matroska file not WebM", filler("\x1a\x45\xdf\xa3\x9f\x42\x82\x88matroska", 100), "webm"},
		{"an empty file", nil, "txt"},
		{"a text broken past its head", []byte(long + "\xff\xfe"), "txt"},
		{"a text that ends inside a rune", []byte(long + "\xc3"), "txt"},
		{"a text with NUL past its head", []byte(long + "\x00"), "md"},
		{"an unknown extension", []byte(heads["txt"]), "html"},
	} {
		if name, err := s.PutBytes(bytes.NewReader(c.raw), c.ext); err == nil {
			t.Errorf("%s: stored as %s", c.why, name)
		}
	}
	entries, _ := os.ReadDir(s.files)
	if len(entries) > 0 {
		t.Errorf("refused files left %d entries", len(entries))
	}
}

// The same bytes put twice are one file, the same name, the first copy
// untouched.
func TestPutBytesTwiceIsOneFile(t *testing.T) {
	s, _ := newEnv(t).open(t)
	raw := filler(heads["pdf"], 4000)
	a, err := s.PutBytes(bytes.NewReader(raw), "pdf")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.files, a[:2], a)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	os.Chtimes(path, old, old)
	before, _ := os.Stat(path)
	b, err := s.PutBytes(bytes.NewReader(raw), "pdf")
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("two names: %s, %s", a, b)
	}
	after, _ := os.Stat(path)
	if !os.SameFile(before, after) || !after.ModTime().Equal(old) {
		t.Error("the file in place was written again")
	}
	entries, _ := os.ReadDir(filepath.Join(s.files, a[:2]))
	if len(entries) != 1 {
		t.Errorf("%d files for one content", len(entries))
	}
	if left := leftovers(t, s); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

// A put that fails midway (past the limit, a broken stream, a text not
// UTF-8 past its head) leaves no temporary file.
func TestFailedPutLeavesNothing(t *testing.T) {
	e := newEnv(t)
	e.opts.MaxBytes = 1 << 20
	s, _ := e.open(t)
	if _, err := s.PutBytes(&genReader{head: []byte(mp4Head), size: 1<<20 + 1}, "mp4"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("past the limit: %v", err)
	}
	if _, err := s.PutBytes(&genReader{head: []byte(mp4Head), size: 1 << 20}, "mp4"); err != nil {
		t.Errorf("at the limit: %v", err)
	}
	if _, err := s.PutBytes(&genReader{head: []byte(mp4Head), size: 900 << 10, failAt: 300 << 10}, "mp4"); err == nil {
		t.Error("a broken stream stored")
	}
	text := strings.Repeat("é", 100<<10) + "\xff"
	if _, err := s.PutBytes(strings.NewReader(text), "txt"); err == nil {
		t.Error("a text not UTF-8 stored")
	}
	if left := leftovers(t, s); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

// Only a stored file's name opens: no path, no other folder.
func TestOpenBytesTakesOnlyANameOfTheStore(t *testing.T) {
	s, _ := newEnv(t).open(t)
	raw := filler(heads["png"], 3000)
	name, err := s.PutBytes(bytes.NewReader(raw), "png")
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(s.dir), "secret.txt")
	os.WriteFile(outside, []byte("not a node's file"), 0o600)
	hash := strings.TrimSuffix(name, ".png")
	for _, bad := range []string{
		"", "../secret.txt", "../../secret.txt", "/etc/passwd", name[:2] + "/" + name,
		"../" + name, strings.ToUpper(hash) + ".png", hash + ".svg", hash + ".PNG",
		hash + ".png/..", hash[:63] + ".png", hash + "0.png", hash + ".png\x00",
	} {
		if f, _, err := s.OpenBytes(bad); err == nil {
			f.Close()
			t.Errorf("%q opened", bad)
		}
	}
	if _, _, err := s.OpenBytes(strings.Repeat("0", 64) + ".png"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a name not stored: %v", err)
	}
	// A stored file is read from where one seeks: a range.
	f, size, err := s.OpenBytes(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if size != 3000 {
		t.Errorf("size %d", size)
	}
	if _, err := f.Seek(1000, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	part := make([]byte, 10)
	if _, err := io.ReadFull(f, part); err != nil || !bytes.Equal(part, raw[1000:1010]) {
		t.Errorf("the range reads %v, %v", part, err)
	}
}

// A text is checked as it streams, a rune cut between two writes or not.
func TestUTF8CheckAcrossWrites(t *testing.T) {
	text := []byte("Ça coûte où ? Œuvre, naïveté, garçon, août. 日本語 🙂")
	for size := 1; size <= 5; size++ {
		c := &utf8Check{}
		for i := 0; i < len(text); i += size {
			if _, err := c.Write(text[i:min(i+size, len(text))]); err != nil {
				t.Fatalf("writes of %d: %v", size, err)
			}
		}
		if err := c.end(); err != nil {
			t.Fatalf("writes of %d: %v", size, err)
		}
	}
	for _, bad := range [][]byte{{0xc3, 0x28}, {0xe2, 0x82}, {0xf0, 0x9f, 0x99, 'a'}, {0xff}, {0xed, 0xa0, 0x80}} {
		c := &utf8Check{}
		var err error
		for i := range bad {
			if _, err = c.Write(bad[i : i+1]); err != nil {
				break
			}
		}
		if err == nil {
			err = c.end()
		}
		if err == nil {
			t.Errorf("% x read as UTF-8", bad)
		}
	}
}

// allocated is what fn allocates on the heap, in all.
func allocated(fn func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	fn()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

// A large file streams through: 100 MiB is put with a few buffers' worth
// of memory, 600 MiB is refused past the default limit, never held whole.
func TestPutBytesStreams(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 600 MiB")
	}
	s, _ := newEnv(t).open(t)
	var name string
	var err error
	n := allocated(func() {
		name, err = s.PutBytes(&genReader{head: []byte(mp4Head), size: 100 << 20}, "mp4")
	})
	if err != nil {
		t.Fatal(err)
	}
	if n > 4<<20 {
		t.Errorf("a put of 100 MiB allocated %d KiB", n>>10)
	}
	if fi, err := os.Stat(s.bytesPath(name)); err != nil || fi.Size() != 100<<20 {
		t.Fatalf("stored: %v", err)
	}
	n = allocated(func() {
		_, err = s.PutBytes(&genReader{head: []byte(mp4Head), size: 600 << 20}, "mp4")
	})
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("600 MiB: %v", err)
	}
	if n > 4<<20 {
		t.Errorf("a refused put of 600 MiB allocated %d KiB", n>>10)
	}
	if left := leftovers(t, s); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

// The night's backup copies each stored file once into its mirror, and
// keeps it there past keep days: the files are never deleted.
func TestBackupMirrorsFilesIncrementally(t *testing.T) {
	e := newEnv(t)
	day := time.Date(2026, 11, 17, 3, 0, 0, 0, time.UTC)
	e.opts.Now = func() time.Time { return day }
	s, _ := e.open(t)
	mustCreate(t, s, New{Title: "Facture", Body: "La facture d'octobre."})
	first, err := s.PutBytes(bytes.NewReader(filler(heads["pdf"], 5000)), "pdf")
	if err != nil {
		t.Fatal(err)
	}
	backups := filepath.Join(t.TempDir(), "backups")
	if err := s.Backup(backups, 2); err != nil {
		t.Fatal(err)
	}
	mirrored := filepath.Join(backups, "nodes-files", first[:2], first)
	before, err := os.Stat(mirrored)
	if err != nil {
		t.Fatalf("not mirrored: %v", err)
	}
	var second string
	for i := 1; i <= 5; i++ {
		day = day.AddDate(0, 0, 1)
		if i == 2 {
			if second, err = s.PutBytes(strings.NewReader("Notes du jour : rien à signaler.\n"), "md"); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Backup(backups, 2); err != nil {
			t.Fatal(err)
		}
	}
	after, err := os.Stat(mirrored)
	if err != nil {
		t.Fatalf("the mirror lost a file past keep: %v", err)
	}
	if !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		t.Error("a mirrored file was copied again")
	}
	if raw, err := os.ReadFile(filepath.Join(backups, "nodes-files", second[:2], second)); err != nil || sha(raw, "md") != second {
		t.Errorf("the later file is not mirrored whole: %v", err)
	}
	if bundles, _ := filepath.Glob(filepath.Join(backups, "nodes-*.bundle")); len(bundles) != 2 {
		t.Errorf("%d bundles kept, 2 asked", len(bundles))
	}
	var tmps []string
	filepath.WalkDir(backups, func(path string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, ".tmp") {
			tmps = append(tmps, path)
		}
		return err
	})
	if len(tmps) > 0 {
		t.Errorf("left behind: %v", tmps)
	}
}

// A stored file whose bytes no longer match its address is not mirrored:
// the backup fails, says which, and the night is not marked whole.
func TestBackupRefusesACorruptFile(t *testing.T) {
	e := newEnv(t)
	s, _ := e.open(t)
	name, err := s.PutBytes(bytes.NewReader(filler(heads["png"], 800)), "png")
	if err != nil {
		t.Fatal(err)
	}
	// Bit rot, made by hand.
	f, _ := os.OpenFile(s.bytesPath(name), os.O_WRONLY, 0)
	f.WriteAt([]byte{0}, 100)
	f.Close()
	backups := filepath.Join(t.TempDir(), "backups")
	if err := s.Backup(backups, 1); err == nil || !strings.Contains(err.Error(), name) {
		t.Fatalf("a corrupt file mirrored: %v", err)
	}
	if dbs, _ := filepath.Glob(filepath.Join(backups, "nodes-*.db")); len(dbs) > 0 {
		t.Error("the night is marked whole")
	}
	if _, err := os.Stat(filepath.Join(backups, "nodes-files", name[:2], name)); err == nil {
		t.Error("the corrupt copy is in the mirror")
	}
}

// FileExt tells the extension a file is stored under from its bytes,
// and from its name where they do not tell.
func TestFileExt(t *testing.T) {
	for _, c := range []struct {
		name, head, want string
	}{
		{"a.txt", "\x89PNG\r\n\x1a\nrest", "png"},
		{"notes.md", "# Notes", "md"},
		{"notes.MARKDOWN", "# Notes", "md"},
		{"data.csv", "a,b\n", "txt"},
		{"voice.m4a", "\x00\x00\x00\x20ftypisom", "m4a"},
		{"voice", "\x00\x00\x00\x20ftypM4A ", "m4a"},
		{"clip.MOV", "\x00\x00\x00\x14ftypisom", "mov"},
		{"clip", "\x00\x00\x00\x14ftypqt  ", "mov"},
		{"clip", "\x00\x00\x00\x18ftypisom", "mp4"},
		{"logo.svg", `<svg xmlns="http://www.w3.org/2000/svg"></svg>`, ""},
		{"empty.txt", "", ""},
	} {
		got, err := FileExt([]byte(c.head), c.name)
		if got != c.want || (c.want == "") != (err != nil) {
			t.Errorf("%s: %q %v, want %q", c.name, got, err, c.want)
		}
	}
}
