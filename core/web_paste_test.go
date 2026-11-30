package main

import (
	"html"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// A tool that takes Eriphe's published client only is added in one step,
// as any OAuth tool: it waits, not saved, while the user authorizes Eriphe
// at the service and pastes the address of the loopback page; then it is
// saved, connected.
func TestAddWithPastedAddress(t *testing.T) {
	tw, c, f, csrf := pendingWeb(t)
	f.cimdOnly = true
	form := oauthToolForm(f)
	form.Set("dialog", "1")
	code, body, h := tw.post("/settings/tools", form, csrf)
	if code != 200 || h.Get("HX-Redirect") != "" || h.Get("HX-Retarget") != "#tool-step" {
		t.Fatalf("add: %d %v %s", code, h, body)
	}
	m := regexp.MustCompile(`href="([^"]+)" target="_blank"`).FindStringSubmatch(body)
	if m == nil || !strings.Contains(html.UnescapeString(body), "Autoriser Eriphe chez linear") || !strings.Contains(body, `hx-post="/settings/tools/linear/paste"`) {
		t.Fatalf("no paste step: %s", body)
	}
	authURL := html.UnescapeString(m[1])
	if u, _ := url.Parse(authURL); u.Query().Get("redirect_uri") != builtinRedirect || u.Query().Get("client_id") != builtinClientID {
		t.Fatalf("authorization URL = %s", authURL)
	}
	// pending: not saved, not listed
	if _, ok := c.conf().Servers["linear"]; ok || c.pool.get("linear") != nil {
		t.Fatal("the tool is saved before it is authorized")
	}
	authCode, state := f.authorize(authURL)
	pasted := builtinRedirect + "?code=" + authCode + "&state=" + url.QueryEscape(state) + "&iss=" + url.QueryEscape(f.srv.URL)

	// not the address, or another tool's: said under the field, still pending
	if _, body, h := tw.post("/settings/tools/linear/paste", url.Values{"url": {"http://127.0.0.1:8976/callback"}}, csrf); h.Get("HX-Redirect") != "" ||
		!strings.Contains(body, "code= et state=") {
		t.Fatalf("bad address: %v %s", h, body)
	}
	if _, body, h := tw.post("/settings/tools/other/paste", url.Values{"url": {pasted}}, csrf); h.Get("HX-Redirect") != "" ||
		!strings.Contains(html.UnescapeString(body), "plus en cours") {
		t.Fatalf("another tool's paste: %v %s", h, body)
	}

	_, body, h = tw.post("/settings/tools/linear/paste", url.Values{"url": {" " + pasted + " "}}, csrf)
	if h.Get("HX-Redirect") != "/settings/tools?connected=linear&tool=linear&new=1" {
		t.Fatalf("paste: %v %s", h, body)
	}
	if _, ok := c.conf().Servers["linear"]; !ok {
		t.Fatal("not saved after the authorization")
	}
	waitStatus(t, c.pool.get("linear"), statusReady)
	noPending(t, c)
	if cfg, _, _ := c.store.oauthToken("linear"); cfg == nil || cfg.ClientID != builtinClientID {
		t.Fatalf("token's client = %+v", cfg)
	}
}

// Refused at the service: the pasted address carries the refusal, and the
// tool is dropped, never saved.
func TestAddWithPastedRefusal(t *testing.T) {
	tw, c, f, csrf := pendingWeb(t)
	f.cimdOnly = true
	_, body, _ := tw.post("/settings/tools", oauthToolForm(f), csrf)
	m := regexp.MustCompile(`href="([^"]+)" target="_blank"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no paste step: %s", body)
	}
	u, _ := url.Parse(html.UnescapeString(m[1]))
	state := u.Query().Get("state")
	_, _, h := tw.post("/settings/tools/linear/paste", url.Values{"url": {builtinRedirect + "?error=access_denied&state=" + url.QueryEscape(state)}}, csrf)
	if h.Get("HX-Redirect") != "/settings/tools?notconnected=linear&why=cancelled" {
		t.Fatalf("refused: %v", h)
	}
	noPending(t, c)
	if _, ok := c.conf().Servers["linear"]; ok {
		t.Fatal("a refused tool was saved")
	}
}
