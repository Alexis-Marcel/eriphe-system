package main

import (
	"net/http"
	"time"
)

// What was said on a node lately, for Flux to show beside its page: the
// orb's few lines (web_orb.go) are enough in the graph; with one subject in
// front, the user reads the exchange whole.

const (
	talkFor = 24 * time.Hour // older words are the node's trace
	talkMax = 30             // messages, the last ones
	talkCut = 8000           // runes of one
)

type talkLine struct {
	Seq  int       `json:"seq"`
	At   time.Time `json:"at"`
	Mine bool      `json:"mine,omitempty"` // the user's
	Text string    `json:"text"`
}

// nodeTalk is what the user and Eriphe said on a node lately, the oldest
// first: the messages Eriphe read (one that waits shows over the bar), and
// its words, written there or filed there by code.
func (c *core) nodeTalk(id string, now time.Time) ([]talkLine, error) {
	msgs, err := c.store.queryMessages(`SELECT `+messageCols+` FROM (SELECT * FROM messages
		WHERE (node = ? OR node = '' AND filed = ?) AND time >= ? AND text != ''
			AND (role = ? AND delivered = 1 OR role = ?) ORDER BY seq DESC LIMIT ?) ORDER BY seq`,
		id, id, now.Add(-talkFor).Unix(), roleUser, roleBrain, talkMax)
	out := []talkLine{}
	for _, m := range msgs {
		out = append(out, talkLine{Seq: m.Seq, At: m.Time, Mine: m.Role == roleUser, Text: truncate(m.Text, talkCut)})
	}
	return out, err
}

// handleNodeTalk is GET /api/nodes/{id}/talk: {lines}.
func (w *web) handleNodeTalk(rw http.ResponseWriter, r *http.Request, _ *session) {
	sum, ok := w.gestureNode(rw, r)
	if !ok {
		return
	}
	lines, err := w.c.nodeTalk(sum.ID, time.Now())
	if err != nil {
		writeJSON(rw, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	rw.Header().Set("Cache-Control", "no-store")
	writeJSON(rw, http.StatusOK, map[string]any{"lines": lines})
}
