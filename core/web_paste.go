package main

import (
	"html"
	"log"
	"net/http"
	"net/url"
	"strings"
)

// Adding a tool that signs in on a loopback redirect: Eriphe's published
// client (cimd.go: one redirect, http://127.0.0.1:8976/callback, for every
// Eriphe) or a client registered for such a redirect. The browser does not
// come back to the workspace: it ends on a page of 127.0.0.1 that does not
// load. So adding it is one step with two parts: open the service and
// accept, then paste that page's address. Until then the tool is pending
// like any OAuth tool (pending.go): not saved, not listed, not lent; the
// paste saves it, or drops it if the service refused.
//
// The pasted address is found by its state, among the flows this browser
// started (its __Host-eriphe-oauth cookie, web_catalog.go), as the
// workspace's own callback finds its flows.

// pasteRedirect is the loopback redirect a new OAuth tool signs in on, or
// "" when it comes back to the workspace's own callback.
func (w *web) pasteRedirect(r *http.Request, name string, srv Server, creds credentials) string {
	if o := oauthOf(srv); o != nil && o.RedirectURI != "" {
		return o.RedirectURI
	}
	if w.c.usesBuiltinClient(r.Context(), name, srv, creds) {
		return builtinRedirect
	}
	return ""
}

// pasteView is the step that adds such a tool: open the service, accept,
// paste the address.
type pasteView struct {
	Preset   toolPreset
	Service  string
	Name     string
	AuthURL  string
	InDialog bool
}

func (w *web) pasteStep(rw http.ResponseWriter, r *http.Request, s *session, f toolForm, authURL string) {
	v := pasteView{Preset: f.Preset, Service: serviceTitle(w.lang(r), f.Preset.ID, f.URL), Name: f.Name, AuthURL: authURL, InDialog: f.InDialog}
	if v.Service == "" {
		v.Service = f.Name
	}
	if f.InDialog {
		rw.Header().Set("HX-Retarget", "#tool-step")
		rw.Header().Set("HX-Reswap", "innerHTML")
	}
	w.render(rw, r, s, "settings", "tool-paste", page{Data: v})
}

// handlePasteConnect takes the pasted address: the pending tool is saved
// once the service authorized Eriphe, else dropped; the browser goes to the
// list, as from the workspace's own callback.
func (w *web) handlePasteConnect(rw http.ResponseWriter, r *http.Request, s *session) {
	name := r.PathValue("name")
	lang := w.lang(r)
	q := url.Values{}
	if u, err := url.Parse(strings.TrimSpace(r.PostFormValue("url"))); err == nil {
		q = u.Query()
	}
	if q.Get("state") == "" || q.Get("code") == "" && q.Get("error") == "" {
		w.pasteProblem(rw, tr(lang, "tools.badurl"))
		return
	}
	u, f := w.boundFlow(r, q.Get("state"))
	ps := w.c.pool.pendingOf(u)
	if f == nil || ps == nil || ps.name != name {
		w.pasteProblem(rw, tr(lang, "paste.expired"))
		return
	}
	v := w.finishAuthorization(r, u, f, q)
	log.Printf("web: server %s: authorization pasted in the workspace: %s", v.Name, map[bool]string{true: "connected", false: "failed"}[v.Error == ""])
	w.notify()
	rw.Header().Set("HX-Redirect", v.Next)
	rw.WriteHeader(http.StatusOK)
}

// pasteProblem says, under the field, why the address was not taken; the
// step stays, to paste again.
func (w *web) pasteProblem(rw http.ResponseWriter, text string) {
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.Write([]byte(`<p class="alert" role="alert">` + html.EscapeString(text) + `</p>`))
}
