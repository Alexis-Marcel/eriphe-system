package main

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
)

// What Flux shows (web/espace, flux/): the subject in front of the user,
// as its scene, and those that come next. The workspace's stream sends it
// as its "subjects" event, whole, whenever it changes (web_sse.go). The
// screen decides nothing: it brings the next subject when none is in front
// and the user is not writing (PUT /api/subjects/front); any other move is
// Eriphe's, from the user's words (talk.go).

const (
	// sceneWait is how long a new subject waits for its scene before it
	// may come without.
	sceneWait = 45 * time.Second
	// strayAfter is how long a card may wait in no subject: past that, it
	// shows by itself. A card is never out of the user's sight.
	strayAfter = 2 * time.Minute
)

// subjectsView is the "subjects" event.
type subjectsView struct {
	Front *subjectFrontView `json:"front,omitempty"`
	Next  []subjectNext     `json:"next"`
	// Cards that wait and no subject holds, their refs.
	Cards []string `json:"cards,omitempty"`
}

type subjectFrontView struct {
	sceneView
	Awaits string `json:"awaits,omitempty"`
	// Refs are the nodes its scene names ([[title]]), as a page's.
	Refs map[string]pageRef `json:"refs"`
	// Approve is where a permission it is about is answered: a task at work
	// asks it, no word of theirs does (talk.go).
	Approve string `json:"approve,omitempty"`
}

type subjectNext struct {
	ID     int64      `json:"id"`
	Title  string     `json:"title"`
	Awaits string     `json:"awaits,omitempty"`
	Weight int        `json:"weight"`
	Later  *time.Time `json:"later,omitempty"`
	Ready  bool       `json:"ready"` // its scene is made, or was waited for long enough
}

func (c *core) subjectsView(now time.Time) (subjectsView, error) {
	v := subjectsView{Next: []subjectNext{}}
	open, err := c.subjectsOpen()
	if err != nil {
		return v, err
	}
	front, held := c.subjectFront(), map[string]bool{}
	for _, s := range open {
		var cards []string
		for _, item := range sceneCards(s) {
			held[item] = true
			if x, p, ok := c.cardOfRef(item); ok && x.State == cardPending && p.Pending {
				cards = append(cards, x.Ref)
			}
		}
		view := c.scene(s)
		if s.ID == front {
			view.Cards = cards
			v.Front = &subjectFrontView{sceneView: view, Awaits: s.Awaits, Refs: c.sceneRefs(view.Body), Approve: c.subjectPermission(s)}
			continue
		}
		n := subjectNext{ID: s.ID, Title: s.Title, Awaits: s.Awaits, Weight: s.Weight, Ready: view.Ready || now.Sub(s.Changed) > sceneWait}
		if !s.Later.IsZero() {
			n.Later = &s.Later
		}
		v.Next = append(v.Next, n)
	}
	pending, err := c.cardsWhere(`state = ? AND created <= ? ORDER BY id`, cardPending, now.Add(-strayAfter).Unix())
	if err != nil {
		return v, err
	}
	for _, x := range pending {
		if x, p := c.liveCard(x); p.Pending && !held[cardItemRef(x.ID)] {
			v.Cards = append(v.Cards, x.Ref)
		}
	}
	return v, nil
}

// subjectPermission is where the first permission of a subject that waits
// still is answered.
func (c *core) subjectPermission(s subjectRow) string {
	for _, r := range s.Refs {
		if rest, ok := strings.CutPrefix(r, "perm:"); ok && len(c.attentionWhere(`ref = ? AND seen = 0`, r)) > 0 {
			task, id, _ := strings.Cut(rest, ":")
			return permissionAt(task, id)
		}
	}
	return ""
}

// sceneRefs are the nodes a scene names, resolved from the graph's top.
func (c *core) sceneRefs(body string) map[string]pageRef {
	out := map[string]pageRef{}
	if c.nodes == nil {
		return out
	}
	names := embedNames(nodefile.ReadPage(body).Blocks)
	for _, l := range nodefile.WikiLinks(body) {
		names = append(names, l.Name)
	}
	found, err := c.nodes.Resolve("", names)
	if err != nil {
		log.Printf("scenes: links: %v", err)
	}
	for name, x := range found {
		out[name] = pageRef{ID: x.ID, Title: x.Title, Archived: !x.Archived.IsZero(), File: c.nodeMedia(x.ID)}
	}
	return out
}

// handleSubjectFront is PUT /api/subjects/front {id}: the user's screen
// brings a subject, 0 for none; 404 for one that left meanwhile.
func (w *web) handleSubjectFront(rw http.ResponseWriter, r *http.Request, _ *session) {
	var in struct {
		ID int64 `json:"id"`
	}
	if !gestureBody(rw, r, 1<<10, &in) {
		return
	}
	switch err := w.c.bringSubject(in.ID); {
	case errors.Is(err, errNoSubject):
		writeJSON(rw, http.StatusNotFound, map[string]string{"error": err.Error()})
	case err != nil:
		writeJSON(rw, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	default:
		w.notify()
		rw.WriteHeader(http.StatusNoContent)
	}
}

// subjectsOnKey: the conductor was told what waited when it started.
const subjectsOnKey = "subjects_on"

// subjectsOn tells the conductor, once each time it starts, what waited
// already and no subject is about: Flux was just chosen, or already was when
// eriphe-core got its conductor.
func (c *core) subjectsOn() {
	if !c.conducts() || c.store.get(subjectsOnKey) != "" {
		return
	}
	open, err := c.subjectsOpen()
	if err != nil {
		log.Printf("subjects: %v", err)
		return
	}
	c.store.set(subjectsOnKey, "1")
	for _, it := range c.attentionOpen() {
		if !slices.ContainsFunc(open, func(s subjectRow) bool { return slices.Contains(s.Refs, it.Ref) }) {
			c.arrive(arrivalAttention, it.Ref, it.Node, "Attendait déjà : "+it.Why)
		}
	}
}

// subjectsEvent is the "subjects" event's data; "" on the graph.
func (w *web) subjectsEvent() string {
	if !w.c.flux() {
		return ""
	}
	v, err := w.c.subjectsView(time.Now())
	if err != nil {
		log.Printf("subjects: %v", err)
		return ""
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}
