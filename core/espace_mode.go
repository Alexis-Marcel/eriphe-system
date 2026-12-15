package main

import (
	_ "embed"
	"log"
	"net/http"
	"strings"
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

// What Eriphe and its tasks are told while Flux is on, and only then: how a
// subject comes in front, what its page says. In French, like the prompts
// it completes (brain-prompt.md, page-prompt.md).

//go:embed flux-prompt.md
var fluxPrompt string

//go:embed flux-page-prompt.md
var fluxPagePrompt string

// fluxSaidKey: the brain was last told Flux is on.
const fluxSaidKey = "espace_flux_said"

// fluxLines is Flux for the brain's turn: the subject in front of the user
// and the rules above; "" with the graph, but for its first turn after
// Flux: the session still holds those rules.
func (c *core) fluxLines() string {
	if !c.flux() {
		if c.store.get(fluxSaidKey) == "" {
			return ""
		}
		c.store.set(fluxSaidKey, "")
		return "[espace : l'affichage est de nouveau le graphe ; les règles du flux ne valent plus]"
	}
	c.store.set(fluxSaidKey, "1")
	front := "rien, la vue d'ensemble"
	if id := c.view().Talk; id != "" {
		front = "nœud " + id
	}
	user := c.conf().User
	return "[espace en flux : " + user + " voit un sujet à la fois, celui que tu lui amènes ; devant lui : " + front + ".\n" +
		strings.TrimSpace(strings.ReplaceAll(fluxPrompt, "{{user}}", user)) + "]"
}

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
