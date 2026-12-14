package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestPublicAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"1.1.1.1": true, "140.82.121.4": true, "2606:4700:4700::1111": true,
		"192.168.0.2": false, "192.168.0.1": false, "10.0.0.1": false, "172.16.5.4": false,
		"127.0.0.1": false, "::1": false, "169.254.169.254": false, "fe80::1": false,
		"100.64.0.1": false, "100.100.100.100": false, "fd00::1": false, "fc00::1": false,
		"0.0.0.0": false, "::": false, "224.0.0.1": false, "ff02::1": false, "255.255.255.255": false,
		"::ffff:192.168.0.1": false, "::ffff:1.1.1.1": true, "64:ff9b::c0a8:1": false, "2002:c0a8:1::1": false,
	} {
		if got := publicAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("publicAddr(%s) = %v", addr, got)
		}
	}
}

// The socket-level guard refuses a private address whatever resolved it.
func TestGuardControl(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	d := &net.Dialer{Control: guardControl}
	if c, err := d.Dial("tcp", l.Addr().String()); err == nil {
		c.Close()
		t.Fatal("dialed the loopback")
	}
}

// testRelay is a relay with a fake resolver, whose public addresses all
// lead to upstream, and one task, t-1, with secret s.
type testRelay struct {
	p      *egressProxy
	srv    *httptest.Server
	mu     sync.Mutex
	dialed []string
	// endpointDialed are the addresses dialed as a declared model server.
	endpointDialed []string
	logs           []string
	rule           EgressRule
	lookups        int
	accessHosts    []string // its accesses (egress_access_test.go)
	ca             *taskCA
	tunnels        []string // its SSH accesses (egress_ssh_test.go)
	modelKey       string   // egress_guard_test.go
}

func newTestRelay(t *testing.T, upstream string, resolve func(n int, host string) []string) *testRelay {
	r := &testRelay{}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "device listener") }))
	t.Cleanup(listener.Close)
	seen := map[string]bool{}
	r.p = newEgressProxy(func(id, secret string) (*egressTask, bool) {
		if id != "t-1" || secret != "s" {
			return nil, false
		}
		return &egressTask{id: id, rule: r.rule, accessHosts: r.accessHosts, ca: r.ca, tunnels: r.tunnels, modelKey: r.modelKey, seen: func(h string) bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			if seen[h] {
				return false
			}
			seen[h] = true
			return true
		}}, true
	}, []string{"eriphe-device:8790"}, listener.Listener.Addr().String())
	r.p.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		r.mu.Lock()
		r.lookups++
		n := r.lookups
		r.mu.Unlock()
		var out []netip.Addr
		for _, a := range resolve(n, host) {
			out = append(out, netip.MustParseAddr(a))
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("no such host %s", host)
		}
		return out, nil
	}
	r.p.dialPublic = func(ctx context.Context, network, addr string) (net.Conn, error) {
		r.mu.Lock()
		r.dialed = append(r.dialed, addr)
		r.mu.Unlock()
		var d net.Dialer
		return d.DialContext(ctx, network, upstream)
	}
	r.p.dialEndpoint = func(ctx context.Context, network, addr string) (net.Conn, error) {
		r.mu.Lock()
		r.endpointDialed = append(r.endpointDialed, addr)
		r.mu.Unlock()
		var d net.Dialer
		return d.DialContext(ctx, network, upstream)
	}
	r.p.logf = func(format string, args ...any) {
		r.mu.Lock()
		r.logs = append(r.logs, fmt.Sprintf(format, args...))
		r.mu.Unlock()
	}
	r.srv = httptest.NewServer(r.p)
	t.Cleanup(r.srv.Close)
	return r
}

func basic(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

// connect sends a CONNECT through the relay and returns the status, and the
// tunnel when it is open.
func (r *testRelay) connect(t *testing.T, target, auth string) (int, net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", r.srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", target, target)
	if auth != "" {
		fmt.Fprintf(c, "Proxy-Authorization: %s\r\n", auth)
	}
	io.WriteString(c, "\r\n")
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		c.Close()
		return resp.StatusCode, nil, nil
	}
	t.Cleanup(func() { c.Close() })
	return resp.StatusCode, c, br
}

func upstreamServer(t *testing.T) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "upstream host=%s proxy-auth=%q", r.Host, r.Header.Get("Proxy-Authorization"))
	}))
	t.Cleanup(s.Close)
	return s
}

func public(int, string) []string { return []string{"140.82.121.4"} }

func TestEgressAuth(t *testing.T) {
	r := newTestRelay(t, upstreamServer(t).Listener.Addr().String(), public)
	for _, auth := range []string{"", basic("t-1", "wrong"), basic("t-2", "s"), "Bearer s"} {
		if code, _, _ := r.connect(t, "github.com:443", auth); code != http.StatusProxyAuthRequired {
			t.Errorf("auth %q: %d", auth, code)
		}
	}
	// A plain request too, and the challenge clients like git wait for.
	resp := proxyGet(t, r, "http://example.com/", "")
	if resp.StatusCode != http.StatusProxyAuthRequired || !strings.HasPrefix(resp.Header.Get("Proxy-Authenticate"), "Basic") {
		t.Errorf("plain without auth: %d %v", resp.StatusCode, resp.Header)
	}
}

func proxyGet(t *testing.T, r *testRelay, target, auth string) *http.Response {
	t.Helper()
	c, err := net.Dial("tcp", r.srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	u, _ := url.Parse(target)
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n", target, u.Host)
	if auth != "" {
		fmt.Fprintf(c, "Proxy-Authorization: %s\r\n", auth)
	}
	io.WriteString(c, "\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func body(resp *http.Response) string {
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func TestEgressConnect(t *testing.T) {
	r := newTestRelay(t, upstreamServer(t).Listener.Addr().String(), public)
	code, c, br := r.connect(t, "github.com:443", basic("t-1", "s"))
	if code != http.StatusOK {
		t.Fatalf("CONNECT: %d", code)
	}
	// Through the tunnel, any protocol: here HTTP to the fake upstream.
	io.WriteString(c, "GET / HTTP/1.1\r\nHost: github.com\r\nConnection: close\r\n\r\n")
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b := body(resp); !strings.Contains(b, "upstream host=github.com") {
		t.Errorf("through the tunnel: %s", b)
	}
	if len(r.dialed) != 1 || r.dialed[0] != "140.82.121.4:443" {
		t.Errorf("dialed %v", r.dialed)
	}
	// One log line per host, however many connections.
	r.connect(t, "github.com:443", basic("t-1", "s"))
	if len(r.logs) != 1 || r.logs[0] != "task t-1: egress to github.com" {
		t.Errorf("logs = %q", r.logs)
	}
}

func TestEgressPlainHTTP(t *testing.T) {
	r := newTestRelay(t, upstreamServer(t).Listener.Addr().String(), public)
	resp := proxyGet(t, r, "http://example.com/x", basic("t-1", "s"))
	b := body(resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(b, "upstream host=example.com") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if !strings.Contains(b, `proxy-auth=""`) {
		t.Errorf("the task's credentials went upstream: %s", b)
	}
	if len(r.dialed) != 1 || r.dialed[0] != "140.82.121.4:80" {
		t.Errorf("dialed %v", r.dialed)
	}
}

func TestEgressRefusesPrivate(t *testing.T) {
	r := newTestRelay(t, upstreamServer(t).Listener.Addr().String(), func(_ int, host string) []string {
		switch host {
		case "nas.lan":
			return []string{"192.168.0.2"}
		case "192.168.0.1.nip.io": // a name made to resolve to the router
			return []string{"192.168.0.1"}
		case "metadata.example":
			return []string{"169.254.169.254"}
		case "mixed.example":
			return []string{"10.0.0.7", "140.82.121.4"}
		}
		return nil
	})
	auth := basic("t-1", "s")
	for _, target := range []string{"192.168.0.2:443", "192.168.0.1:80", "169.254.169.254:80", "[::1]:443", "127.0.0.1:443",
		"[fd00::1]:443", "100.100.100.100:443", "nas.lan:443", "192.168.0.1.nip.io:443", "metadata.example:80"} {
		if code, _, _ := r.connect(t, target, auth); code != http.StatusForbidden {
			t.Errorf("CONNECT %s: %d", target, code)
		}
	}
	if resp := proxyGet(t, r, "http://169.254.169.254/latest/meta-data/", auth); resp.StatusCode != http.StatusForbidden {
		t.Errorf("plain metadata: %d", resp.StatusCode)
	}
	if len(r.dialed) != 0 {
		t.Errorf("dialed %v", r.dialed)
	}
	// Only the public address of a name that has both.
	if code, _, _ := r.connect(t, "mixed.example:443", auth); code != http.StatusOK || len(r.dialed) != 1 || r.dialed[0] != "140.82.121.4:443" {
		t.Errorf("mixed: %d, dialed %v", code, r.dialed)
	}
}

// DNS rebinding: a name public when checked, private right after. The relay
// resolves once per connection and dials the address it checked.
func TestEgressRebinding(t *testing.T) {
	r := newTestRelay(t, upstreamServer(t).Listener.Addr().String(), func(n int, _ string) []string {
		if n%2 == 1 {
			return []string{"140.82.121.4"}
		}
		return []string{"192.168.0.1"}
	})
	auth := basic("t-1", "s")
	if code, _, _ := r.connect(t, "rebind.example:443", auth); code != http.StatusOK {
		t.Fatalf("first: %d", code)
	}
	if code, _, _ := r.connect(t, "rebind.example:443", auth); code != http.StatusForbidden {
		t.Errorf("rebound: %d", code)
	}
	if r.lookups != 2 || len(r.dialed) != 1 || r.dialed[0] != "140.82.121.4:443" {
		t.Errorf("lookups %d, dialed %v", r.lookups, r.dialed)
	}
}

func TestEgressRules(t *testing.T) {
	r := newTestRelay(t, upstreamServer(t).Listener.Addr().String(), public)
	auth := basic("t-1", "s")
	if code, _, _ := r.connect(t, "github.com:22", auth); code != http.StatusForbidden {
		t.Errorf("port 22: %d", code)
	}
}

// A self-hosted model server on the LAN: its declared host:port is
// reachable, and nothing else of the LAN, not even another port of it.
func TestEgressModelServer(t *testing.T) {
	r := newTestRelay(t, upstreamServer(t).Listener.Addr().String(), func(_ int, host string) []string {
		switch host {
		case "llm.lan":
			return []string{"192.168.1.20"}
		case "evil.lan":
			return []string{"127.0.0.1", "169.254.169.254"}
		}
		return []string{"140.82.121.4"}
	})
	auth := basic("t-1", "s")
	r.rule = EgressRule{Endpoints: []string{"192.168.1.20:11434", "LLM.lan.:8000", "evil.lan:80",
		"127.0.0.1:11434", "169.254.169.254:80", "[fe80::1]:11434", "0.0.0.0:11434", "224.0.0.1:11434"}}
	// The declared server, by address and by name, CONNECT and plain HTTP.
	if code, _, _ := r.connect(t, "192.168.1.20:11434", auth); code != http.StatusOK {
		t.Errorf("declared address: %d", code)
	}
	if code, _, _ := r.connect(t, "llm.lan:8000", auth); code != http.StatusOK {
		t.Errorf("declared name: %d", code)
	}
	resp := proxyGet(t, r, "http://192.168.1.20:11434/v1/models", auth)
	if b := body(resp); resp.StatusCode != http.StatusOK || !strings.Contains(b, "upstream host=192.168.1.20:11434") {
		t.Errorf("plain http: %d %s", resp.StatusCode, b)
	}
	if want := []string{"192.168.1.20:11434", "192.168.1.20:8000", "192.168.1.20:11434"}; !slices.Equal(r.endpointDialed, want) {
		t.Errorf("dialed %v, want %v", r.endpointDialed, want)
	}
	// Another port of the same machine, another machine of the LAN, the
	// name on another port, and declared addresses that are the device
	// itself, the cloud's metadata, unspecified or multicast: refused.
	for _, target := range []string{"192.168.1.20:22", "192.168.1.20:443", "192.168.1.21:11434", "192.168.1.1:80", "llm.lan:11434",
		"evil.lan:80", "127.0.0.1:11434", "169.254.169.254:80", "[fe80::1]:11434", "0.0.0.0:11434", "224.0.0.1:11434"} {
		if code, _, _ := r.connect(t, target, auth); code != http.StatusForbidden {
			t.Errorf("CONNECT %s: %d", target, code)
		}
	}
	if resp := proxyGet(t, r, "http://169.254.169.254/latest/meta-data/", auth); resp.StatusCode != http.StatusForbidden {
		t.Errorf("plain metadata: %d", resp.StatusCode)
	}
	if len(r.endpointDialed) != 3 || len(r.dialed) != 0 {
		t.Errorf("dialed %v, as endpoints %v", r.dialed, r.endpointDialed)
	}
	// Endpoints are not an allowlist: the rest of the Internet is as before.
	if code, _, _ := r.connect(t, "github.com:443", auth); code != http.StatusOK {
		t.Errorf("internet: %d", code)
	}
}

// A task with no Internet reaches its model's provider over HTTPS, its model
// server and the device, and nothing else: a name refused is not looked up.
func TestEgressClosed(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer origin.Close()
	r := newTestRelay(t, origin.Listener.Addr().String(), func(int, string) []string { return []string{"140.82.121.4"} })
	r.rule = EgressRule{Closed: true, Hosts: []string{"api.model.example"}, Endpoints: []string{"192.168.1.20:11434"}}
	var err error
	if r.ca, err = newTaskCA("t-1"); err != nil {
		t.Fatal(err)
	}
	r.accessHosts = []string{"registry.example:443"}
	r.p.access = http.NotFoundHandler()
	auth := basic("t-1", "s")
	for _, target := range []string{"registry.example:443", "api.model.example:443", "API.model.example.:443", "192.168.1.20:11434", "eriphe-device:8790"} {
		if code, _, _ := r.connect(t, target, auth); code != http.StatusOK {
			t.Errorf("CONNECT %s: %d", target, code)
		}
	}
	lookups := r.lookups
	for _, target := range []string{"example.org:443", "api.model.example:80", "x.api.model.example:443", "api.model.example.evil.example:443", "140.82.121.4:443"} {
		if code, _, _ := r.connect(t, target, auth); code != http.StatusForbidden {
			t.Errorf("CONNECT %s: %d", target, code)
		}
	}
	if resp := proxyGet(t, r, "http://example.org/?q=secret", auth); resp.StatusCode != http.StatusForbidden {
		t.Errorf("plain HTTP: %d", resp.StatusCode)
	}
	if r.lookups != lookups {
		t.Errorf("%d names looked up for refused hosts", r.lookups-lookups)
	}
}

func TestEndpointControl(t *testing.T) {
	for addr, ok := range map[string]bool{"192.168.1.20:11434": true, "10.0.0.5:8000": true, "140.82.121.4:443": true, "[fd00::5]:8000": true,
		"127.0.0.1:11434": false, "[::1]:11434": false, "169.254.169.254:80": false, "[fe80::1]:80": false, "0.0.0.0:80": false,
		"0.1.2.3:80": false, "224.0.0.1:80": false, "255.255.255.255:80": false, "[::]:80": false, "[::ffff:127.0.0.1]:80": false} {
		if err := endpointControl("tcp", addr, nil); (err == nil) != ok {
			t.Errorf("%s: %v", addr, err)
		}
	}
}

// The device's own listener, named as in the callback URL, is reachable
// through the relay: for a client that ignores NO_PROXY.
func TestEgressSelf(t *testing.T) {
	r := newTestRelay(t, upstreamServer(t).Listener.Addr().String(), func(int, string) []string { return []string{"172.18.0.2"} })
	resp := proxyGet(t, r, "http://eriphe-device:8790/perm/t-1/mcp", basic("t-1", "s"))
	if b := body(resp); resp.StatusCode != 200 || b != "device listener" {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
	if code, _, _ := r.connect(t, "eriphe-device:8791", basic("t-1", "s")); code != http.StatusForbidden {
		t.Errorf("another port of the device: %d", code)
	}
}

func TestEgressAuthorizer(t *testing.T) {
	n := newDevice(options{})
	task := &Task{ID: "t-1", secret: "s", State: stateRunning}
	n.tasks["t-1"] = task
	if et, ok := n.egressAuthorizer("t-1", "s"); !ok || len(et.rule.Endpoints) != 0 {
		t.Errorf("default rule: %v %+v", ok, et)
	}
	task.Spec.Egress = &EgressRule{Endpoints: []string{"192.0.2.10:11434"}}
	if et, ok := n.egressAuthorizer("t-1", "s"); !ok || len(et.rule.Endpoints) != 1 {
		t.Errorf("spec rule: %+v", et)
	}
	if _, ok := n.egressAuthorizer("t-1", "x"); ok {
		t.Error("wrong secret accepted")
	}
	task.State = stateStopped
	if _, ok := n.egressAuthorizer("t-1", "s"); ok {
		t.Error("a finished task still has egress")
	}
	if !task.egressSeen("a") || task.egressSeen("a") {
		t.Error("egressSeen")
	}
}

func TestEgressEnv(t *testing.T) {
	n := newDevice(options{callbackURL: "http://host.docker.internal:8790", listenAddr: "172.17.0.1:8790", egressPort: "8791"})
	task := &Task{ID: "t-1", secret: "s"}
	env := n.egressEnv(task)
	if env["https_proxy"] != "http://t-1:s@host.docker.internal:8791" || env["no_proxy"] != "host.docker.internal,localhost,127.0.0.1,172.17.0.1" {
		t.Errorf("env = %v", env)
	}
	// The brain goes out through the relay too, its MCP servers direct.
	task.Spec.SystemNetwork = true
	task.Spec.MCPServers = map[string]any{"eriphe-core": map[string]any{"type": "http", "url": "http://eriphe-core:8800/mcp"}}
	if env := n.egressEnv(task); env["https_proxy"] == "" || !strings.HasSuffix(env["no_proxy"], ",eriphe-core") {
		t.Errorf("the brain: %v", env)
	}
	n.opt.egressPort = ""
	if env := n.egressEnv(&Task{ID: "t-2"}); env != nil {
		t.Errorf("no relay: %v", env)
	}
}

func TestEgressListenAddr(t *testing.T) {
	if got, _ := egressListenAddr(":8791", "172.18.0.2:8790"); got != "172.18.0.2:8791" {
		t.Errorf("got %s", got)
	}
	if got, _ := egressListenAddr("0.0.0.0:9000", "172.18.0.2:8790"); got != "0.0.0.0:9000" {
		t.Errorf("got %s", got)
	}
}

// The docker CLI gets the task's env to pass it on: a tcp daemon must be in
// NO_PROXY, or the CLI would dial it through the relay.
func TestDockerDaemonHost(t *testing.T) {
	for in, want := range map[string]string{
		"tcp://eriphe-docker-proxy:2375": "eriphe-docker-proxy",
		"unix:///var/run/docker.sock":    "",
		"":                               "",
	} {
		if got := dockerDaemonHost(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
