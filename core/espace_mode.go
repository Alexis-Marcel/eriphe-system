package main

import (
	_ "embed"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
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
	front += c.fluxWaiting()
	return "[espace en flux : " + user + " voit un sujet à la fois, celui que tu lui amènes ; devant lui : " + front + ".\n" +
		strings.TrimSpace(strings.ReplaceAll(fluxPrompt, "{{user}}", user)) + "]"
}

// fluxWaiting is what waits, the heaviest first, as ids and weights: for
// « show me » or « later » said of a subject that is not in front.
func (c *core) fluxWaiting() string {
	var ids []string
	seen := map[string]bool{}
	for _, it := range c.attentionOpen() {
		if it.Node == "" || seen[it.Node] || len(ids) == 8 {
			continue
		}
		seen[it.Node] = true
		ids = append(ids, it.Node+" ("+strconv.Itoa(it.Weight)+")")
	}
	if len(ids) == 0 {
		return " ; rien n'attend"
	}
	return " ; attendent (poids) : " + strings.Join(ids, ", ")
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

// espaceBackKey is the last absence whose return the user saw: when they
// had left, unix.
const espaceBackKey = "espace_back"

// espaceBack is the user back from an absence (lastAbsence,
// user_state.go) whose return they have not seen yet: when they left;
// false when there is none, or it is over for awayAfter.
func (c *core) espaceBack(now time.Time) (time.Time, bool) {
	a, ok := c.lastAbsence(now)
	if !ok || !a.Back.IsZero() && now.Sub(a.Back) >= awayAfter {
		return time.Time{}, false
	}
	seen, _ := strconv.ParseInt(c.store.get(espaceBackKey), 10, 64)
	return a.Left, a.Left.Unix() > seen
}

// handleEspaceBack is GET /api/espace/back: {left} when the user comes back
// from an absence, for Flux to say what moved meanwhile; {} else.
func (w *web) handleEspaceBack(rw http.ResponseWriter, r *http.Request, _ *session) {
	out := map[string]string{}
	if left, ok := w.c.espaceBack(time.Now()); ok {
		out["left"] = left.Format(time.RFC3339)
	}
	rw.Header().Set("Cache-Control", "no-store")
	writeJSON(rw, http.StatusOK, out)
}

// handleEspaceBackSeen is PUT /api/espace/back {left}: the user saw what
// moved since then, on any of their screens.
func (w *web) handleEspaceBackSeen(rw http.ResponseWriter, r *http.Request, _ *session) {
	var in struct {
		Left time.Time `json:"left"`
	}
	if !gestureBody(rw, r, 1<<10, &in) {
		return
	}
	if in.Left.IsZero() || in.Left.After(time.Now()) {
		writeJSON(rw, http.StatusBadRequest, map[string]string{"error": "left is a time past"})
		return
	}
	w.c.store.set(espaceBackKey, strconv.FormatInt(in.Left.Unix(), 10))
	rw.WriteHeader(http.StatusNoContent)
}

// handleNodeAttention is POST /api/nodes/{id}/attention {do: later}: the
// user closed a page that waits for them: it goes after the rest. That it is
// settled is Eriphe's to judge, from their words (flux_move.go).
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
	if in.Do != "later" {
		writeJSON(rw, http.StatusBadRequest, map[string]string{"error": "do is later"})
		return
	}
	w.c.nodePutOff(sum.ID)
	rw.WriteHeader(http.StatusNoContent)
}
