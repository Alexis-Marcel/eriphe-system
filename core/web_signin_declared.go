package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Settings → Tools → Accounts at a provider (signin_declared.go): the
// providers the user declared, a page to declare or change one, and its
// connect page (web_connections.go), where its accounts are connected,
// tested and removed. The client secret is typed here, goes straight to
// the vault and is never shown back.

func (w *web) signInDeclaredRoutes(mux *webMux) {
	mux.Handle("GET /settings/signins/new", w.auth(w.handleDeclaredPage))
	mux.Handle("GET /settings/signins/{name}/edit", w.auth(w.handleDeclaredPage))
	mux.Handle("POST /settings/signins", w.auth(w.handleDeclaredSave))
	mux.Handle("POST /settings/signins/{name}", w.auth(w.handleDeclaredSave))
	mux.Handle("POST /settings/signins/{name}/delete", w.auth(w.handleDeclaredDelete))
	mux.Handle("POST /settings/signins/test", w.auth(w.handleDeclaredTest))
	mux.Handle("POST /settings/connections/{provider}/paste", w.auth(w.handleConnectionPaste))
	mux.Handle("POST /settings/connections/{provider}/who", w.auth(w.handleConnectionWho))
}

// declaredRow is a declared provider in the tools list.
type declaredRow struct {
	Name, Label, Issuer string
	Accounts            []string
	Lapsed              bool
}

func (w *web) declaredRows() []declaredRow {
	var out []declaredRow
	for _, name := range declaredProviders() {
		d, _ := declaredOf(name)
		row := declaredRow{Name: name, Label: d.Label, Issuer: d.Issuer}
		for _, cn := range w.c.connectionsAt(name) {
			row.Accounts = append(row.Accounts, cn.Identity)
			row.Lapsed = row.Lapsed || cn.Lapsed != ""
		}
		out = append(out, row)
	}
	return out
}

// declaredForm is the page of a declared provider, as typed.
type declaredForm struct {
	Name, Label, Issuer, ClientID, Redirect, Scopes, Lends, Params string
	NoOffline                                                      bool
	HasSecret, Edit                                                bool
	Error                                                          string
}

func declaredFormOf(name string, d declaredProvider) declaredForm {
	return declaredForm{Name: name, Label: d.Label, Issuer: d.Issuer, ClientID: d.ClientID, Redirect: d.Redirect,
		Scopes: strings.Join(d.Scopes, " "), Lends: cmpOr(d.Lends, tokenID), HasSecret: d.Secret, Edit: true, Params: paramsText(d.Params), NoOffline: d.NoOffline}
}

func readDeclaredForm(r *http.Request, name string) declaredForm {
	r.ParseForm()
	f := declaredForm{Name: cmpOr(name, strings.ToLower(strings.TrimSpace(r.PostFormValue("name")))), Label: r.PostFormValue("label"),
		Issuer: r.PostFormValue("issuer"), ClientID: r.PostFormValue("client_id"), Redirect: r.PostFormValue("redirect"),
		Scopes: r.PostFormValue("scopes"), Lends: r.PostFormValue("lends"), Params: r.PostFormValue("params"), NoOffline: r.PostFormValue("no_offline") != "", Edit: name != ""}
	if d, ok := declaredOf(f.Name); ok && f.Edit {
		f.HasSecret = d.Secret
	}
	return f
}

func (f declaredForm) declared() declaredProvider {
	return declaredProvider{Label: f.Label, Issuer: f.Issuer, ClientID: f.ClientID, Redirect: f.Redirect,
		Scopes: strings.FieldsFunc(f.Scopes, func(r rune) bool { return r == ' ' || r == ',' || r == '\n' }), Lends: f.Lends,
		Params: readParams(f.Params), NoOffline: f.NoOffline}
}

// paramsText and readParams are a provider's parameters as typed:
// key=value, by spaces or lines.
func paramsText(p map[string]string) string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(p)) {
		out = append(out, k+"="+p[k])
	}
	return strings.Join(out, " ")
}

func readParams(s string) map[string]string {
	out := map[string]string{}
	for _, kv := range strings.Fields(s) {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (w *web) handleDeclaredPage(rw http.ResponseWriter, r *http.Request, s *session) {
	f := declaredForm{Lends: tokenID}
	if name := r.PathValue("name"); name != "" {
		d, ok := declaredOf(name)
		if !ok {
			http.Redirect(rw, r, "/settings/tools", http.StatusSeeOther)
			return
		}
		f = declaredFormOf(name, d)
	}
	w.render(rw, r, s, "settings", "", page{Title: "idp.title", Nav: "settings", Tab: "tools", View: "signin-declared", Data: f})
}

func (w *web) handleDeclaredSave(rw http.ResponseWriter, r *http.Request, s *session) {
	f := readDeclaredForm(r, r.PathValue("name"))
	if _, taken := declaredOf(f.Name); taken && !f.Edit {
		f.Error = tr(w.lang(r), "idp.err.taken")
		w.render(rw, r, s, "settings", "signin-declared-form-frag", page{Data: f})
		return
	}
	if err := w.c.putDeclared(f.Name, f.declared(), strings.TrimSpace(r.PostFormValue("client_secret"))); err != nil {
		f.Error = w.formError(r, err)
		w.render(rw, r, s, "settings", "signin-declared-form-frag", page{Data: f})
		return
	}
	w.notify()
	rw.Header().Set("HX-Redirect", connectPage(f.Name))
	rw.WriteHeader(http.StatusOK)
}

func (w *web) handleDeclaredDelete(rw http.ResponseWriter, r *http.Request, s *session) {
	if err := w.c.dropDeclared(r.Context(), r.PathValue("name")); err != nil {
		w.toast(rw, w.connError(r, err), false)
		return
	}
	log.Printf("web: a provider was removed")
	w.notify()
	rw.Header().Set("HX-Redirect", "/settings/tools#signins")
	rw.WriteHeader(http.StatusOK)
}

// handleDeclaredTest reads the issuer's discovery document, as typed: its
// endpoints, and whether it gives refresh tokens.
func (w *web) handleDeclaredTest(rw http.ResponseWriter, r *http.Request, s *session) {
	lang := w.lang(r)
	lines := []testView{{State: "err", Text: tr(lang, "test.ratelimit")}}
	if w.testLimit.allow(s.ID, w.now()) {
		issuer := strings.TrimRight(strings.TrimSpace(r.PostFormValue("issuer")), "/")
		d := declaredProvider{Label: "x", Issuer: issuer, ClientID: "x"}
		if err := d.check("x"); err != nil {
			lines = []testView{{State: "err", Text: w.formError(r, err)}}
		} else {
			ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
			defer cancel()
			lines = declaredTest(lang, discoverIssuer(ctx, d.Issuer))
		}
	}
	w.render(rw, r, s, "settings", "app-test", page{Data: lines})
}

// declaredTest words what a discovery says.
func declaredTest(lang string, d discoveredProvider) []testView {
	if d.err != nil {
		return []testView{{State: "err", Text: tr(lang, "idp.test.nodiscovery"), Detail: truncate(d.err.Error(), 300)}}
	}
	out := []testView{{State: "ok", Text: tr(lang, "idp.test.discovery"), Detail: d.endpoint.AuthURL}}
	switch {
	case len(d.grants) == 0:
		out = append(out, testView{State: "info", Text: tr(lang, "idp.test.grantsunknown")})
	case slices.ContainsFunc(d.grants, func(g string) bool { return strings.HasPrefix(g, "refresh_token") }):
		out = append(out, testView{State: "ok", Text: tr(lang, "idp.test.refresh")})
	default:
		out = append(out, testView{State: "err", Text: tr(lang, "idp.test.norefresh")})
	}
	return out
}

// handleConnectionPaste takes the address a provider's loopback redirect
// ended on, pasted: its state finds the sign-in this browser started, as
// the workspace's own callback finds it.
func (w *web) handleConnectionPaste(rw http.ResponseWriter, r *http.Request, s *session) {
	lang := w.lang(r)
	q := url.Values{}
	if u, err := url.Parse(strings.TrimSpace(r.PostFormValue("url"))); err == nil {
		q = u.Query()
	}
	if !isSignInState(q.Get("state")) || q.Get("code") == "" && q.Get("error") == "" {
		w.pasteProblem(rw, tr(lang, "tools.badurl"))
		return
	}
	binding := ""
	if c, err := r.Cookie(oauthCookie); err == nil {
		binding = hashToken(c.Value)
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	res, err := w.c.finishAccountSignIn(ctx, w.origin(r), q.Get("state"), q.Get("code"), q.Get("error"), binding)
	if err != nil {
		if errors.Is(err, errBadState) {
			err = errors.New(tr(lang, "paste.expired"))
		}
		log.Printf("web: a sign-in failed")
		w.pasteProblem(rw, w.connError(r, err))
		return
	}
	log.Printf("web: an account signed in")
	w.notify()
	rw.Header().Set("HX-Redirect", connectPage(res.Provider)+"?connected=1")
	rw.WriteHeader(http.StatusOK)
}

// handleConnectionWho tests an account: a token minted now, and who it says
// the account is, with its groups; never the token.
func (w *web) handleConnectionWho(rw http.ResponseWriter, r *http.Request, s *session) {
	lang := w.lang(r)
	cn, ok := w.c.connectionOf(r.PathValue("provider"), r.PostFormValue("account"))
	if !ok {
		http.NotFound(rw, r)
		return
	}
	lines := []testView{{State: "err", Text: tr(lang, "test.ratelimit")}}
	if w.testLimit.allow(s.ID, w.now()) {
		ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
		defer cancel()
		who, groups, err := w.c.connectionWho(ctx, cn)
		switch {
		case err != nil:
			lines = []testView{{State: "err", Text: tr(lang, "idp.who.failed"), Detail: truncate(err.Error(), 300)}}
			w.c.checkConnection(ctx, cn)
		default:
			lines = []testView{{State: "ok", Text: fmt.Sprintf(tr(lang, "idp.who.ok"), who)}}
			if len(groups) > 0 {
				lines[0].Detail = fmt.Sprintf(tr(lang, "idp.who.groups"), strings.Join(groups, ", "))
			}
		}
		log.Printf("web: an account was tested") // never the address nor the token
	}
	w.render(rw, r, s, "settings", "app-test", page{Data: lines})
}
