package passage

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ledongthuc/pdf"
)

// PDF reads a PDF's text, a passage per page: #page=N, "page N". A page
// without text is left out. The parser is not trusted with a hostile
// file: a panic is an error, and so is taking longer than PDFTimeout.
var PDF Extractor = pdfPages{}

// PDFTimeout is the longest a PDF's text is read for.
var PDFTimeout = 60 * time.Second

type pdfPages struct{}

func (pdfPages) Passages(r io.ReaderAt, size int64) ([]Passage, error) {
	type result struct {
		ps  []Passage
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if v := recover(); v != nil {
				done <- result{err: errors.New("malformed PDF")}
			}
		}()
		ps, err := pdfRead(r, size)
		done <- result{ps, err}
	}()
	select {
	case res := <-done:
		return res.ps, res.err
	case <-time.After(PDFTimeout):
		return nil, errors.New("reading the PDF took too long")
	}
}

func pdfRead(r io.ReaderAt, size int64) ([]Passage, error) {
	doc, err := pdf.NewReader(r, size)
	if err != nil {
		return nil, err
	}
	var out []Passage
	total := 0
	for n := 1; n <= doc.NumPage() && total < textMax; n++ {
		text, err := doc.Page(n).GetPlainText(nil)
		if err != nil {
			return nil, fmt.Errorf("page %d: %w", n, err)
		}
		text = strings.ToValidUTF8(strings.TrimSpace(text), "")
		if text == "" {
			continue
		}
		total += len(text)
		out = append(out, Passage{Anchor: PageAnchor(n), Label: fmt.Sprintf("page %d", n), Text: text + "\n"})
	}
	return out, nil
}

// Lines reads a text file in blocks of lines: #l=N, "lines N-M", each
// ending at a blank line when one comes near its end, so that a paragraph
// is not cut.
var Lines Extractor = lineBlocks{size: 80}

type lineBlocks struct{ size int }

func (b lineBlocks) Passages(r io.ReaderAt, size int64) ([]Passage, error) {
	text, err := readText(r, size)
	if err != nil {
		return nil, err
	}
	return b.cut(text), nil
}

// cut cuts a text in blocks of about b.size lines.
func (b lineBlocks) cut(text string) []Passage {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.SplitAfter(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	var out []Passage
	for from := 0; from < len(lines); {
		to := min(from+b.size, len(lines))
		if to < len(lines) {
			// A blank line in its last quarter ends it.
			for k := to - 1; k > from+b.size*3/4; k-- {
				if strings.TrimSpace(lines[k]) == "" {
					to = k + 1
					break
				}
			}
		}
		chunk := strings.Join(lines[from:to], "")
		if strings.TrimSpace(chunk) != "" {
			out = append(out, Passage{Anchor: LineAnchor(from + 1), Label: fmt.Sprintf("lines %d-%d", from+1, to), Line: from + 1, Text: chunk})
		}
		from = to
	}
	return out
}
