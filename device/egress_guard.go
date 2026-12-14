package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// What a task with a closed rule reaches outside, request by request. The
// relay ends the TLS session with the task's own authority, as for an access
// (egress_access.go), and goes on itself to the service:
//
//   - a source (EgressRule.Sources), where packages and code are fetched
//     from: downloads only. Nothing is sent there, so a token that a trap
//     gives the task publishes nothing.
//   - the model's provider (EgressRule.Model): with the task's own key, and
//     nothing that has the provider itself go on the Internet.

// EgressModel is the model provider of a closed task, when the relay reads
// its API.
type EgressModel struct {
	Host   string `json:"host"`
	API    string `json:"api"`     // anthropic, the one the relay reads
	KeyEnv string `json:"key_env"` // the variable of AgentEnv with the task's key
}

const apiAnthropic = "anthropic"

// modelBodyMax is a request to a model at most: past the providers' own limit.
const modelBodyMax = 64 << 20

// Where Git LFS stores GitHub's files: the one source something is sent to,
// for a push. lfsStorage takes a file only under a signature that holds its
// hash, lfsVerify a check that it got there.
const (
	lfsStorage = "github-cloud.s3.amazonaws.com"
	lfsVerify  = "lfs.github.com"
)

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// needsAuthority tells whether the relay ends some of the task's TLS
// sessions, so that the task must trust its authority.
func (s TaskSpec) needsAuthority() bool {
	return len(s.Accesses) > 0 || s.Egress != nil && s.Egress.Closed && (s.Egress.Model != nil || len(s.Egress.Sources) > 0)
}

// source tells whether a path of a host is a source of the rule: an entry is
// a host, or a host and the start of a path.
func (r EgressRule) source(host, path string) bool {
	for _, s := range r.Sources {
		h, prefix, narrow := strings.Cut(s, "/")
		if h != host {
			continue
		}
		if !narrow || strings.HasPrefix(path, "/"+prefix) && !strings.Contains(path, "..") {
			return true
		}
	}
	return false
}

// isSource tells whether a host has something the task may download.
func (r EgressRule) isSource(host string) bool {
	return r.Closed && slices.ContainsFunc(r.Sources, func(s string) bool { h, _, _ := strings.Cut(s, "/"); return h == host })
}

// guard is what serves the requests a closed task makes to a host the relay
// reads, nil for a host it does not.
func (p *egressProxy) guard(t *egressTask, scheme, host string) http.Handler {
	switch {
	case !t.rule.Closed:
		return nil
	case scheme == "https" && t.rule.Model != nil && t.rule.Model.Host == host:
		return p.modelGuard(t, host)
	case t.rule.isSource(host):
		return p.sourceGuard(t, scheme, host)
	}
	return nil
}

func (p *egressProxy) sourceGuard(t *egressTask, scheme, host string) http.Handler {
	next := p.onward(scheme, host)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !t.rule.source(host, r.URL.Path) {
			http.Error(w, host+r.URL.Path+" is not a source this task downloads from", http.StatusForbidden)
			return
		}
		if why := notADownload(host, r); why != "" {
			http.Error(w, why, http.StatusForbidden)
			return
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			r.Header.Del("Authorization")
			r.Header.Del("Cookie")
		}
		next.ServeHTTP(w, r)
	})
}

// notADownload says why a request to a source sends something, "" when it
// only fetches.
func notADownload(host string, r *http.Request) string {
	switch {
	case r.Method == http.MethodGet, r.Method == http.MethodHead:
		if r.ContentLength == 0 {
			return ""
		}
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-upload-pack"):
		return "" // git's fetch: what it has, what it wants
	case r.Method == http.MethodPut && host == lfsStorage:
		// The signature covers the content's hash, which names the file: what
		// was not known to whoever signed does not go through.
		name := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		if sha256Hex.MatchString(name) && r.Header.Get("X-Amz-Content-Sha256") == name {
			return ""
		}
	case r.Method == http.MethodPost && host == lfsVerify && strings.HasSuffix(r.URL.Path, "/verify"):
		return ""
	}
	return "this task only downloads from " + host + ": a " + r.Method + " sends something"
}

func (p *egressProxy) modelGuard(t *egressTask, host string) http.Handler {
	next := p.onward("https", host)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !t.ownKey(r) {
			refuseModel(w, "this key is not the task's")
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			next.ServeHTTP(w, r)
			return
		case http.MethodPost:
		default:
			refuseModel(w, r.Method+" is not a call to a model")
			return
		}
		if r.URL.Path != "/v1/messages" && r.URL.Path != "/v1/messages/count_tokens" {
			refuseModel(w, r.URL.Path+" is not a call to a model")
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, modelBodyMax))
		if err != nil {
			http.Error(w, "cannot read the request: "+err.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		plain, err := decoded(r.Header.Get("Content-Encoding"), raw)
		if err != nil {
			refuseModel(w, "the request cannot be read: "+err.Error())
			return
		}
		if why := reachesOut(plain); why != "" {
			refuseModel(w, why)
			return
		}
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
		next.ServeHTTP(w, r)
	})
}

// refuseModel answers as the provider would, so that the agent reads why.
func refuseModel(w http.ResponseWriter, why string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": "permission_error", "message": "eriphe-device: " + why}})
}

// ownKey tells whether a request holds the task's key and no other. One
// that holds none asks for nothing of an account's.
func (t *egressTask) ownKey(r *http.Request) bool {
	keys := append(slices.Clone(r.Header.Values("X-Api-Key")), r.Header.Values("Authorization")...)
	for _, k := range keys {
		if scheme, rest, ok := strings.Cut(k, " "); ok && strings.EqualFold(scheme, "Bearer") {
			k = strings.TrimSpace(rest)
		}
		if t.modelKey == "" || subtle.ConstantTimeCompare([]byte(k), []byte(t.modelKey)) != 1 {
			return false
		}
	}
	return len(keys) > 0 || r.Method != http.MethodPost
}

func decoded(encoding string, raw []byte) ([]byte, error) {
	switch strings.ToLower(encoding) {
	case "", "identity":
		return raw, nil
	case "gzip":
		z, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		plain, err := io.ReadAll(io.LimitReader(z, modelBodyMax+1))
		if err == nil && len(plain) > modelBodyMax {
			err = errors.New("too large")
		}
		return plain, err
	}
	return nil, fmt.Errorf("encoded as %q", encoding)
}

// reachesOut says what in a call to Anthropic's Messages API would have the
// provider go on the Internet for the task: its web tools, MCP servers, an
// image or a document given by its address. What a tool was called with, or
// any text, is not looked at: it asks the provider for nothing.
func reachesOut(body []byte) string {
	var call struct {
		Tools []struct {
			Type string `json:"type"`
		} `json:"tools"`
		Servers  []json.RawMessage `json:"mcp_servers"`
		Messages []contentOf       `json:"messages"`
		System   json.RawMessage   `json:"system"`
	}
	if err := json.Unmarshal(body, &call); err != nil {
		return "the request is not JSON this device reads: " + err.Error()
	}
	for _, t := range call.Tools {
		if strings.HasPrefix(t.Type, "web_") || strings.HasPrefix(t.Type, "mcp_") {
			return "this task has no Internet: the provider's tool " + t.Type + " is not for it"
		}
	}
	if len(call.Servers) > 0 {
		return "this task has no Internet: no MCP server through the provider"
	}
	if slices.ContainsFunc(call.Messages, contentOf.byAddress) || (contentOf{Content: call.System}).byAddress() {
		return "this task has no Internet: give the file itself, not its address"
	}
	return ""
}

// contentOf is a message, or a block holding others (a tool's result).
type contentOf struct {
	Source struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"` // a document made of blocks
	} `json:"source"`
	Content json.RawMessage `json:"content"`
}

// byAddress tells whether it holds an image or a document given by its
// address.
func (m contentOf) byAddress() bool {
	if m.Source.Type == "url" {
		return true
	}
	if len(m.Source.Content) > 0 && (contentOf{Content: m.Source.Content}).byAddress() {
		return true
	}
	if c := bytes.TrimSpace(m.Content); len(c) == 0 || c[0] != '[' && c[0] != '{' {
		return false // a text
	}
	var blocks []json.RawMessage
	if json.Unmarshal(m.Content, &blocks) != nil {
		blocks = []json.RawMessage{m.Content}
	}
	for _, raw := range blocks {
		var b contentOf
		if json.Unmarshal(raw, &b) == nil && b.byAddress() {
			return true
		}
		// A search result's source is a text, not an object: read without it.
		var inner struct {
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &inner) == nil && (contentOf{Content: inner.Content}).byAddress() {
			return true
		}
	}
	return false
}

// onward sends a request on to the host the task was connected to, whatever
// it names, over a session of the relay's own.
func (p *egressProxy) onward(scheme, host string) http.Handler {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			u := *pr.In.URL
			pr.Out.URL = &url.URL{Scheme: scheme, Host: host, Path: u.Path, RawPath: u.RawPath, RawQuery: u.RawQuery}
			pr.Out.Host = host
		},
		FlushInterval: -1, // a model's answer comes as it is written
		Transport:     p.onwardTransport(),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil {
				p.logf("egress: %s: %v", host, err)
			}
			http.Error(w, "cannot reach "+host, http.StatusBadGateway)
		},
	}
}

// onwardTransport is the relay's own way to the services, made once.
func (p *egressProxy) onwardTransport() http.RoundTripper {
	p.onwardOnce.Do(func() {
		p.onwardRT = &http.Transport{
			Proxy: nil, // never the device's own proxy settings
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				return p.dialHost(ctx, nil, host, port)
			},
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: p.roots},
			ForceAttemptHTTP2:   true,
			DisableCompression:  true, // what the task asked for, as it comes
			TLSHandshakeTimeout: 15 * time.Second,
			IdleConnTimeout:     90 * time.Second,
		}
	})
	return p.onwardRT
}
