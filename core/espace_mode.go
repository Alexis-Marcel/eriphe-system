package main

import (
	"log"
	"net/http"
)

// The workspace's display (kv espace_mode): the graph, every node at once,
// or Flux, one subject at a time, brought to the user from the attention
// queue (attention.go). The same nodes, the same files: switching changes
// nothing in them. It is kept apart from the view (espace_view), which any
// open tab writes whole: a tab from before a switch would switch it back.
//
// Off Flux, nothing here changes what the graph does.

const (
	espaceModeKey = "espace_mode"
	modeGraph     = "graph"
	modeFlux      = "flux"
)

// espaceMode is the workspace's display: the graph until the user chose.
func (c *core) espaceMode() string {
	if c.store.get(espaceModeKey) == modeFlux {
		return modeFlux
	}
	return modeGraph
}

func (c *core) flux() bool { return c.espaceMode() == modeFlux }

// handleEspaceMode is PUT /api/espace/mode {mode}: 204, 400 for a mode
// there is not.
func (w *web) handleEspaceMode(rw http.ResponseWriter, r *http.Request, _ *session) {
	var in struct {
		Mode string `json:"mode"`
	}
	if !gestureBody(rw, r, 1<<10, &in) {
		return
	}
	if in.Mode != modeGraph && in.Mode != modeFlux {
		writeJSON(rw, http.StatusBadRequest, map[string]string{"error": "mode is graph or flux"})
		return
	}
	if err := w.c.store.set(espaceModeKey, in.Mode); err != nil {
		writeJSON(rw, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	log.Printf("espace: display %s", in.Mode)
	rw.WriteHeader(http.StatusNoContent)
}

// handleNodeAttention is POST /api/nodes/{id}/attention {do}: the user is
// done with what the node brought them (seen), or wants it after the rest
// (later). What waits for an answer of its own (a card, a permission) is
// never seen away: it goes after the rest.
func (w *web) handleNodeAttention(rw http.ResponseWriter, r *http.Request, _ *session) {
	sum, ok := w.gestureNode(rw, r)
	if !ok {
		return
	}
	var in struct {
		Do string `json:"do"`
	}
	if !gestureBody(rw, r, 1<<10, &in) {
		return
	}
	switch in.Do {
	case "seen":
		w.c.nodeAnswered(sum.ID)
	case "later":
	default:
		writeJSON(rw, http.StatusBadRequest, map[string]string{"error": "do is seen or later"})
		return
	}
	w.c.nodePutOff(sum.ID)
	rw.WriteHeader(http.StatusNoContent)
}
