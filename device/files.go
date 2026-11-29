package main

import (
	"context"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
)

// A task's files. A task with a node of its own (eriphe-nodes among its
// servers) reads the file a node carries and makes file nodes with
// eriphe-file (worker/base), and eriphe-capture gives it the pages it
// captures: they ask this device, with the task's own secret, at
// ERIPHE_FILES_URL,
//
//	POST <callback-url>/v1/task/files?ext=&title=&description=&tags=&parent=|capture=|replace=
//	GET  <callback-url>/v1/task/files/{node}[?archived=1]
//
// and the device relays to eriphe-core with its own secret and the task's
// id (/v1/device/tasks/{id}/files), which checks and keeps or gives them
// (core/task_files.go). The bytes are streamed both ways, never whole in
// memory, and never go through the model; eriphe-core's store has the
// limit (500 MiB).

const (
	filesPath = "/v1/task/files"
	// nodesServer is the server of a task's own node, Eriphe's.
	nodesServer = "eriphe-nodes"
)

// filesQuery are the parameters a task's file request carries to
// eriphe-core; any other is dropped.
var filesQuery = []string{"ext", "title", "description", "tags", "parent", "capture", "replace", "archived"}

// filesEnv tells a task with a node where to ask for its files.
func (n *device) filesEnv(t *Task) map[string]string {
	if !slices.Contains(t.Spec.Servers, nodesServer) {
		return nil
	}
	return map[string]string{"ERIPHE_FILES_URL": n.callbackFor(t) + filesPath}
}

// filesRoutes serves a task's files for the task containers.
func (n *device) filesRoutes(mux *http.ServeMux, s *state) {
	h := n.filesHandler(s)
	mux.Handle("POST "+filesPath, h)
	mux.Handle("GET "+filesPath+"/{node}", h)
}

// filesHandler relays a task's file request to eriphe-core.
func (n *device) filesHandler(s *state) http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			t := pr.In.Context().Value(relayTaskKey{}).(*Task)
			core, err := url.Parse(s.base())
			if err != nil {
				core = &url.URL{}
			}
			pr.SetURL(core)
			p := strings.TrimSuffix(core.Path, "/") + "/v1/device/tasks/" + url.PathEscape(t.ID) + "/files"
			if node := pr.In.PathValue("node"); node != "" {
				p += "/" + url.PathEscape(node)
			}
			pr.Out.URL.Path, pr.Out.URL.RawPath = p, ""
			in, q := pr.In.URL.Query(), url.Values{}
			for _, k := range filesQuery {
				if v := in.Get(k); v != "" {
					q.Set(k, v)
				}
			}
			pr.Out.URL.RawQuery = q.Encode()
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Set("Authorization", "Bearer "+s.Secret)
			pr.Out.Header.Set("Eriphe-Device", s.Name)
		},
		Transport: s.relayTransport(),
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := n.taskBySecret(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if t == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if finished(t.state()) {
			http.Error(w, "the task is over", http.StatusGone)
			return
		}
		if !slices.Contains(t.Spec.Servers, nodesServer) {
			http.Error(w, "this task has no node: its files are nodes of the graph", http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), relayTaskKey{}, t)))
	})
}
