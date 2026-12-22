package main

import (
	"log"
	"net/http"
	"strconv"
	"time"
)

// The workspace's display (kv espace_mode): the graph, every node at once,
// or Flux, one subject at a time (subjects.go), each as its scene, with
// Eriphe as the voice (talk.go) and the conductor behind (conductor.go).
// The same nodes, the same files: switching changes nothing in them. It is kept apart from the view (espace_view), which any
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
	was := w.c.espaceMode()
	if err := w.c.store.set(espaceModeKey, in.Mode); err != nil {
		writeJSON(rw, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	log.Printf("espace: display %s", in.Mode)
	switch {
	case in.Mode == was:
	case in.Mode == modeFlux:
		w.c.subjectsOn()
	default: // nothing is in front any more
		w.c.store.set(subjectsOnKey, "")
		if err := w.c.bringSubject(0); err != nil {
			log.Printf("subjects: %v", err)
		}
	}
	w.c.ping() // the conductor and the composer start, or stop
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
