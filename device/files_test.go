package main

import (
	"bytes"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"testing"
)

// filesRelay is a device relaying tasks' files to core, for t-1 (with a
// node) and t-2 (without).
func taskFilesRelay(t *testing.T, core http.Handler) (*device, *Task, *httptest.Server) {
	t.Helper()
	c := httptest.NewServer(core)
	t.Cleanup(c.Close)
	n := newDevice(options{callbackURL: "http://eriphe-device:8790"})
	task := &Task{ID: "t-1", State: stateRunning, secret: "task-secret", Spec: TaskSpec{Servers: []string{nodesServer}}}
	other := &Task{ID: "t-2", State: stateRunning, secret: "other-secret", Spec: TaskSpec{Servers: []string{"github"}}}
	n.tasks[task.ID], n.tasks[other.ID] = task, other
	mux := http.NewServeMux()
	n.filesRoutes(mux, &state{Core: c.URL, Name: "pc", Secret: "device-secret"})
	relay := httptest.NewServer(mux)
	t.Cleanup(relay.Close)
	return n, task, relay
}

func taskFileDo(t *testing.T, method, url, secret string, body io.Reader) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, url, body)
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// A task's file goes to eriphe-core under the device's identity, with
// the parameters it knows only, for a running task with a node; a node's
// file comes back the same way.
func TestFilesRelay(t *testing.T) {
	var got *http.Request
	var body []byte
	n, task, relay := taskFilesRelay(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		body, _ = io.ReadAll(r.Body)
		if r.Method == "GET" {
			w.Header().Set("Content-Type", "video/mp4")
			io.WriteString(w, "the video")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"node":"n2","title":"Reel"}`)
	}))

	data := []byte("\x00\x00\x00\x18ftypmp42....")
	resp := taskFileDo(t, "POST", relay.URL+filesPath+"?ext=mp4&title=Reel&description=Un+Reel&tags=a,b&parent=n1&other=x", "task-secret", bytes.NewReader(data))
	if resp.StatusCode != 200 {
		t.Fatalf("put relayed: %d", resp.StatusCode)
	}
	if got.Method != "POST" || got.URL.Path != "/v1/device/tasks/t-1/files" || got.URL.RawQuery != "description=Un+Reel&ext=mp4&parent=n1&tags=a%2Cb&title=Reel" ||
		got.Header.Get("Authorization") != "Bearer device-secret" || got.Header.Get("Eriphe-Device") != "pc" || !bytes.Equal(body, data) {
		t.Fatalf("core got %s %s?%s %v %q", got.Method, got.URL.Path, got.URL.RawQuery, got.Header, body)
	}
	resp = taskFileDo(t, "GET", relay.URL+filesPath+"/n2?archived=1", "task-secret", nil)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(b) != "the video" || got.URL.Path != "/v1/device/tasks/t-1/files/n2" || got.URL.RawQuery != "archived=1" {
		t.Fatalf("get relayed: %d %q %s?%s", resp.StatusCode, b, got.URL.Path, got.URL.RawQuery)
	}

	got = nil
	for _, x := range []struct {
		name, method, secret string
		want                 int
	}{
		{"wrong secret", "POST", "wrong", http.StatusUnauthorized},
		{"no node", "POST", "other-secret", http.StatusForbidden},
		{"no node, get", "GET", "other-secret", http.StatusForbidden},
	} {
		u := relay.URL + filesPath + "?ext=mp4"
		if x.method == "GET" {
			u = relay.URL + filesPath + "/n2"
		}
		if resp := taskFileDo(t, x.method, u, x.secret, bytes.NewReader(data)); resp.StatusCode != x.want || got != nil {
			t.Errorf("%s: %d, want %d", x.name, resp.StatusCode, x.want)
		}
	}
	task.State = stateStopped
	if resp := taskFileDo(t, "POST", relay.URL+filesPath+"?ext=mp4", "task-secret", bytes.NewReader(data)); resp.StatusCode != http.StatusGone || got != nil {
		t.Fatalf("finished task: %d", resp.StatusCode)
	}

	task.State = stateRunning
	if env := n.filesEnv(task); env["ERIPHE_FILES_URL"] != "http://eriphe-device:8790"+filesPath {
		t.Fatalf("env = %v", env)
	}
	if env := n.filesEnv(n.tasks["t-2"]); env != nil {
		t.Fatalf("env without a node = %v", env)
	}
}

// fakeVideo is a stream of n bytes made as it is read.
type fakeVideo struct{ n, off int64 }

func (r *fakeVideo) Read(p []byte) (int, error) {
	if r.off >= r.n {
		return 0, io.EOF
	}
	if int64(len(p)) > r.n-r.off {
		p = p[:r.n-r.off]
	}
	for i := range p {
		p[i] = byte((r.off + int64(i)) * 31 >> 7)
	}
	r.off += int64(len(p))
	return len(p), nil
}

func allocated() uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.TotalAlloc
}

// A 200 MiB file streams through the device both ways, the same bytes,
// with memory bounded far below its size.
func TestFilesRelayStreamed(t *testing.T) {
	if testing.Short() {
		t.Skip("200 MiB through the device")
	}
	const size = 200 << 20
	const most = 32 << 20
	want := sha256.New()
	io.Copy(want, &fakeVideo{n: size})
	var received int64
	var same bool
	_, _, relay := taskFilesRelay(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.Header().Set("Content-Length", strconv.Itoa(size))
			io.Copy(w, &fakeVideo{n: size})
			return
		}
		h := sha256.New()
		received, _ = io.Copy(h, r.Body)
		same = bytes.Equal(h.Sum(nil), want.Sum(nil))
		io.WriteString(w, `{"node":"n2"}`)
	}))

	before := allocated()
	resp := taskFileDo(t, "POST", relay.URL+filesPath+"?ext=mp4", "task-secret", io.NopCloser(&fakeVideo{n: size}))
	if resp.StatusCode != 200 || received != size || !same {
		t.Fatalf("put: %d, %d bytes, same %v", resp.StatusCode, received, same)
	}
	if a := allocated() - before; a > most {
		t.Fatalf("put allocated %d MiB for a %d MiB file", a>>20, size>>20)
	}

	before = allocated()
	resp = taskFileDo(t, "GET", relay.URL+filesPath+"/n2", "task-secret", nil)
	h := sha256.New()
	if n, err := io.Copy(h, resp.Body); err != nil || n != size || !bytes.Equal(h.Sum(nil), want.Sum(nil)) {
		t.Fatalf("get: %d bytes, %v", n, err)
	}
	if a := allocated() - before; a > most {
		t.Fatalf("get allocated %d MiB for a %d MiB file", a>>20, size>>20)
	}
}
