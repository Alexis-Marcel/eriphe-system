package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// An access with a grid: its requests are sorted in categories, each with
// its value, as a tool's calls are (grid.go). Nothing here knows a service:
// what a request is comes from the access's classes, data the user (or a
// preset, presets_access.go) writes, one line each:
//
//	METHODS PATH [CONDITION...] CATEGORY
//
//	GET,HEAD /v1/projects/{place}/** read
//	* /v1/projects/{place}/machines/*/console console
//	POST / X-Amz-Target:DynamoDB_*.Delete* delete
//	POST /v1/projects/*/instances/*:stop change
//
// METHODS is * or a list. PATH is matched segment by segment: * is any
// text within one segment, {place} one segment that names the request's
// place (a namespace, a project), and ** any number of segments, none
// included. A
// CONDITION is a header (Name:glob) or a query parameter (?name:glob). The
// first line that matches sorts the request; none, it is refused.
//
// The grid gives each category its value, free, approval or never (a
// category it does not name is never), and a place may have its own over it.
// Approval is a permission: the task asks it (ask_permission
// "<access>.<category> <place>"), and once the user said yes, the category is
// free there until the task ends. A request is never held open for a card.
//
// With classes, every request to the access's hosts carries its
// placeholder: one with another credential (a token read from a pod) would
// not be the user's choice of category, and is refused.

// classLimit is the most classes an access has.
const classLimit = 200

var (
	categoryName  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	placeName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	classMethods  = regexp.MustCompile(`^(\*|[A-Z]+(,[A-Z]+)*)$`)
	classHeader   = regexp.MustCompile(`^\??[A-Za-z0-9-_]+$`)
	placeSegment  = "{place}"
	restSegment   = "**"
	errNoClass    = errors.New("no class of the access sorts this request")
	errCredential = errors.New("this access's requests carry its placeholder: another credential is refused")
)

// accessClass is a class line, read.
type accessClass struct {
	methods  []string // nil for any
	segments []string
	conds    []classCond
	category string
}

type classCond struct {
	name  string // a header's canonical name, or a query parameter's
	query bool
	glob  string
}

func parseClass(line string) (accessClass, error) {
	f := strings.Fields(line)
	if len(f) < 3 {
		return accessClass{}, fmt.Errorf("class %q: methods, a path, then a category, as GET /v1/** read", line)
	}
	var c accessClass
	if !classMethods.MatchString(f[0]) {
		return c, fmt.Errorf("class %q: %q is * or methods such as GET,HEAD", line, f[0])
	}
	if f[0] != "*" {
		c.methods = strings.Split(f[0], ",")
	}
	if !strings.HasPrefix(f[1], "/") {
		return c, fmt.Errorf("class %q: the path starts with /", line)
	}
	c.segments = strings.Split(f[1], "/")[1:]
	for i, s := range c.segments {
		switch {
		case s == restSegment && i > 0 && c.segments[i-1] == restSegment:
			return c, fmt.Errorf("class %q: ** twice in a row", line)
		case strings.Contains(s, "{") && s != placeSegment:
			return c, fmt.Errorf("class %q: {place} is a whole segment", line)
		}
	}
	if strings.Count(f[1], restSegment) > 2 {
		return c, fmt.Errorf("class %q: ** twice at most", line)
	}
	if strings.Count(f[1], placeSegment) > 1 {
		return c, fmt.Errorf("class %q: one {place} at most", line)
	}
	for _, cond := range f[2 : len(f)-1] {
		name, glob, ok := strings.Cut(cond, ":")
		if !ok || !classHeader.MatchString(name) {
			return c, fmt.Errorf("class %q: a condition is Header:value or ?param:value", line)
		}
		q, isQuery := strings.CutPrefix(name, "?")
		if !isQuery {
			q = http.CanonicalHeaderKey(q)
		}
		c.conds = append(c.conds, classCond{name: q, query: isQuery, glob: glob})
	}
	c.category = f[len(f)-1]
	if !categoryName.MatchString(c.category) {
		return c, fmt.Errorf("class %q: the category %q is a word in lowercase", line, c.category)
	}
	return c, nil
}

// accessRequest is a request as classes read it: its path decoded and its
// query, the task's (not those of the request the relay hands over), the
// host it goes to, and its form's fields when its body was read.
type accessRequest struct {
	*http.Request
	path, host string
	query      url.Values
	form       url.Values
	service    string // the service a signed request was signed for (lent_access_sigv4.go)
}

// match tells whether a request is of the class, and its place.
func (c accessClass) match(q accessRequest) (place string, ok bool) {
	r, path := q.Request, q.path
	if c.methods != nil && !slices.Contains(c.methods, r.Method) {
		return "", false
	}
	place, ok = matchSegments(c.segments, strings.Split(path, "/")[1:])
	if !ok {
		return "", false
	}
	for _, cond := range c.conds {
		var values []string
		switch {
		case cond.query: // in the query, or the form a body sends
			values = append(slices.Clone(q.query[cond.name]), q.form[cond.name]...)
		case cond.name == "Host":
			values = []string{strings.ToLower(q.host)}
		case cond.name == "Service": // the service checks the scope is its own
			values = []string{q.service}
		default:
			values = r.Header.Values(cond.name)
		}
		if !slices.ContainsFunc(values, func(v string) bool { return globMatch(cond.glob, v) }) {
			return "", false
		}
	}
	return place, true
}

// matchSegments matches a path's segments, ** standing for any number of
// them, and says which one is the place.
func matchSegments(pat, segs []string) (place string, ok bool) {
	for i, p := range pat {
		if p == restSegment {
			for k := i; k <= len(segs); k++ {
				if place, ok := matchSegments(pat[i+1:], segs[k:]); ok {
					return place, true
				}
			}
			return "", false
		}
		if i >= len(segs) {
			return "", false
		}
		switch {
		case p == placeSegment:
			if !placeName.MatchString(segs[i]) {
				return "", false
			}
			rest, ok := matchSegments(pat[i+1:], segs[i+1:])
			if !ok {
				return "", false
			}
			return cmpOr(rest, segs[i]), true
		case !globMatch(p, segs[i]):
			return "", false
		}
	}
	return "", len(pat) == len(segs)
}

// globMatch matches * as any text, and nothing else as special.
func globMatch(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(s, p)
		if i < 0 {
			return false
		}
		s = s[i+len(p):]
	}
	return strings.HasSuffix(s, parts[len(parts)-1])
}

// graded tells whether an access sorts its requests in categories.
func (a Access) graded() bool { return len(a.Classes) > 0 }

// classify sorts a request: its category and its place, or why not. A path
// that could climb, or that a server could read two ways, is refused
// first, as allows does.
func (a Access) classify(r *http.Request, path string) (category, place string, err error) {
	return a.sort(accessRequest{Request: r, path: path, host: r.Host, query: r.URL.Query()})
}

func (a Access) sort(q accessRequest) (category, place string, err error) {
	path := q.path
	if name := a.ambiguous(q); name != "" {
		return "", "", fmt.Errorf("the request names %s more than once: refused, it could be read two ways", name)
	}
	if path == "" || strings.ContainsAny(path, "\\%") || strings.Contains(path, "//") ||
		slices.ContainsFunc(strings.Split(path, "/"), func(s string) bool { return s == "." || strings.HasPrefix(s, "..") }) {
		return "", "", fmt.Errorf("the path %q is refused: it could be read two ways", truncate(path, 100))
	}
	for _, line := range a.Classes {
		c, err := parseClass(line)
		if err != nil {
			continue
		}
		if place, ok := c.match(q); ok {
			return c.category, place, nil
		}
	}
	return "", "", errNoClass
}

// ambiguous is a condition's name a request gives more than one value: a
// parameter twice, or in the query and the form, a header twice. Any of
// them could be the one the service reads.
func (a Access) ambiguous(q accessRequest) string {
	for _, line := range a.Classes {
		c, err := parseClass(line)
		if err != nil {
			continue
		}
		for _, cond := range c.conds {
			n := len(q.Header.Values(cond.name))
			if cond.query {
				n = len(q.query[cond.name]) + len(q.form[cond.name])
			}
			if n > 1 && cond.name != "Host" && cond.name != "Service" {
				return cond.name
			}
		}
	}
	return ""
}

// valueOf is a category's value, in a place: the place's own, else the
// access's, else never.
func (a Access) valueOf(category, place string) string {
	if v, ok := a.Places[place][category]; ok && place != "" {
		return v
	}
	if v, ok := a.Grid[category]; ok {
		return v
	}
	return gridNever
}

// categories are those its classes name, in their order.
func (a Access) categories() []string {
	var out []string
	for _, line := range a.Classes {
		if c, err := parseClass(line); err == nil && !slices.Contains(out, c.category) {
			out = append(out, c.category)
		}
	}
	return out
}

func (a Access) checkGrid(name string) error {
	if len(a.Classes) > classLimit {
		return accessRefusal("lent.err.class", "", name, "%d classes: %d at most", len(a.Classes), classLimit)
	}
	if len(a.Rules) > 0 && len(a.Classes) > 0 {
		return accessRefusal("lent.err.rulesclasses", "", name, "rules or classes, not both: classes sort every request")
	}
	for _, line := range a.Classes {
		if _, err := parseClass(line); err != nil {
			return accessRefusal("lent.err.class", line, name, "%w", err)
		}
	}
	values := func(g map[string]string) error {
		for cat, v := range g {
			if !categoryName.MatchString(cat) || v != gridFree && v != gridApproval && v != gridNever {
				return accessRefusal("lent.err.grid", cat, name, "%s: free, approval or never", cat)
			}
		}
		return nil
	}
	if err := values(a.Grid); err != nil {
		return err
	}
	for place, g := range a.Places {
		if !placeName.MatchString(place) {
			return accessRefusal("lent.err.place", place, name, "%q is not a place's name", place)
		}
		if err := values(g); err != nil {
			return err
		}
	}
	return nil
}

// gradedNeed decides a request of an access with a grid: nil if the task
// may, else why not, saying what to ask when it may be asked.
func (c *core) gradedNeed(t *TaskRow, name string, a Access, q accessRequest) error {
	cat, place, err := a.sort(q)
	if err != nil {
		return err
	}
	where := ""
	if place != "" {
		where = " in " + place
	}
	switch a.valueOf(cat, place) {
	case gridFree:
		return nil
	case gridApproval:
		if c.accessGranted(t.ID, accessNeed{Server: name, Category: cat, Account: place}) {
			return nil
		}
		ask := name + "." + cat
		if place != "" {
			ask += `", account "` + place
		}
		return fmt.Errorf("%s of the access %s%s needs the user's yes: ask_permission (tool %q) asks them, and you are told", cat, name, where, ask)
	}
	return fmt.Errorf("the user never allows %s of the access %s%s: do otherwise", cat, name, where)
}

// accessPermission reads a permission on an access, "<access>.<category>"
// and maybe a place: nil when the name is no access with a grid.
func (c *core) accessPermission(ref, place string) (*accessNeed, string, error) {
	name, cat, _ := strings.Cut(ref, ".")
	a, ok := c.conf().Accesses[name]
	if !ok || !a.graded() {
		return nil, "", nil
	}
	if !slices.Contains(a.categories(), cat) {
		return nil, "", fmt.Errorf("permission %q: the access %s has the categories %s", ref, name, strings.Join(a.categories(), ", "))
	}
	if place != "" && !placeName.MatchString(place) {
		return nil, "", fmt.Errorf("permission %q: %q is not a place", ref, place)
	}
	return &accessNeed{Server: name, Category: cat, Account: place}, a.valueOf(cat, place), nil
}

// isGradedAccess tells whether a name is an access with a grid.
func (c *core) isGradedAccess(name string) bool { return c.conf().Accesses[name].graded() }

// The services' authorities: an access may trust a private one (a cluster's
// own), beside the system's, for its hosts only.

var accessTransports = struct {
	sync.Mutex
	m map[string]http.RoundTripper
}{m: map[string]http.RoundTripper{}}

// transportFor reaches a host trusting the authorities of the accesses
// that reach it, if any of them names one.
func transportFor(cas []string) (http.RoundTripper, error) {
	cas = slices.DeleteFunc(slices.Clone(cas), func(s string) bool { return strings.TrimSpace(s) == "" })
	if len(cas) == 0 {
		return accessTransport, nil
	}
	slices.Sort(cas)
	key := strings.Join(slices.Compact(cas), "\n")
	accessTransports.Lock()
	defer accessTransports.Unlock()
	if t, ok := accessTransports.m[key]; ok {
		return t, nil
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	for _, ca := range cas {
		if !pool.AppendCertsFromPEM([]byte(ca)) {
			return nil, errors.New("an access's authority is no PEM certificate")
		}
	}
	base := accessTransport.(*http.Transport).Clone()
	base.TLSClientConfig = accessTLS(pool)
	accessTransports.m[key] = base
	return base, nil
}

// checkCA tells whether an access's authority is certificates in PEM.
func checkCA(ca string) error {
	if strings.TrimSpace(ca) == "" {
		return nil
	}
	if !x509.NewCertPool().AppendCertsFromPEM([]byte(ca)) {
		return errors.New("its authority is no certificate in PEM (-----BEGIN CERTIFICATE-----)")
	}
	return nil
}

// accessSecret is what an access puts in place of its placeholder: its
// secret, or a token its connection mints now.
func (c *core) accessSecret(ctx context.Context, a Access) (string, error) {
	if a.Connection == "" {
		return readSecret(a.Secret)
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	return c.connectionToken(ctx, a.Connection, false)
}

// accessConfig is an access's file as its task gets it: its placeholder
// and its first host in place of {{placeholder}}, {{host}} and {{server}}.
func accessConfig(a Access, placeholder string) string {
	if a.Config == "" {
		return ""
	}
	host, server := "", ""
	if t := a.targets(); len(t) > 0 {
		host = strings.TrimSuffix(t[0], ":443")
		server = "https://" + host
	}
	return strings.NewReplacer("{{placeholder}}", placeholder, "{{host}}", host, "{{server}}", server).Replace(a.Config)
}

// accessTLS verifies a service against pool.
func accessTLS(pool *x509.CertPool) *tls.Config {
	return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
}

// gridWords say to a task what it may do with an access: each category's
// value, and the places that differ.
func (a Access) gridWords() string {
	var free, asked, never []string
	for _, cat := range a.categories() {
		switch a.valueOf(cat, "") {
		case gridFree:
			free = append(free, cat)
		case gridApproval:
			asked = append(asked, cat)
		default:
			never = append(never, cat)
		}
	}
	var parts []string
	if len(free) > 0 {
		parts = append(parts, "free: "+strings.Join(free, ", "))
	}
	if len(asked) > 0 {
		parts = append(parts, "on the user's yes (ask_permission): "+strings.Join(asked, ", "))
	}
	if len(never) > 0 {
		parts = append(parts, "never: "+strings.Join(never, ", "))
	}
	for _, place := range slices.Sorted(maps.Keys(a.Places)) {
		var own []string
		for _, cat := range slices.Sorted(maps.Keys(a.Places[place])) {
			own = append(own, cat+" "+a.Places[place][cat])
		}
		if len(own) > 0 {
			parts = append(parts, "in "+place+": "+strings.Join(own, ", "))
		}
	}
	return strings.Join(parts, "; ")
}
