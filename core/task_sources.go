package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

// Where a task lent a repository, or an access with a program to install,
// downloads from (task_wall.go). The device's
// relay reads these sessions and lets fetches through only
// (device/egress_guard.go): a token a trap gives the task publishes nothing.
// They are in code_sources.go. Another host is the
// user's to give, on a card, for the task and until it ends.

// webServer and catDownload are how a yes on a source is kept, as an access
// of the task's.
const (
	webServer   = "web"
	catDownload = "download"
)

// taskSources are a task's, none for one that downloads nothing: with a
// repository, the known ones and its host when it does not go through
// eriphe-core (git_access.go); those of its accesses' programs; and those the
// user gave it.
func (c *core) taskSources(t *TaskRow) []string {
	var out []string
	if c.taskWall(t) == wallCode {
		out = slices.Clone(codeSources)
	}
	for _, e := range t.Resources {
		if e.Kind == resAccess {
			out = append(out, c.conf().Accesses[e.Ref].Downloads...)
		}
		if u, err := url.Parse(e.Ref); e.Kind == resRepo && err == nil && u.Hostname() != "" && !isRepoRef(e) {
			out = append(out, strings.ToLower(u.Hostname()))
		}
	}
	for _, n := range c.store.accessGrants(t.ID) {
		if n.Server == webServer && n.Category == catDownload {
			out = append(out, n.Account)
		}
	}
	return out
}

// downloads tells whether a task with no Internet has something to download.
func (c *core) downloads(t *TaskRow) bool { return c.offline(t) && len(c.taskSources(t)) > 0 }

type askSourceIn struct {
	Host string `json:"host" jsonschema:"the host a download was refused from, such as downloads.example.org"`
}

const askSourceText = "Ask the user to let you download from a host that is not a known source, until you end: fetches only. A card asks them; go on with the rest, you are told what they say. Not for reading a page: web_research."

// askSource is ask_source as a task calls it.
func (c *core) askSource(task string, in askSourceIn) (map[string]any, error) {
	t, err := c.store.task(task)
	if err != nil {
		return nil, err
	}
	if !c.downloads(t) {
		return nil, errors.New("only a task lent a repository, or an access with a program to install, downloads: ask the web with web_research")
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(in.Host)), ".")
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = u.Hostname()
	}
	if _, err := netip.ParseAddr(host); err == nil || !accessHostName.MatchString(host) || !strings.Contains(host, ".") {
		return nil, fmt.Errorf("%q is not a host: a name such as downloads.example.org", in.Host)
	}
	if slices.Contains(c.taskSources(t), host) || slices.Contains(tunnelSources, host) {
		return map[string]any{"state": "allowed", "note": host + " is a source already: downloads go through, nothing else does."}, nil
	}
	need := accessNeed{Server: webServer, Category: catDownload, Account: host}
	var n int
	c.store.db.QueryRow(`SELECT COUNT(*) FROM access_asks WHERE task_id = ? AND server = ? AND category = ? AND account = ? AND state = ?`,
		task, need.Server, need.Category, need.Account, startProposed).Scan(&n)
	if n == 0 {
		c.newAccessAsk(accessQuestion{TaskID: task, Need: need})
	}
	return map[string]any{"state": "asked", "note": "A card asks the user. Go on with the rest: you are told what they say."}, nil
}

// sourceDecided gives a task the source the user said yes to, and tells it;
// false when the card was another's.
func (c *core) sourceDecided(a accessQuestion, yes bool) bool {
	if a.Need.Server != webServer || a.Need.Category != catDownload {
		return false
	}
	text := fmt.Sprintf("The user said no to downloading from %s: do otherwise.", a.Need.Account)
	if yes {
		c.bump() // its device takes the new rule
		text = fmt.Sprintf("The user said yes: you may download from %s. Try again in a moment.", a.Need.Account)
	}
	c.tellAsker(a.TaskID, text)
	return true
}

// notFetching says why a request that asks for no secret does not go: the
// path of an access is no way out for anything else.
func notFetching(r *http.Request, path string) string {
	switch {
	case r.Method == http.MethodGet, r.Method == http.MethodHead, r.Method == http.MethodOptions,
		r.Method == http.MethodPost && strings.HasSuffix(path, "/"+gitUploadPack):
		return ""
	}
	return "a " + r.Method + " without the access's own placeholder sends something: refused"
}
