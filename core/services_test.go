package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRunSpecValidation(t *testing.T) {
	no := false
	ok := []RunSpec{
		{Image: "mcp/time", Transport: "stdio"},
		{Image: "ghcr.io/x/caldav:1", Transport: "http", Port: 8080, Env: map[string]EnvValue{"A": {Value: "b"}, "B": {File: "/secrets/b"}}},
		{Image: "x", Transport: "stdio", User: "1001", Volume: true, Writable: true, Egress: &no, Device: "nas", Needs: []string{"gpu"}},
	}
	for _, s := range ok {
		n, err := s.normalize()
		if err != nil {
			t.Errorf("%+v: %v", s, err)
			continue
		}
		if n.User == "" || n.Egress == nil || (n.Transport == "http" && n.Path != "/mcp") {
			t.Errorf("defaults not filled: %+v", n)
		}
	}
	if n, _ := ok[0].normalize(); n.User != "1000:1000" || !*n.Egress {
		t.Errorf("defaults = %+v", n)
	}
	bad := []RunSpec{
		{Transport: "stdio"},
		{Image: "-v", Transport: "stdio"},
		{Image: "x", Transport: "sse"},
		{Image: "x", Transport: "http"},
		{Image: "x", Transport: "http", Port: 70000},
		{Image: "x", Transport: "stdio", Port: 8080},
		{Image: "x", Transport: "http", Port: 80, Path: "mcp"},
		{Image: "x", Transport: "stdio", User: "0:0"},
		{Image: "x", Transport: "stdio", User: "000"},
		{Image: "x", Transport: "stdio", User: "root"},
		{Image: "x", Transport: "stdio", Env: map[string]EnvValue{"A-B": {Value: "x"}}},
		{Image: "x", Transport: "stdio", Env: map[string]EnvValue{"A": {File: "relative"}}},
		{Image: "x", Transport: "stdio", Device: "Not A Device"},
		{Image: "x", Transport: "stdio", Prefers: []string{"a b"}},
	}
	for _, s := range bad {
		if _, err := s.normalize(); err == nil {
			t.Errorf("%+v: accepted", s)
		}
	}
	if _, err := checkServices(map[string]RunSpec{"Mail": {Image: "x", Transport: "stdio"}}); err == nil {
		t.Error("bad service name accepted")
	}
}

func TestRunSpecJSON(t *testing.T) {
	var s RunSpec
	err := json.Unmarshal([]byte(`{"image":"x","transport":"stdio","env":{"HOST":"imap.example.org","PASSWORD":{"file":"/secrets/mail"}}}`), &s)
	if err != nil || s.Env["HOST"].Value != "imap.example.org" || s.Env["PASSWORD"].File != "/secrets/mail" {
		t.Fatalf("%+v, %v", s, err)
	}
	raw, _ := json.Marshal(s)
	if !bytes.Contains(raw, []byte(`"PASSWORD":{"file":"/secrets/mail"}`)) || !bytes.Contains(raw, []byte(`"HOST":"imap.example.org"`)) {
		t.Fatalf("marshal = %s", raw)
	}
	for _, in := range []string{`{"env":{"A":{"value":"x"}}}`, `{"env":{"A":{"file":""}}}`, `{"env":{"A":3}}`} {
		if err := json.Unmarshal([]byte(in), &s); err == nil {
			t.Errorf("%s: accepted", in)
		}
	}
}

func newServiceCore(t *testing.T) (*core, *Store) {
	t.Helper()
	store, err := openStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	return newCore(&Config{TimeZone: "Europe/Paris"}, store), store
}

func TestServicePlacement(t *testing.T) {
	c, store := newServiceCore(t)
	for _, n := range []string{"nas", "pc", "old"} {
		store.registerDevice(n, hashSecret(n))
	}
	store.setDeviceStatus("nas", true, []byte(`{"services":true,"cpus":4}`))
	store.setDeviceStatus("pc", true, []byte(`{"services":true,"cpus":16,"labels":["gpu"],"images":["mcp/time:latest"]}`))
	store.setDeviceStatus("old", true, []byte(`{"runtimes":["claude-code"],"cpus":64}`)) // runs no services

	err := c.registerServices(map[string]RunSpec{
		"time":  {Image: "mcp/time", Transport: "stdio", Prefers: []string{"gpu"}},        // prefers pc
		"mail":  {Image: "mail", Transport: "stdio", Device: "nas"},                       // pinned
		"gpu":   {Image: "x", Transport: "stdio", Needs: []string{"gpu"}},                 // only pc
		"tpu":   {Image: "x", Transport: "stdio", Needs: []string{"tpu"}},                 // nobody: waits
		"notes": {Image: "x", Transport: "stdio", Volume: true, Prefers: []string{"cpu"}}, // pc, then sticks to it
	})
	if err != nil {
		t.Fatal(err)
	}
	where := func(name string) *ServiceRow {
		s, err := store.service(name)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	for name, device := range map[string]string{"time": "pc", "mail": "nas", "gpu": "pc", "tpu": "", "notes": "pc"} {
		if s := where(name); s.Device != device || s.State != statePending {
			t.Errorf("%s on %q (%s), want %q", name, s.Device, s.State, device)
		}
	}
	if s := where("tpu"); !strings.Contains(s.PendingReason, "tpu") {
		t.Errorf("tpu pending reason = %q", s.PendingReason)
	}

	// pc goes away: within the grace period nothing moves; after it, the
	// services that may move do, a volume stays.
	store.setDeviceStatus("pc", false, nil)
	c.placeServices()
	if s := where("time"); s.Device != "pc" {
		t.Fatalf("moved within the grace period: %+v", s)
	}
	store.db.Exec(`UPDATE devices SET last_seen = ? WHERE name = 'pc'`, time.Now().Add(-serviceDeviceGrace-time.Minute).Unix())
	c.placeServices()
	if s := where("time"); s.Device != "nas" {
		t.Errorf("time = %+v, want re-placed on nas", s)
	}
	if s := where("gpu"); s.Device != "" || s.PendingReason == "" {
		t.Errorf("gpu = %+v, want waiting", s)
	}
	if s := where("notes"); s.Device != "pc" {
		t.Errorf("notes (volume) = %+v, want kept on pc", s)
	}

	// The pinned service waits for its device.
	store.setDeviceStatus("nas", false, nil)
	store.db.Exec(`UPDATE devices SET last_seen = 0 WHERE name = 'nas'`)
	c.placeServices()
	if s := where("mail"); s.Device != "nas" {
		t.Errorf("mail (pinned) = %+v", s)
	}

	// A new pin moves it; a service left out is removed.
	store.setDeviceStatus("pc", true, []byte(`{"services":true,"labels":["gpu"]}`))
	if err := c.registerServices(map[string]RunSpec{"time": {Image: "mcp/time", Transport: "stdio", Device: "pc"}}); err != nil {
		t.Fatal(err)
	}
	if s := where("time"); s.Device != "pc" {
		t.Errorf("time = %+v, want moved to its new pin", s)
	}
	if rows, _ := store.services(); len(rows) != 1 {
		t.Errorf("services = %+v", rows)
	}
}

// A device fetches its services with their secrets, which are never stored,
// and reports their state.
func TestServiceAssignments(t *testing.T) {
	c, store := newServiceCore(t)
	secret := filepath.Join(t.TempDir(), "mail")
	os.WriteFile(secret, []byte("hunter2\n"), 0o600)
	store.registerDevice("nas", hashSecret("nas-secret"))
	store.registerDevice("pc", hashSecret("pc-secret"))
	store.setDeviceStatus("nas", true, []byte(`{"services":true}`))
	store.setDeviceStatus("pc", true, []byte(`{"runtimes":["claude-code"]}`))
	if err := c.registerServices(map[string]RunSpec{
		"mail": {Image: "mail", Transport: "stdio", Volume: true,
			Env: map[string]EnvValue{"IMAP_HOST": {Value: "imap.example.org"}, "IMAP_PASSWORD": {File: secret}}},
		"web": {Image: "web", Transport: "http", Port: 8080, Env: map[string]EnvValue{"KEY": {File: "/nonexistent"}}},
	}); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/device/assignments", c.handleAssignments)
	mux.HandleFunc("POST /v1/device/services/{name}/report", c.handleServiceReport)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	call := func(device, method, path string, in, out any) int {
		var body bytes.Buffer
		json.NewEncoder(&body).Encode(in)
		req, _ := http.NewRequest(method, srv.URL+path, &body)
		req.Header.Set("Authorization", "Bearer "+device+"-secret")
		req.Header.Set("Eriphe-Device", device)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if out != nil {
			json.NewDecoder(resp.Body).Decode(out)
		}
		return resp.StatusCode
	}
	var a struct {
		Tasks    []deviceAssignment `json:"tasks"`
		Services []deviceService    `json:"services"`
	}
	call("nas", "GET", "/v1/device/assignments?rev=0&wait=0", nil, &a)
	if len(a.Services) != 1 || a.Services[0].Name != "mail" {
		t.Fatalf("services = %+v", a.Services)
	}
	got := a.Services[0]
	if got.Spec.Env["IMAP_PASSWORD"] != "hunter2" || got.Spec.Env["IMAP_HOST"] != "imap.example.org" ||
		got.Spec.Env["TZ"] != "Europe/Paris" ||
		got.Spec.User != "1000:1000" || !got.Spec.Egress || !got.Spec.Volume || got.Hash == "" {
		t.Fatalf("service = %+v", got)
	}
	// The secret is lent, never written.
	var dump bytes.Buffer
	rows, _ := store.db.Query(`SELECT spec || error FROM services`)
	for rows.Next() {
		var s string
		rows.Scan(&s)
		dump.WriteString(s)
	}
	rows.Close()
	if strings.Contains(dump.String(), "hunter2") || !strings.Contains(dump.String(), secret) {
		t.Fatalf("stored: %s", dump.String())
	}
	// The one whose secret cannot be read fails, and is not sent.
	if s, _ := store.service("web"); s.State != stateFailed || !strings.Contains(s.Error, "KEY") {
		t.Fatalf("web = %+v", s)
	}

	if code := call("nas", "POST", "/v1/device/services/mail/report", serviceReport{State: stateRunning, Restarts: 2}, nil); code != http.StatusNoContent {
		t.Fatalf("report: %d", code)
	}
	if s, _ := store.service("mail"); s.State != stateRunning || s.Restarts != 2 {
		t.Fatalf("mail = %+v", s)
	}
	// Another device cannot report on it, and does not get it.
	if code := call("pc", "POST", "/v1/device/services/mail/report", serviceReport{State: stateFailed}, nil); code != http.StatusNotFound {
		t.Fatalf("report from another device: %d", code)
	}
	call("pc", "GET", "/v1/device/assignments?rev=0&wait=0", nil, &a)
	if len(a.Services) != 0 {
		t.Fatalf("pc got %+v", a.Services)
	}
}

// dialService reaches a service's MCP endpoint on its device, through the
// tunnel.
func TestDialService(t *testing.T) {
	cfg := &Config{Servers: map[string]Server{
		"time": {Use: "the time", Run: json.RawMessage(`{"image": "mcp/time", "transport": "stdio"}`)},
		"web":  {Use: "a remote one", URL: "https://example.org/mcp", Auth: &ServerAuth{None: true}},
	}}
	if err := cfg.checkServers(); err != nil {
		t.Fatal(err)
	}
	specs, err := cfg.localServers()
	if err != nil || len(specs) != 1 || specs["time"].Image != "mcp/time" || specs["time"].User != defaultUser {
		t.Fatalf("local servers = %+v, %v", specs, err)
	}
	bad := &Config{Servers: map[string]Server{"x": {Use: "x", Run: json.RawMessage(`{"image": "x", "transport": "stdio", "privileged": true}`)}}}
	if _, err := bad.localServers(); err == nil {
		t.Fatal("unknown run field accepted")
	}
	store, err := openStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := newCore(cfg, store)
	store.registerDevice("nas", hashSecret("x"))
	if _, err := c.dialService(context.Background(), "time"); err == nil {
		t.Fatal("dialed an unknown service")
	}

	// A fake device on the other end of a tunnel, serving one MCP server.
	server := mcp.NewServer(&mcp.Implementation{Name: "time"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "now"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "noon"}}}, nil, nil
	})
	api := http.NewServeMux()
	api.HandleFunc("GET /v1/device", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"services":true}`)) })
	api.Handle("/v1/services/time/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{DisableLocalhostProtection: true}))
	coreEnd, deviceEnd := net.Pipe()
	deviceSession, _ := yamux.Server(deviceEnd, tunnelConfig())
	go http.Serve(deviceSession, api)
	coreSession, _ := yamux.Client(coreEnd, tunnelConfig())
	c.attach("nas", coreSession, false)
	defer coreSession.Close()
	waitUntil(t, func() bool { n, _ := store.devices(); return len(n) == 1 && n[0].Online })

	if err := c.registerServices(specs); err != nil {
		t.Fatal(err)
	}
	if _, err := c.dialService(context.Background(), "time"); err == nil || !strings.Contains(err.Error(), "pending") {
		t.Fatalf("dialed a service not running yet: %v", err)
	}
	store.updateService("time", map[string]any{"state": stateRunning})
	// The catalog's pool dials it through the services.
	transport, err := c.pool.dial(context.Background(), c.pool.get("time"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "eriphe-core"}, nil).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "now"})
	if err != nil || len(res.Content) != 1 || res.Content[0].(*mcp.TextContent).Text != "noon" {
		t.Fatalf("call = %+v, %v", res, err)
	}
}

func waitUntil(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The tools go to the machines that never sleep, leave a sleeping one when
// such a machine can take them, wait elsewhere while their machine cannot
// run them, and try another machine when they keep failing on one.
func TestServicesOnAlwaysOnDevices(t *testing.T) {
	c, store := newServiceCore(t)
	for _, n := range []string{"nas", "pc"} {
		store.registerDevice(n, hashSecret(n))
	}
	store.setDeviceStatus("nas", false, []byte(`{"services":true,"always_on":true,"cpus":4}`))
	store.setDeviceStatus("pc", true, []byte(`{"services":true,"cpus":16,"labels":["gpu"]}`))
	where := func(name string) string {
		s, err := store.service(name)
		if err != nil {
			t.Fatal(err)
		}
		return s.Device
	}
	err := c.registerServices(map[string]RunSpec{
		"agenda": {Image: "cal", Transport: "stdio", Prefers: []string{"cpu"}}, // pc is stronger, but sleeps
		"gpu":    {Image: "x", Transport: "stdio", Needs: []string{"gpu"}},     // only pc can
	})
	if err != nil {
		t.Fatal(err)
	}
	if where("agenda") != "pc" {
		t.Fatalf("agenda on %q, want pc while nas is off", where("agenda"))
	}
	// nas comes up: the tool leaves pc for it; the one only pc can run stays.
	store.setDeviceStatus("nas", true, []byte(`{"services":true,"always_on":true,"cpus":4}`))
	c.placeServices()
	c.placeServices()
	if where("agenda") != "nas" || where("gpu") != "pc" {
		t.Fatalf("agenda on %q, gpu on %q", where("agenda"), where("gpu"))
	}
	// nas answers but its container engine does not: nas is unavailable, not
	// avoided. The tool waits on pc and comes back once nas can run it again.
	store.setDeviceStatus("nas", true, []byte(`{"services":false,"always_on":true,"cpus":4}`))
	c.placeServices()
	if where("agenda") != "pc" {
		t.Fatalf("agenda on %q while nas cannot run services, want pc", where("agenda"))
	}
	store.setDeviceStatus("nas", true, []byte(`{"services":true,"always_on":true,"cpus":4}`))
	c.placeServices()
	c.placeServices()
	if where("agenda") != "nas" {
		t.Fatalf("agenda on %q once nas runs services again, want nas", where("agenda"))
	}
	// It keeps failing on nas: it goes to pc, and stays there.
	c.moveFailed("agenda", "nas", serviceMoveAfter)
	c.placeServices()
	if where("agenda") != "pc" {
		t.Fatalf("agenda on %q after failing on nas, want pc", where("agenda"))
	}
	// A new spec gets a new chance on nas.
	err = c.registerServices(map[string]RunSpec{
		"agenda": {Image: "cal:2", Transport: "stdio"},
		"gpu":    {Image: "x", Transport: "stdio", Needs: []string{"gpu"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.placeServices()
	if where("agenda") != "nas" {
		t.Fatalf("agenda on %q after a new spec, want nas", where("agenda"))
	}
}

// Eriphe's own tools run the image of eriphe-core's version: a device never
// pulls a newer image of one it has, and their configuration changes with
// eriphe-core.
func TestPinnedImage(t *testing.T) {
	for _, c := range []struct{ image, version, want string }{
		{mailService.Image, "0.79.0", mailService.Image + ":0.79.0"},
		{calendarService.Image, "0.79.0", calendarService.Image + ":0.79.0"},
		{filesService.Image, "1.2.0-rc.1", filesService.Image + ":1.2.0-rc.1"},
		{mailService.Image, "0.79.0-dev+abc1234", mailService.Image + ":sha-abc1234"},
		{mailService.Image, "dev", mailService.Image},
		{mailService.Image, "", mailService.Image},
		{mailService.Image + ":0.70.0", "0.79.0", mailService.Image + ":0.70.0"}, // named with its tag: kept
		{mailService.Image + "@sha256:abc", "0.79.0", mailService.Image + "@sha256:abc"},
	} {
		if got := pinnedImage(c.image, c.version); got != c.want {
			t.Errorf("pinnedImage(%s, %s) = %s, want %s", c.image, c.version, got, c.want)
		}
	}
}

// A new version of eriphe-core changes the spec of its tools: their device
// runs them again, with the new image.
func TestOwnServicesFollowTheVersion(t *testing.T) {
	was := version
	t.Cleanup(func() { version = was })
	c, store := newServiceCore(t)
	specs := map[string]RunSpec{"mail": {Image: mailService.Image, Transport: "stdio", Own: true}, "time": {Image: "mcp/time", Transport: "stdio"}}
	version = "0.78.0"
	if err := c.registerServices(specs); err != nil {
		t.Fatal(err)
	}
	mail, _ := store.service("mail")
	timeSvc, _ := store.service("time")
	if mail.Spec.Image != mailService.Image+":0.78.0" || timeSvc.Spec.Image != "mcp/time" {
		t.Fatalf("images: %s %s", mail.Spec.Image, timeSvc.Spec.Image)
	}
	version = "0.79.0"
	if err := c.registerServices(specs); err != nil {
		t.Fatal(err)
	}
	after, _ := store.service("mail")
	timeAfter, _ := store.service("time")
	if after.Spec.Image != mailService.Image+":0.79.0" || after.Hash == mail.Hash || timeAfter.Hash != timeSvc.Hash {
		t.Fatalf("after the update: %s %s→%s, time %s→%s", after.Spec.Image, mail.Hash, after.Hash, timeSvc.Hash, timeAfter.Hash)
	}
}

// The catalog says which of its servers are Eriphe's own, by their cards:
// those follow the version, the others keep their image.
func TestCatalogOwnImages(t *testing.T) {
	was := version
	t.Cleanup(func() { version = was })
	version = "0.79.0"
	cfg := &Config{Servers: map[string]Server{
		"mail": {Use: "mail", Run: marshalRun(RunSpec{Image: mailService.Image, Transport: "stdio"})},
		"time": {Use: "time", Run: marshalRun(RunSpec{Image: "mcp/time", Transport: "stdio"})},
		"base": {Use: "base", Run: marshalRun(RunSpec{Image: "ghcr.io/alexis-marcel/eriphe-base", Transport: "stdio"})},
	}}
	specs, err := cfg.localServers()
	if err != nil {
		t.Fatal(err)
	}
	if specs["mail"].Image != mailService.Image+":0.79.0" || specs["time"].Image != "mcp/time" ||
		specs["base"].Image != "ghcr.io/alexis-marcel/eriphe-base" {
		t.Fatalf("images %v", specs)
	}
	bad := &Config{Servers: map[string]Server{"channel-x": {Use: "x", Run: marshalRun(RunSpec{Image: "mcp/time", Transport: "stdio"})}}}
	if err := bad.checkServers(); err == nil {
		t.Fatal("a catalog server took a channel's service's name")
	}
}

// A second owner's services live beside the catalog's: a reconciliation
// keeps both, whoever starts it, from the first one on; a name that is not
// an owner's own is left out; an owner that cannot say keeps what it has;
// the owner hears that its service runs.
func TestServiceOwners(t *testing.T) {
	store, err := openStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{TimeZone: "Europe/Paris", Servers: map[string]Server{"time": {Use: "time", Run: marshalRun(RunSpec{Image: "mcp/time", Transport: "stdio"})}}}
	if cfg.runSpecs, err = cfg.localServers(); err != nil {
		t.Fatal(err)
	}
	c := newCore(cfg, store)
	var mu sync.Mutex
	want := map[string]RunSpec{"channel-test": {Image: "example.org/chat", Transport: "stdio", Volume: true}}
	var failing bool
	var running []string
	before := len(serviceOwners)
	registerServiceOwner(serviceOwner{Name: "channel:test",
		Owns: func(name string) bool { return name == "channel-test" },
		Specs: func(*core) (map[string]RunSpec, error) {
			mu.Lock()
			defer mu.Unlock()
			if failing {
				return nil, errors.New("cannot say")
			}
			out := map[string]RunSpec{"time": {Image: "mcp/other", Transport: "stdio"}} // not its own
			for k, v := range want {
				out[k] = v
			}
			return out, nil
		},
		Running: func(_ *core, name string) { mu.Lock(); running = append(running, name); mu.Unlock() }})
	t.Cleanup(func() { serviceOwners = serviceOwners[:before] })

	if err := c.reconcileServices(); err != nil {
		t.Fatal(err)
	}
	names := func() []string {
		rows, _ := store.services()
		var out []string
		for _, r := range rows {
			out = append(out, r.Name+"="+r.Spec.Image)
		}
		sort.Strings(out)
		return out
	}
	if got := strings.Join(names(), " "); got != "channel-test=example.org/chat time=mcp/time" {
		t.Fatalf("services %s", got)
	}

	mu.Lock()
	failing = true
	mu.Unlock()
	if err := c.reconcileServices(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names(), " "); got != "channel-test=example.org/chat time=mcp/time" {
		t.Fatalf("an owner that cannot say lost its service: %s", got)
	}

	mu.Lock()
	failing, want = false, nil
	mu.Unlock()
	if err := c.reconcileServices(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names(), " "); got != "time=mcp/time" {
		t.Fatalf("after the owner let go: %s", got)
	}

	c.serviceRunning("channel-test")
	mu.Lock()
	defer mu.Unlock()
	if len(running) != 1 || running[0] != "channel-test" {
		t.Fatalf("running %v", running)
	}
}

// A serviceClient opens its session at the first call, keeps it, and opens
// a new one after the session failed.
func TestServiceClient(t *testing.T) {
	dials := 0
	var mu sync.Mutex
	var last *mcp.ServerSession
	srv := mcp.NewServer(&mcp.Implementation{Name: "svc"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "echo"}, func(_ context.Context, _ *mcp.CallToolRequest, in map[string]any) (*mcp.CallToolResult, map[string]any, error) {
		if in["fail"] == true {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "refused"}}}, nil, nil
		}
		return nil, map[string]any{"said": in["say"]}, nil
	})
	sc := &serviceClient{name: "channel-test", dial: func(context.Context, string) (mcp.Transport, error) {
		ct, st := mcp.NewInMemoryTransports()
		ss, err := srv.Connect(context.Background(), st, nil)
		mu.Lock()
		dials++
		last = ss
		mu.Unlock()
		return ct, err
	}}
	t.Cleanup(sc.close)
	ctx := context.Background()
	var out struct{ Said string }
	for _, say := range []string{"a", "b"} {
		if err := sc.call(ctx, "echo", map[string]any{"say": say}, &out); err != nil || out.Said != say {
			t.Fatalf("%v %+v", err, out)
		}
	}
	if err := sc.call(ctx, "echo", map[string]any{"fail": true}, nil); err == nil || err.Error() != "refused" {
		t.Fatalf("a tool's error: %v", err)
	}
	mu.Lock()
	n, ss := dials, last
	mu.Unlock()
	if n != 1 {
		t.Fatalf("%d sessions, want one", n)
	}
	ss.Close() // the service went away
	if err := sc.call(ctx, "echo", map[string]any{"say": "c"}, &out); err == nil {
		t.Fatal("a call on a closed session")
	}
	if err := sc.call(ctx, "echo", map[string]any{"say": "d"}, &out); err != nil || out.Said != "d" {
		t.Fatalf("after the session failed: %v %+v", err, out)
	}
}
