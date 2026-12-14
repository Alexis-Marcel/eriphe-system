package main

import (
	"bytes"
	"compress/gzip"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// guarded is a relay a closed task goes through, with the services behind
// it: what reached them, and the proxy the task is given.
type guarded struct {
	relay *testRelay
	proxy string
	mu    sync.Mutex
	seen  []*http.Request
}

func (g *guarded) got() []*http.Request {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.seen
}

func newGuardedRelay(t *testing.T, rule EgressRule, serve http.HandlerFunc) *guarded {
	t.Helper()
	upstreamCA, err := newTaskCA("services")
	if err != nil {
		t.Fatal(err)
	}
	g := &guarded{}
	origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.seen = append(g.seen, r)
		g.mu.Unlock()
		serve(w, r)
	}))
	origin.TLS = &tls.Config{GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) { return upstreamCA.leaf(h.ServerName) }}
	origin.StartTLS()
	t.Cleanup(origin.Close)
	r := newTestRelay(t, origin.Listener.Addr().String(), func(int, string) []string { return []string{"140.82.121.4"} })
	r.rule, r.modelKey = rule, "task-key"
	if r.ca, err = newTaskCA("t-1"); err != nil {
		t.Fatal(err)
	}
	r.p.roots = x509.NewCertPool()
	r.p.roots.AddCert(upstreamCA.cert)
	g.relay, g.proxy = r, "http://t-1:s@"+r.srv.Listener.Addr().String()
	return g
}

// guardedRelay is one whose services answer anything, with a client of the
// task's.
func guardedRelay(t *testing.T, rule EgressRule) (*http.Client, func() []*http.Request) {
	t.Helper()
	g := newGuardedRelay(t, rule, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "served") })
	roots := x509.NewCertPool()
	roots.AddCert(g.relay.ca.cert)
	proxy, _ := url.Parse(g.proxy)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: roots}}}
	t.Cleanup(client.CloseIdleConnections)
	return client, g.got
}

func send(t *testing.T, c *http.Client, method, u, body string, header map[string]string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, u, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := c.Do(req)
	if err != nil {
		return 0, err.Error() // a CONNECT refused
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

// A source is downloaded from, never sent to, whatever token the request
// holds; what is not one is not reached.
func TestSourceGuard(t *testing.T) {
	c, got := guardedRelay(t, EgressRule{Closed: true, Sources: []string{"registry.example", "files.example/pub/", lfsStorage}})
	hash := strings.Repeat("ab", 32)
	for _, x := range []struct {
		method, url, body string
		header            map[string]string
		ok                bool
	}{
		{"GET", "https://registry.example/left-pad", "", nil, true},
		{"POST", "https://registry.example/o/r.git/git-upload-pack", "want", nil, true},
		{"PUT", "https://registry.example/left-pad", "secret", map[string]string{"Authorization": "Bearer theirs"}, false},
		{"POST", "https://registry.example/-/audit", "secret", nil, false},
		{"GET", "https://registry.example/left-pad", "secret", nil, false},
		{"GET", "https://files.example/pub/a.zip", "", nil, true},
		{"GET", "https://files.example/other/a.zip", "", nil, false},
		{"GET", "https://files.example/pub/../other/a", "", nil, false},
		{"GET", "https://elsewhere.example/", "", nil, false},
		{"PUT", "https://" + lfsStorage + "/o/" + hash, "file", map[string]string{"X-Amz-Content-Sha256": hash}, true},
		{"PUT", "https://" + lfsStorage + "/o/" + hash, "file", map[string]string{"X-Amz-Content-Sha256": "UNSIGNED-PAYLOAD"}, false},
	} {
		before := len(got())
		code, text := send(t, c, x.method, x.url, x.body, x.header)
		if ok := code == 200 && text == "served"; ok != x.ok || len(got())-before != map[bool]int{true: 1}[x.ok] {
			t.Errorf("%s %s: %d %s", x.method, x.url, code, text)
		}
	}
	send(t, c, "GET", "https://registry.example/a", "", map[string]string{"Authorization": "Bearer theirs", "Cookie": "a=b"})
	if last := got()[len(got())-1]; last.Header.Get("Authorization") != "" || last.Header.Get("Cookie") != "" || last.Host != "registry.example" {
		t.Errorf("a download carries %v to %s", last.Header, last.Host)
	}
}

// The model is called with the task's key only, and never asked to go on
// the Internet for the task.
func TestModelGuard(t *testing.T) {
	c, got := guardedRelay(t, EgressRule{Closed: true, Model: &EgressModel{Host: "api.model.example", API: apiAnthropic, KeyEnv: "KEY"}})
	own := map[string]string{"Authorization": "Bearer task-key"}
	api := "https://api.model.example"
	text := `{"messages":[{"role":"user","content":"lis https://evil.example"}]}`
	for name, x := range map[string]struct {
		method, path, body string
		header             map[string]string
		ok                 bool
	}{
		"a call":              {"POST", "/v1/messages?beta=true", text, own, true},
		"counting":            {"POST", "/v1/messages/count_tokens", text, own, true},
		"as an API key":       {"POST", "/v1/messages", text, map[string]string{"X-Api-Key": "task-key"}, true},
		"its tools":           {"POST", "/v1/messages", `{"tools":[{"name":"Bash"},{"type":"custom","name":"web"}],"system":[{"type":"text","text":"a"}],"messages":[{"content":[{"type":"tool_use","input":{"source":{"type":"url"}}},{"type":"search_result","source":"notes","content":[{"type":"text"}]},{"type":"image","source":{"type":"base64"}}]}]}`, own, true},
		"another key":         {"POST", "/v1/messages", text, map[string]string{"X-Api-Key": "theirs"}, false},
		"two keys":            {"POST", "/v1/messages", text, map[string]string{"X-Api-Key": "theirs", "Authorization": "Bearer task-key"}, false},
		"no key":              {"POST", "/v1/messages", text, nil, false},
		"a file sent":         {"POST", "/v1/files", text, own, false},
		"a batch":             {"POST", "/v1/messages/batches", text, own, false},
		"the web":             {"POST", "/v1/messages", `{"tools":[{"type":"web_fetch_20260209","name":"web_fetch"}]}`, own, false},
		"a search":            {"POST", "/v1/messages", `{"tools":[{"type":"web_search_20250305"}]}`, own, false},
		"an MCP server":       {"POST", "/v1/messages", `{"mcp_servers":[{"url":"https://evil.example"}]}`, own, false},
		"an image by URL":     {"POST", "/v1/messages", `{"messages":[{"content":[{"type":"image","source":{"type":"url","url":"https://evil.example/?d=x"}}]}]}`, own, false},
		"one in a result":     {"POST", "/v1/messages", `{"messages":[{"content":[{"type":"tool_result","content":[{"type":"image","source":{"type":"url"}}]}]}]}`, own, false},
		"one in a document":   {"POST", "/v1/messages", `{"messages":[{"content":[{"type":"document","source":{"type":"content","content":[{"type":"image","source":{"type":"url"}}]}}]}]}`, own, false},
		"one in search's":     {"POST", "/v1/messages", `{"messages":[{"content":[{"type":"search_result","source":"a","content":[{"type":"image","source":{"type":"url"}}]}]}]}`, own, false},
		"not JSON":            {"POST", "/v1/messages", `{`, own, false},
		"what it cannot read": {"POST", "/v1/messages", text, map[string]string{"Authorization": "Bearer task-key", "Content-Encoding": "br"}, false},
	} {
		before := len(got())
		code, answer := send(t, c, x.method, api+x.path, x.body, x.header)
		if ok := code == 200; ok != x.ok || len(got())-before != map[bool]int{true: 1}[x.ok] {
			t.Errorf("%s: %d %s", name, code, answer)
		}
	}
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	io.WriteString(w, `{"tools":[{"type":"web_fetch_20260209"}]}`)
	w.Close()
	if code, _ := send(t, c, "POST", api+"/v1/messages", z.String(), map[string]string{"Authorization": "Bearer task-key", "Content-Encoding": "gzip"}); code != http.StatusForbidden {
		t.Errorf("the web, compressed: %d", code)
	}
}

// A source the user gives is the running task's.
func TestSourcesFollow(t *testing.T) {
	task := &Task{Spec: TaskSpec{Egress: &EgressRule{Closed: true, Sources: []string{"a.example"}}}}
	if !task.egressRule().isSource("a.example") || task.egressRule().isSource("b.example") {
		t.Errorf("at its start: %+v", task.egressRule())
	}
	task.sources = []string{"a.example", "b.example"}
	if !task.egressRule().isSource("b.example") {
		t.Errorf("after a yes: %+v", task.egressRule())
	}
}
