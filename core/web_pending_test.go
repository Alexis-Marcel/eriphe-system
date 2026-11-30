package main

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pendingWeb is the workspace over a core that really dials its servers,
// with an open vault, and a fake OAuth service.
func pendingWeb(t *testing.T) (*testWeb, *core, *fakeAS, string) {
	t.Helper()
	f := newFakeAS(t) // first: closed after the core stops
	dir := t.TempDir()
	store, err := openStore(filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	key, _ := vaultKey(filepath.Join(dir, "vault.key"))
	v, err := openVault(store, key)
	if err != nil {
		t.Fatal(err)
	}
	setVault(v)
	t.Cleanup(func() { setVault(nil) })
	c := newCore(&Config{}, store)
	runPool(t, context.Background(), c.pool)
	t.Cleanup(func() { // before the pool stops
		c.pool.mu.Lock()
		for _, ps := range c.pool.pending {
			ps.stop()
		}
		c.pool.mu.Unlock()
	})
	tw := newTestWebFor(t, c)
	return tw, c, f, tw.setup()
}

func oauthToolForm(f *fakeAS) url.Values {
	return url.Values{"preset": {"remote"}, "name": {"linear"}, "use": {"issues"}, "kind": {"remote"},
		"url": {f.srv.URL + "/mcp"}, "auth": {"oauth"}, "connect": {"1"}}
}

// startConnect posts the form and returns the authorization URL.
func startConnectForm(t *testing.T, tw *testWeb, csrf, path string, form url.Values) string {
	t.Helper()
	code, body, h := tw.post(path, form, csrf)
	authURL := h.Get("HX-Redirect")
	if code != 200 || !strings.Contains(authURL, "/authorize") {
		t.Fatalf("connect: %d %v %s", code, h, body)
	}
	return authURL
}

func noPending(t *testing.T, c *core) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.pool.mu.Lock()
		n := len(c.pool.pending)
		c.pool.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("a pending server is left")
}

func callback(t *testing.T, tw *testWeb, query string) (int, string) {
	t.Helper()
	code, body, _ := tw.do("GET", "/oauth/callback?"+query, nil, nil)
	return code, html.UnescapeString(body)
}

func addConnected(t *testing.T, tw *testWeb, c *core, f *fakeAS, csrf string) {
	t.Helper()
	authURL := startConnectForm(t, tw, csrf, "/settings/tools", oauthToolForm(f))
	// Pending: not in the catalog, not listed, not lent.
	if _, ok := c.conf().Servers["linear"]; ok || c.pool.get("linear") != nil || len(c.listServers("", false)) != 0 {
		t.Fatal("a pending server is visible")
	}
	if _, body, _ := tw.do("GET", "/settings/tools", nil, nil); strings.Contains(body, "/settings/tools/linear/edit") {
		t.Fatal("the tools page shows a pending server")
	}
	code, state := f.authorize(authURL)
	f.mu.Lock()
	refused := f.refused
	f.mu.Unlock()
	status, body := callback(t, tw, "code="+code+"&state="+url.QueryEscape(state))
	// back to the list, the new tool's row followed and at the top
	if status != 200 || !strings.Contains(html.UnescapeString(body), `content="0;url=/settings/tools?connected=linear&tool=linear&new=1"`) {
		t.Fatalf("callback: %d %s", status, body)
	}
	if _, ok := c.conf().Servers["linear"]; !ok {
		t.Fatal("not saved after the authorization")
	}
	waitStatus(t, c.pool.get("linear"), statusReady)
	// saved with its tokens: it never knocked without them
	f.mu.Lock()
	again := f.refused - refused
	f.mu.Unlock()
	if again != 0 {
		t.Errorf("the saved server called %d times without its token: it started before it had them", again)
	}
	noPending(t, c)
	if cfg, tok, _ := c.store.oauthToken(pendingKey("linear")); cfg != nil || tok != nil {
		t.Fatal("tokens left under the pending name")
	}
}

func TestPendingOAuthConnect(t *testing.T) {
	tw, c, f, csrf := pendingWeb(t)
	// The form's primary action, for an OAuth preset.
	if _, body, _ := tw.do("GET", "/settings/tools/new?preset=linear", nil, nil); !strings.Contains(body, "Se connecter à Linear") ||
		!strings.Contains(body, `name="connect" value="1"`) || !strings.Contains(body, "Tu seras envoyé chez Linear") {
		t.Fatal("no connect button in the form")
	}
	addConnected(t, tw, c, f, csrf)
	// connected: no standing Reconnect on its row
	if _, body, _ := tw.do("GET", "/settings/tools?connected=linear", nil, nil); !strings.Contains(html.UnescapeString(body), "« linear » est connecté") ||
		!strings.Contains(body, "srv-ready") || strings.Contains(body, "/settings/servers/linear/connect") {
		t.Fatalf("tools page: %s", body)
	}
	// A plain save of the form, without connect, still goes through the
	// authorization for a new OAuth tool.
	form := oauthToolForm(f)
	form.Del("connect")
	form.Set("name", "linear2")
	startConnectForm(t, tw, csrf, "/settings/tools", form)
	if _, ok := c.conf().Servers["linear2"]; ok {
		t.Fatal("saved before its authorization")
	}
}

func TestPendingOAuthCancel(t *testing.T) {
	tw, c, f, csrf := pendingWeb(t)
	// A new tool: dropped.
	authURL := startConnectForm(t, tw, csrf, "/settings/tools", oauthToolForm(f))
	u, _ := url.Parse(authURL)
	status, body := callback(t, tw, "error=access_denied&state="+url.QueryEscape(u.Query().Get("state")))
	if status != 200 || !strings.Contains(body, "notconnected=linear&why=cancelled") || strings.Contains(body, "kept=1") {
		t.Fatalf("cancel: %d %s", status, body)
	}
	noPending(t, c)
	if _, ok := c.conf().Servers["linear"]; ok {
		t.Fatal("a cancelled new tool was saved")
	}
	if _, body, _ := tw.do("GET", "/settings/tools?notconnected=linear&why=cancelled", nil, nil); !strings.Contains(html.UnescapeString(body), "Connexion à « linear » annulée. L'outil n'a pas été ajouté.") {
		t.Fatalf("tools page: %s", body)
	}

	// An edit: the previous version stays, still connected.
	addConnected(t, tw, c, f, csrf)
	form := oauthToolForm(f)
	form.Set("use", "changed")
	authURL = startConnectForm(t, tw, csrf, "/settings/tools/linear", form)
	u, _ = url.Parse(authURL)
	if _, body := callback(t, tw, "error=access_denied&state="+url.QueryEscape(u.Query().Get("state"))); !strings.Contains(body, "why=cancelled&kept=1") {
		t.Fatalf("cancel edit: %s", body)
	}
	noPending(t, c)
	if got := c.conf().Servers["linear"].Use; got != "issues" {
		t.Fatalf("use = %q: the edit was saved", got)
	}
	waitStatus(t, c.pool.get("linear"), statusReady)
	if _, body, _ := tw.do("GET", "/settings/tools?notconnected=linear&why=cancelled&kept=1", nil, nil); !strings.Contains(html.UnescapeString(body), "garde sa version précédente") {
		t.Fatal("no kept notice")
	}
	// The edit form of a server already on OAuth saves as it is: no
	// "another account" button, no sign-in unless the level asks for it.
	if _, body, _ := tw.do("GET", "/settings/tools/linear/edit", nil, nil); !strings.Contains(body, "tool-form orig-oauth") ||
		!strings.Contains(body, "save-btn keep if-noreauth") || strings.Contains(body, "Se connecter à") {
		t.Fatalf("edit form: %s", mainPart(t, body))
	}
	form.Del("connect")
	if code, _, h := tw.post("/settings/tools/linear", form, csrf); code != 200 || h.Get("HX-Redirect") != "/settings/tools?saved=linear&tool=linear" {
		t.Fatalf("plain save: %d %v", code, h)
	}
	if c.conf().Servers["linear"].Use != "changed" {
		t.Fatal("plain save lost")
	}
}

func TestPendingOAuthExpiry(t *testing.T) {
	tw, c, f, csrf := pendingWeb(t)
	old := pendingTimeout
	pendingTimeout = 300 * time.Millisecond
	t.Cleanup(func() { pendingTimeout = old })
	authURL := startConnectForm(t, tw, csrf, "/settings/tools", oauthToolForm(f))
	noPending(t, c)
	if _, ok := c.conf().Servers["linear"]; ok {
		t.Fatal("an expired pending tool was saved")
	}
	code, state := f.authorize(authURL)
	if status, body := callback(t, tw, "code="+code+"&state="+url.QueryEscape(state)); status != http.StatusBadRequest || !strings.Contains(body, "plus valable") {
		t.Fatalf("late callback: %d %s", status, body)
	}
	if _, ok := c.conf().Servers["linear"]; ok {
		t.Fatal("a late callback saved it")
	}
}

func TestPendingOAuthGuards(t *testing.T) {
	tw, c, f, csrf := pendingWeb(t)
	if code, _, _ := tw.post("/settings/tools", oauthToolForm(f), "forged"); code != http.StatusForbidden {
		t.Fatalf("forged CSRF: %d", code)
	}
	// A refused form starts nothing.
	form := oauthToolForm(f)
	form.Set("use", "")
	if code, body, h := tw.post("/settings/tools", form, csrf); code != 200 || h.Get("HX-Redirect") != "" || !strings.Contains(body, "alert") {
		t.Fatalf("invalid form: %d %v", code, h)
	}
	c.pool.mu.Lock()
	n := len(c.pool.pending)
	c.pool.mu.Unlock()
	if n != 0 || f.registered() != nil {
		t.Fatal("a refused form started an authorization")
	}
}

func TestPendingOAuthUnreachable(t *testing.T) {
	tw, c, _, csrf := pendingWeb(t)
	form := url.Values{"preset": {"remote"}, "name": {"gone"}, "use": {"x"}, "kind": {"remote"},
		"url": {"http://127.0.0.1:1/mcp"}, "auth": {"oauth"}, "connect": {"1"}}
	code, body, h := tw.post("/settings/tools", form, csrf)
	if code != 200 || h.Get("HX-Redirect") != "" || !strings.Contains(html.UnescapeString(body), "Adresse injoignable") {
		t.Fatalf("unreachable: %d %v %s", code, h, body)
	}
	noPending(t, c)
	if _, ok := c.conf().Servers["gone"]; ok {
		t.Fatal("saved")
	}
}

// Changing the level of an OAuth tool asks for a token of that level only
// where the stored one cannot serve it: the save button says "Save and
// authorize" then, and saving goes to the service at once.
func TestLevelChangeAuthorizes(t *testing.T) {
	tw, c, f, csrf := pendingWeb(t)
	f.scopes = []string{"read", "write"}
	addConnected(t, tw, c, f, csrf) // everything asked: a token that writes
	if got := c.store.get(tokenAccessKey("linear")); got != grantedWrite {
		t.Fatalf("granted = %q", got)
	}
	_, body, _ := tw.do("GET", "/settings/tools/linear/edit", nil, nil)
	if !strings.Contains(body, "tool-form orig-oauth reauth-read-only\"") || !strings.Contains(body, "Enregistrer et autoriser") {
		t.Fatalf("edit form: %s", mainPart(t, body))
	}
	// another level that writes: saved as it is
	form := oauthToolForm(f)
	form.Del("connect")
	form.Set("access", accessFree)
	if code, _, h := tw.post("/settings/tools/linear", form, csrf); code != 200 || !strings.HasPrefix(h.Get("HX-Redirect"), "/settings/tools?saved=linear") {
		t.Fatalf("free: %d %v", code, h)
	}
	if c.conf().Servers["linear"].level() != accessFree {
		t.Fatal("free not saved")
	}
	// read only, even without the button's connect: off to the service
	form.Set("access", accessReadOnly)
	authURL := startConnectForm(t, tw, csrf, "/settings/tools/linear", form)
	if c.conf().Servers["linear"].level() != accessFree {
		t.Fatal("read only saved before its authorization")
	}
	code, state := f.authorize(authURL)
	if status, body := callback(t, tw, "code="+code+"&state="+url.QueryEscape(state)); status != 200 ||
		!strings.Contains(html.UnescapeString(body), "url=/settings/tools?connected=linear&tool=linear\"") {
		t.Fatalf("callback: %d %s", status, body)
	}
	waitStatus(t, c.pool.get("linear"), statusReady)
	if c.conf().Servers["linear"].level() != accessReadOnly || c.store.get(tokenAccessKey("linear")) != grantedRead {
		t.Fatal("not read only on a read token")
	}
}
