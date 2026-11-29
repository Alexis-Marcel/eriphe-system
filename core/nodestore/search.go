package nodestore

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Search by words (#827) reads two tables: node_fts, a row per node, its
// title, goal and tags; passage_fts, a row per passage of its content (a
// section of its page, a page of its PDF…). A node is ranked by its best
// row of each, summed: one that holds the words in its title and in a
// passage comes before one that holds them in either. It gives its best
// passages, at most passagesShown, each with its anchor and an excerpt
// around the words, so that a node with a hundred matching pages gives
// three and does not hide the others.

const (
	// passagesShown is how many passages of a node a find gives.
	passagesShown = 3
	// passageHitsMost is how many passages a find ranks, the best: past
	// it, a passage that holds a word as often as a thousand others
	// tells nothing more.
	passageHitsMost = 5000
	// snippetTokens is how many words an excerpt has.
	snippetTokens = 16
)

// Found is a node a find gives: what the index holds of it, and, found by
// words, how well and where.
type Found struct {
	Summary
	// Rank is how well it holds the words, higher is better; 0 when it
	// was not found by words.
	Rank float64
	// Passages are its best passages for the words, the best first.
	Passages []Hit
	// ContentExternal: its content may hold someone else's words (it is
	// external, or a callout of its page is): its passages' excerpts and
	// headings are too.
	ContentExternal bool
}

// Hit is a passage a find gives.
type Hit struct {
	Anchor string // where it is: #Heading, #page=7, #l=120, # (package passage)
	Label  string // its heading, page 7, lines 120-199
	// Heading: it is a section, its anchor and label someone's words.
	Heading bool
	// Snippet is the passage's words around those found, each found
	// word in **, a cut end marked with ….
	Snippet string
}

// wordHit is how a node holds a find's words: bm25 of its row in node_fts
// (0 when it does not hold them there), and its best passages', each by
// its row in passage_fts. bm25 is negative, the lower the better.
type wordHit struct {
	node     float64
	passages []passageRank
}

type passageRank struct {
	row  int64
	rank float64
}

func (h *wordHit) score() float64 {
	s := h.node
	if len(h.passages) > 0 {
		s += h.passages[0].rank
	}
	return s
}

// wordHits are the nodes that hold any word of an FTS query, by id.
func (s *Store) wordHits(match string) (map[string]*wordHit, error) {
	hits := map[string]*wordHit{}
	hit := func(id string) *wordHit {
		h := hits[id]
		if h == nil {
			h = &wordHit{}
			hits[id] = h
		}
		return h
	}
	rows, err := s.db.Query(`SELECT id, bm25(node_fts, 0, 2.0, 1.0) FROM node_fts WHERE node_fts MATCH ?`, match)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var r float64
		if err := rows.Scan(&id, &r); err != nil {
			rows.Close()
			return nil, err
		}
		hit(id).node = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// A heading weighs more than the text under it.
	rows, err = s.db.Query(`SELECT p.id, passage_fts.rowid, bm25(passage_fts, 1.5, 1.0) AS r FROM passage_fts
		JOIN node_passages p ON p.fts = passage_fts.rowid WHERE passage_fts MATCH ? ORDER BY r LIMIT ?`, match, passageHitsMost)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var p passageRank
		if err := rows.Scan(&id, &p.row, &p.rank); err != nil {
			return nil, err
		}
		if h := hit(id); len(h.passages) < passagesShown {
			h.passages = append(h.passages, p)
		}
	}
	return hits, rows.Err()
}

// found are the nodes of sums as a find gives them: found by words
// (hits), each with its rank and its best passages, their excerpts made
// now, for these nodes only.
func (s *Store) found(sums []Summary, match string, hits map[string]*wordHit) ([]Found, error) {
	out := make([]Found, 0, len(sums))
	ids := make([]string, 0, len(sums))
	for _, x := range sums {
		out = append(out, Found{Summary: x})
		ids = append(ids, x.ID)
	}
	if len(sums) == 0 {
		return out, nil
	}
	ext := map[string]bool{}
	rows, err := s.db.Query(`SELECT id FROM nodes WHERE content_external != 0 AND id IN (SELECT value FROM json_each(?))`, jsonList(ids))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ext[id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].ContentExternal = ext[out[i].ID]
	}
	if hits == nil {
		return out, nil
	}
	var want []int64
	for _, id := range ids {
		for _, p := range hits[id].passages {
			want = append(want, p.row)
		}
	}
	shown := map[int64]Hit{}
	if len(want) > 0 {
		list, _ := json.Marshal(want)
		rows, err := s.db.Query(`SELECT passage_fts.rowid, p.anchor, p.label, p.level, snippet(passage_fts, -1, '**', '**', '…', ?)
			FROM passage_fts JOIN node_passages p ON p.fts = passage_fts.rowid
			WHERE passage_fts MATCH ? AND passage_fts.rowid IN (SELECT value FROM json_each(?))`, snippetTokens, match, string(list))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var row int64
			var level int
			var h Hit
			if err := rows.Scan(&row, &h.Anchor, &h.Label, &level, &h.Snippet); err != nil {
				rows.Close()
				return nil, err
			}
			h.Heading = level > 0
			h.Snippet = strings.Join(strings.Fields(h.Snippet), " ")
			shown[row] = h
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	for i := range out {
		h := hits[out[i].ID]
		out[i].Rank, _ = strconv.ParseFloat(strconv.FormatFloat(-h.score(), 'g', 3, 64), 64) // three digits tell enough
		for _, p := range h.passages {
			if x, ok := shown[p.row]; ok {
				out[i].Passages = append(out[i].Passages, x)
			}
		}
	}
	return out, nil
}

// ids are the first column of a query's rows.
func (s *Store) ids(query string, args ...any) ([]string, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// summariesOf are the nodes of ids, in that order.
func (s *Store) summariesOf(ids []string) ([]Summary, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	xs, err := s.summaries(`WHERE n.id IN (SELECT value FROM json_each(?))`, jsonList(ids))
	if err != nil {
		return nil, err
	}
	by := make(map[string]Summary, len(xs))
	for _, x := range xs {
		by[x.ID] = x
	}
	out := make([]Summary, 0, len(ids))
	for _, id := range ids {
		if x, ok := by[id]; ok {
			out = append(out, x)
		}
	}
	return out, nil
}

// jsonList is a list of texts as JSON, which json_each reads as one
// argument however long it is.
func jsonList(xs []string) string {
	b, _ := json.Marshal(xs)
	return string(b)
}
