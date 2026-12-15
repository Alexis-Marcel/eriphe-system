package main

import (
	"html"
	"net/url"
	"strings"
	"testing"
)

// A provider is declared from Settings, its account connected through the
// paste step (its redirect is a command-line tool's), then tested: who it
// is and its groups, never a token.
func TestDeclaredProviderPages(t *testing.T) {
	f := newFakeOIDC(t)
	tw, c, csrf := filesCore(t, nil)
	t.Cleanup(func() { declaredSet.Lock(); declaredSet.m = map[string]declaredProvider{}; declaredSet.Unlock() })

	if _, body, _ := tw.do("GET", "/settings/signins/new", nil, nil); !strings.Contains(body, `name="issuer"`) {
		t.Fatalf("new page: %s", body)
	}
	if _, body, _ := tw.post("/settings/signins/test", url.Values{"issuer": {f.srv.URL}}, csrf); !strings.Contains(body, "renouvellement") {
		t.Fatalf("test: %s", body)
	}
	form := url.Values{"name": {"company"}, "label": {"Company"}, "issuer": {"http://id.example.org"}, "client_id": {"the-client"},
		"redirect": {"http://localhost:8000"}, "scopes": {"groups"}, "lends": {"id"}}
	if _, body, h := tw.post("/settings/signins", form, csrf); h.Get("HX-Redirect") != "" || !strings.Contains(body, `role="alert"`) {
		t.Fatalf("an http issuer was taken: %s", body)
	}
	form.Set("issuer", f.srv.URL)
	if _, body, h := tw.post("/settings/signins", form, csrf); h.Get("HX-Redirect") != "/settings/connections/company" {
		t.Fatalf("save: %s", body)
	}
	if _, body, _ := tw.do("GET", "/settings/tools", nil, nil); !strings.Contains(body, `id="signin-company"`) {
		t.Fatal("not listed")
	}

	// Connect: the provider's page opens aside, its address pasted back.
	_, body, h := tw.post("/settings/connections/company/connect", url.Values{"back": {"/settings/connections/company"}}, csrf)
	if h.Get("HX-Redirect") != "" || !strings.Contains(body, "/settings/connections/company/paste") {
		t.Fatalf("connect: %s", body)
	}
	_, rest, _ := strings.Cut(body, `href="`)
	authURL, _, _ := strings.Cut(rest, `"`)
	u, err := url.Parse(html.UnescapeString(authURL))
	if err != nil || !strings.HasPrefix(u.String(), f.srv.URL+"/auth") {
		t.Fatalf("auth URL %q", authURL)
	}
	f.mu.Lock()
	f.challenge = u.Query().Get("code_challenge")
	f.mu.Unlock()
	if _, body, _ := tw.post("/settings/connections/company/paste", url.Values{"url": {"http://localhost:8000/?code=x"}}, csrf); !strings.Contains(body, `role="alert"`) {
		t.Fatalf("no state taken: %s", body)
	}
	landed := "http://localhost:8000/?" + url.Values{"code": {"the-code"}, "state": {u.Query().Get("state")}}.Encode()
	if _, body, h := tw.post("/settings/connections/company/paste", url.Values{"url": {landed}}, csrf); h.Get("HX-Redirect") != "/settings/connections/company?connected=1" {
		t.Fatalf("paste: %s", body)
	}
	if _, ok := c.connectionOf("company", "sam@example.org"); !ok {
		t.Fatal("not connected")
	}

	_, body, _ = tw.do("GET", "/settings/connections/company", nil, nil)
	if !strings.Contains(body, "sam@example.org") || !strings.Contains(body, "/settings/connections/company/who") {
		t.Fatalf("connect page: %s", body)
	}
	_, body, _ = tw.post("/settings/connections/company/who", url.Values{"account": {"sam@example.org"}}, csrf)
	if !strings.Contains(body, "sam@example.org") || !strings.Contains(body, "Engineering, Ops") || strings.Contains(body, "eyJ") {
		t.Fatalf("who: %s", body)
	}

	// Changed: the page shows it, the id stays, the token lent changes.
	if _, body, _ := tw.do("GET", "/settings/signins/company/edit", nil, nil); !strings.Contains(body, `value="the-client"`) || !strings.Contains(body, "readonly") {
		t.Fatalf("edit page: %s", body)
	}
	form.Set("lends", "access")
	form.Set("name", "other")
	if _, body, h := tw.post("/settings/signins/company", form, csrf); h.Get("HX-Redirect") != "/settings/connections/company" {
		t.Fatalf("edit: %s", body)
	}
	if p := signInProviderOf("company"); p.Lends != tokenAccess || signInProviderOf("other") != nil {
		t.Fatalf("edited %+v", p)
	}

	// Removed with its accounts.
	if _, _, h := tw.post("/settings/signins/company/delete", nil, csrf); h.Get("HX-Redirect") == "" {
		t.Fatal("not removed")
	}
	if _, ok := c.connectionOf("company", "sam@example.org"); ok || signInProviderOf("company") != nil {
		t.Fatal("still there")
	}
}
