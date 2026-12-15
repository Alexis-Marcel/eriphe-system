package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// The Kubernetes preset sorts what kubectl sends: reads, secrets apart, a
// GET into a container as exec, writes in a namespace, the cluster's own.
func TestKubernetesClasses(t *testing.T) {
	p, _ := accessPresetOf("kubernetes")
	p.Access.Hosts = []string{"k8s.example.org:6443"} // the user's to give
	a := p.Access
	for _, cs := range []struct{ method, path, cat, place string }{
		{"GET", "/api", "read", ""},
		{"GET", "/apis/apps/v1", "read", ""},
		{"GET", "/version", "read", ""},
		{"GET", "/api/v1/namespaces/staging/pods", "read", "staging"},
		{"GET", "/api/v1/namespaces/staging/pods/web-1/log", "read", "staging"},
		{"GET", "/apis/apps/v1/namespaces/prod/deployments/web", "read", "prod"},
		{"GET", "/api/v1/pods", "read", ""},
		{"GET", "/api/v1/namespaces/staging", "read", "staging"},
		{"GET", "/api/v1/namespaces/staging/secrets", "secrets", "staging"},
		{"GET", "/api/v1/namespaces/staging/secrets/db", "secrets", "staging"},
		{"GET", "/api/v1/secrets", "secrets", ""},
		{"GET", "/api/v1/watch/namespaces/staging/secrets", "secrets", "staging"},
		{"GET", "/api/v1/namespaces/staging/pods/web-1/exec", "exec", "staging"},
		{"POST", "/api/v1/namespaces/staging/pods/web-1/exec", "exec", "staging"},
		{"GET", "/api/v1/namespaces/staging/pods/web-1/portforward", "exec", "staging"},
		{"GET", "/api/v1/namespaces/staging/services/web/proxy/healthz", "exec", "staging"},
		{"GET", "/api/v1/nodes/node-1/proxy/metrics", "exec", ""},
		{"POST", "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", "read", ""},
		{"POST", "/apis/authentication.k8s.io/v1/selfsubjectreviews", "read", ""},
		{"PATCH", "/apis/apps/v1/namespaces/staging/deployments/web", "change", "staging"},
		{"POST", "/api/v1/namespaces/staging/configmaps", "change", "staging"},
		{"DELETE", "/api/v1/namespaces/staging/pods/web-1", "delete", "staging"},
		{"DELETE", "/api/v1/namespaces/staging", "delete", "staging"},
		{"POST", "/api/v1/namespaces", "cluster", ""},
		{"PUT", "/apis/rbac.authorization.k8s.io/v1/clusterrolebindings/x", "cluster", ""},
		{"DELETE", "/api/v1/nodes/node-1", "cluster", ""},
	} {
		r := httptest.NewRequest(cs.method, "https://k8s.example.org"+cs.path, nil)
		cat, place, err := a.classify(r, cs.path)
		if err != nil || cat != cs.cat || place != cs.place {
			t.Errorf("%s %s = %q %q %v, want %q %q", cs.method, cs.path, cat, place, err, cs.cat, cs.place)
		}
	}
	// Paths read two ways, an unknown method: refused before any class.
	for _, path := range []string{"/api/v1/namespaces/staging/../../secrets", "/api//v1/secrets", "/api/v1/namespaces/s%2Fx/pods", `/api\v1`} {
		if _, _, err := a.classify(httptest.NewRequest("GET", "https://k8s.example.org/", nil), path); err == nil {
			t.Errorf("%s was sorted", path)
		}
	}
	if _, _, err := a.classify(httptest.NewRequest("BREW", "https://k8s.example.org/x", nil), "/x"); err != errNoClass {
		t.Errorf("an unknown method: %v", err)
	}
	if err := a.check("cluster"); err == nil {
		t.Error("a preset with no secret nor connection was taken")
	}
	a.Secret = "vault:x"
	if err := a.check("cluster"); err != nil {
		t.Fatal(err)
	}
	if v := a.valueOf("delete", "staging"); v != gridNever {
		t.Errorf("delete = %s", v)
	}
}

// Classes, with conditions: an action named in a header (AWS's JSON APIs),
// a verb after a colon (Google's), a query parameter.
func TestAccessClassConditions(t *testing.T) {
	a := Access{Classes: []string{
		"POST / X-Amz-Target:DynamoDB_*.Delete* delete",
		"POST / X-Amz-Target:DynamoDB_*.Get* read",
		"POST /v1/projects/*/instances/*:stop change",
		"GET /search ?q:secret* secrets",
		"* /** other",
	}}
	for _, cs := range []struct{ method, path, header, cat string }{
		{"POST", "/", "DynamoDB_20120810.DeleteItem", "delete"},
		{"POST", "/", "DynamoDB_20120810.GetItem", "read"},
		{"POST", "/", "", "other"},
		{"POST", "/v1/projects/p/instances/i:stop", "", "change"},
		{"POST", "/v1/projects/p/instances/i:start", "", "other"},
	} {
		r := httptest.NewRequest(cs.method, "https://api.example.org"+cs.path, nil)
		if cs.header != "" {
			r.Header.Set("X-Amz-Target", cs.header)
		}
		if cat, _, _ := a.classify(r, cs.path); cat != cs.cat {
			t.Errorf("%s %s %s = %s, want %s", cs.method, cs.path, cs.header, cat, cs.cat)
		}
	}
	if cat, _, _ := a.classify(httptest.NewRequest("GET", "https://api.example.org/search?q=secret-x", nil), "/search"); cat != "secrets" {
		t.Errorf("query = %s", cat)
	}
	for _, bad := range []string{"GET /x", "get /x read", "GET x read", "GET /{place}/{place} read", "GET /{x} read", "GET /x Bad read", "GET /x READ"} {
		if _, err := parseClass(bad); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
	if !globMatch("a*b*c", "aXbYc") || globMatch("a*b", "ab-") || !globMatch("*", "") {
		t.Error("globMatch")
	}
}

// gradedCore is a core with the Kubernetes preset as an access, cluster,
// trusting the fake service's authority, lent to a task.
func gradedCore(t *testing.T, edit func(*Access)) (*core, *fakeService, *TaskRow, string) {
	t.Helper()
	c := startCore(t)
	svc := startService(t)
	p, _ := accessPresetOf("kubernetes")
	a := p.Access
	a.Hosts = []string{"k8s.example.com:6443"}
	a.CA = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: svc.cert.Raw}))
	if edit != nil {
		edit(&a)
	}
	if err := c.putAccess(putCreate, "cluster", a, accessSecret); err != nil {
		t.Fatal(err)
	}
	task := lendAccess(t, c, ResourceRef{Kind: resAccess, Ref: "cluster"})
	return c, svc, task, "Bearer " + accessPlaceholder(task.ID, "cluster")
}

func TestGradedAccess(t *testing.T) {
	c, svc, task, auth := gradedCore(t, func(a *Access) { a.Places = map[string]map[string]string{"sandbox": {"delete": gridFree}} })
	const host = "k8s.example.com:6443"
	call := func(method, target, auth string) *httptest.ResponseRecorder {
		return viaRelay(c, "nas", task.ID, host, method, target, auth, nil)
	}
	if rec := call("GET", "/api/v1/namespaces/staging/pods?watch=1", auth); rec.Code != 200 {
		t.Fatalf("a read: %d %s", rec.Code, rec.Body)
	}
	if got := svc.last(t); got.Header.Get("Authorization") != "Bearer "+accessSecret || got.Host != host {
		t.Fatalf("sent %s to %s", got.Header.Get("Authorization"), got.Host)
	}
	// Another credential, even to read: refused.
	if rec := call("GET", "/api/v1/namespaces/staging/pods", "Bearer a-token-read-from-a-pod"); rec.Code != 403 || !strings.Contains(rec.Body.String(), "placeholder") {
		t.Fatalf("another credential: %d %s", rec.Code, rec.Body)
	}
	if rec := call("GET", "/api/v1/namespaces/staging/pods", ""); rec.Code != 403 {
		t.Fatalf("no credential: %d", rec.Code)
	}
	// Never, and approval until the user's yes, which is the task's in that place only.
	if rec := call("GET", "/api/v1/namespaces/staging/secrets", auth); rec.Code != 403 || !strings.Contains(rec.Body.String(), "never allows secrets") {
		t.Fatalf("secrets: %d %s", rec.Code, rec.Body)
	}
	rec := call("PATCH", "/apis/apps/v1/namespaces/staging/deployments/web", auth)
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), `ask_permission (tool "cluster.change\", account \"staging")`) {
		t.Fatalf("change: %d %s", rec.Code, rec.Body)
	}
	out, err := c.askPermission(task.ID, askPermissionIn{Tool: "cluster.change", Account: "staging"})
	if err != nil || out["state"] != "asked" {
		t.Fatalf("ask %v %v", out, err)
	}
	// The user's yes, on its card.
	asks := c.asksWhere(`task_id = ? AND server = ? AND category = ? AND state = ?`, task.ID, "cluster", "change", startProposed)
	if len(asks) != 1 || asks[0].Need.Account != "staging" {
		t.Fatalf("asks %+v", asks)
	}
	if words := c.accessText(asks[0], "fr"); !strings.Contains(words, "cluster.change") || !strings.Contains(words, "staging") {
		t.Fatalf("card %q", words)
	}
	if err := c.decideAccess(context.Background(), asks[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if rec := call("PATCH", "/apis/apps/v1/namespaces/staging/deployments/web", auth); rec.Code != 200 {
		t.Fatalf("change granted: %d %s", rec.Code, rec.Body)
	}
	if rec := call("PATCH", "/apis/apps/v1/namespaces/prod/deployments/web", auth); rec.Code != 403 {
		t.Fatalf("change elsewhere: %d", rec.Code)
	}
	// A place's own value.
	if rec := call("DELETE", "/api/v1/namespaces/staging/pods/web-1", auth); rec.Code != 403 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rec := call("DELETE", "/api/v1/namespaces/sandbox/pods/web-1", auth); rec.Code != 200 {
		t.Fatalf("delete in sandbox: %d %s", rec.Code, rec.Body)
	}
	if _, err := c.askPermission(task.ID, askPermissionIn{Tool: "cluster.secrets"}); err == nil {
		t.Fatal("never was asked")
	}
	if _, err := c.askPermission(task.ID, askPermissionIn{Tool: "cluster.nothing"}); err == nil {
		t.Fatal("an unknown category was asked")
	}
	// The task is told, and gets its kubeconfig with the placeholder only.
	lent := c.lentAccesses(task.ID, task.Resources)
	if len(lent) != 1 || lent[0].ConfigEnv != "KUBECONFIG" || !strings.Contains(lent[0].Config, "server: https://k8s.example.com:6443") ||
		!strings.Contains(lent[0].Config, "token: "+accessPlaceholder(task.ID, "cluster")) || strings.Contains(lent[0].Config, accessSecret) {
		t.Fatalf("lent %+v", lent)
	}
	words := c.accessInstructions(task.Resources)
	if !strings.Contains(words, "$KUBECONFIG") || !strings.Contains(words, "free: read") || !strings.Contains(words, "in sandbox: delete free") {
		t.Fatalf("instructions %s", words)
	}
}

// eriphe-core trusts the access's authority for its hosts, and only it:
// another one, and the service is not reached.
func TestGradedAccessAuthority(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "another authority"}, NotBefore: time.Now(),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, _, task, auth := gradedCore(t, func(a *Access) {
		a.CA = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	})
	if rec := viaRelay(c, "nas", task.ID, "k8s.example.com:6443", "GET", "/api", auth, nil); rec.Code != http.StatusBadGateway {
		t.Fatalf("another authority: %d %s", rec.Code, rec.Body)
	}
	if err := (Access{CA: "not a certificate"}).check("x"); err == nil {
		t.Fatal("a bad authority was taken")
	}
}

// The token of a connection goes in place of the placeholder, minted for
// the request.
func TestAccessOnAConnection(t *testing.T) {
	f := newFakeOIDC(t)
	c := startCore(t)
	t.Cleanup(func() { declaredSet.Lock(); declaredSet.m = map[string]declaredProvider{}; declaredSet.Unlock() })
	if err := c.putDeclared("company", declaredProvider{Label: "Company", Issuer: f.srv.URL, ClientID: "the-client", Redirect: "http://localhost:8000"}, ""); err != nil {
		t.Fatal(err)
	}
	cn := signInDeclared(t, c, f)
	svc := startService(t)
	p, _ := accessPresetOf("kubernetes")
	a := p.Access
	a.Hosts, a.Connection = []string{"k8s.example.com:6443"}, cn.ID
	if err := c.putAccess(putCreate, "cluster", a, ""); err != nil {
		t.Fatal(err)
	}
	if c.conf().Accesses["cluster"].Secret != "" {
		t.Fatal("a secret was kept")
	}
	task := lendAccess(t, c, ResourceRef{Kind: resAccess, Ref: "cluster"})
	if rec := viaRelay(c, "nas", task.ID, "k8s.example.com:6443", "GET", "/api", "Bearer "+accessPlaceholder(task.ID, "cluster"), nil); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := svc.last(t).Header.Get("Authorization")
	if !strings.HasPrefix(got, "Bearer eyJ") || strings.Contains(got, "r0") {
		t.Fatalf("sent %q", got)
	}
	a.Connection = "gone"
	wantKey(t, c.putAccess(putUpdate, "cluster", a, ""), "lent.err.connection")
}

// An exec goes through eriphe-core as an upgrade, both ways.
func TestGradedAccessUpgrade(t *testing.T) {
	c, _, task, auth := gradedCore(t, func(a *Access) { a.Grid["exec"] = gridFree })
	srv := httptest.NewServer(func() http.Handler {
		mux := http.NewServeMux()
		mux.Handle("/v1/device/tasks/{id}/access", c.taskAccessHandler())
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("Authorization", "Bearer x")
			r.Header.Set("Eriphe-Device", "nas")
			mux.ServeHTTP(w, r)
		})
	}())
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /v1/device/tasks/%s/access HTTP/1.1\r\nHost: core\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n%s: k8s.example.com:6443\r\n%s: /api/v1/namespaces/staging/pods/web-1/exec?command=sh\r\n%s: %s\r\n\r\n",
		task.ID, accessHostHeader, accessTargetHeader, accessAuthHeader, auth)
	br := bufio.NewReader(conn)
	res, err := http.ReadResponse(br, nil)
	if err != nil || res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v", res, err)
	}
	io.WriteString(conn, "ping\n")
	if line, _ := br.ReadString('\n'); line != "ping\n" {
		t.Fatalf("echo %q", line)
	}
	if _, err := c.store.task(task.ID); err != nil {
		t.Fatal(err)
	}
	_ = context.Background()
}

// A preset fills the access's page; saved, its grid shows a value for each
// category, changed there, and its places a line each.
func TestGradedAccessPage(t *testing.T) {
	c := startCore(t)
	tw := newTestWebFor(t, c)
	csrf := tw.setup()
	_, body, _ := tw.do("GET", "/settings/credentials/new", nil, nil)
	if !strings.Contains(body, "/settings/credentials/new?preset=kubernetes") {
		t.Fatal("no preset offered")
	}
	_, body, _ = tw.do("GET", "/settings/credentials/new?preset=kubernetes", nil, nil)
	if !strings.Contains(body, `name="grid-exec"`) || !strings.Contains(body, "KUBECONFIG") || !strings.Contains(body, "{place}") {
		t.Fatalf("preset page: %s", body)
	}
	p, _ := accessPresetOf("kubernetes")
	form := url.Values{"name": {"cluster"}, "use": {"the cluster"}, "hosts": {"k8s.example.org:6443"}, "secret": {accessSecret},
		"config_env": {"KUBECONFIG"}, "config": {p.Access.Config}, "classes": {strings.Join(p.Access.Classes, "\n") + "\nGET /new/** extra"},
		"places": {"staging change=free exec=free\n"}}
	for _, cat := range p.Access.categories() {
		form.Add("grid_category", cat)
		form.Set("grid-"+cat, p.Access.Grid[cat])
	}
	form.Set("grid-read", gridApproval)
	if code, body, h := tw.post("/settings/credentials", form, csrf); h.Get("HX-Redirect") == "" {
		t.Fatalf("save: %d %s", code, body)
	}
	a := c.conf().Accesses["cluster"]
	if a.Grid["read"] != gridApproval || a.Grid["extra"] != gridApproval || a.Places["staging"]["exec"] != gridFree || a.Value != "" {
		t.Fatalf("saved %+v", a)
	}
	_, body, _ = tw.do("GET", "/settings/credentials/cluster/edit", nil, nil)
	if !strings.Contains(body, "staging change=free exec=free") || !strings.Contains(body, `name="grid-extra"`) {
		t.Fatalf("edit page: %s", body)
	}
	form.Set("places", "bad/place change=free")
	if _, body, h := tw.post("/settings/credentials/cluster", form, csrf); h.Get("HX-Redirect") != "" || !strings.Contains(body, `role="alert"`) {
		t.Fatalf("a bad place was taken: %s", body)
	}
}

// The services are data: no Go code but the presets' names them.
func TestAccessPresetsAreData(t *testing.T) {
	for _, f := range []string{"lent_access.go", "lent_access_grid.go", "web_lent_access.go", "deviceclient.go", "connection_tokens.go", "signin_declared.go"} {
		raw, _ := os.ReadFile(f)
		for _, word := range []string{"kubernetes", "kubectl", "kubeconfig", "/api/v1/"} {
			if strings.Contains(strings.ToLower(string(raw)), strings.ToLower(word)) {
				t.Errorf("%s names %s", f, word)
			}
		}
	}
}

// The Google Cloud preset sorts what gcloud sends, by project.
func TestGoogleCloudClasses(t *testing.T) {
	p, ok := accessPresetOf("google-cloud")
	if !ok {
		t.Fatal("no preset")
	}
	a := p.Access
	a.Secret = "vault:x"
	if err := a.check("gcloud"); err != nil {
		t.Fatal(err)
	}
	for _, cs := range []struct{ method, path, cat, place string }{
		{"GET", "/compute/v1/projects/acme-prod/zones/europe-west1-b/instances", "read", "acme-prod"},
		{"GET", "/sql/v1beta4/projects/acme-prod/instances/db", "read", "acme-prod"},
		{"GET", "/v1/projects/acme-prod/locations/global/certificates", "read", "acme-prod"},
		{"GET", "/v1/projects/acme-prod", "read", "acme-prod"},
		{"POST", "/v2/entries:list", "read", ""},
		{"POST", "/v3/projects/acme-prod/timeSeries:query", "read", ""},
		{"POST", "/v1/projects/acme-prod:getIamPolicy", "read", ""},
		{"POST", "/v1/projects/acme-prod:setIamPolicy", "iam", ""},
		{"POST", "/v1/projects/acme-prod/serviceAccounts/bot@acme-prod.iam.gserviceaccount.com/keys", "iam", "acme-prod"},
		{"GET", "/v1/projects/acme-prod/secrets/db/versions/latest:access", "secrets", ""},
		{"GET", "/v1/projects/acme-prod/secrets", "read", "acme-prod"},
		{"POST", "/compute/v1/projects/acme-prod/zones/europe-west1-b/instances/web/stop", "change", "acme-prod"},
		{"PATCH", "/sql/v1beta4/projects/acme-prod/instances/db", "change", "acme-prod"},
		{"DELETE", "/compute/v1/projects/acme-dev/zones/europe-west1-b/instances/web", "delete", "acme-dev"},
		{"POST", "/storage/v1/b", "change", ""},
		{"POST", "/v1/projects/-/serviceAccounts/bot@acme-prod.iam.gserviceaccount.com:generateAccessToken", "iam", ""},
	} {
		r := httptest.NewRequest(cs.method, "https://compute.googleapis.com"+cs.path, nil)
		cat, place, err := a.classify(r, cs.path)
		if err != nil || cat != cs.cat || place != cs.place {
			t.Errorf("%s %s = %q %q %v, want %q %q", cs.method, cs.path, cat, place, err, cs.cat, cs.place)
		}
	}
	if got := accessConfig(a, "eriphe-access-gcloud-t"); got != "eriphe-access-gcloud-t" {
		t.Errorf("token file %q", got)
	}
	if _, err := parseClass("GET /**/a/**/b/** read"); err == nil {
		t.Error("** three times was taken")
	}
	if _, err := parseClass("GET /**/** read"); err == nil {
		t.Error("** twice in a row was taken")
	}
}

// A condition reads the task's query, not the relay's request: and a
// parameter given twice is refused, whichever the service would read.
func TestGradedAccessQuery(t *testing.T) {
	c, _, task, auth := gradedCore(t, func(a *Access) {
		a.Classes = []string{"GET /search ?q:secret* secrets", "GET /** read"}
		a.Grid = map[string]string{"read": gridFree, "secrets": gridNever}
	})
	call := func(target string) int {
		return viaRelay(c, "nas", task.ID, "k8s.example.com:6443", "GET", target, auth, nil).Code
	}
	if code := call("/search?q=plain"); code != 200 {
		t.Fatalf("a read: %d", code)
	}
	if code := call("/search?q=secret-db"); code != 403 {
		t.Fatalf("a secret: %d", code)
	}
	if code := call("/search?q=plain&q=secret-db"); code != 403 {
		t.Fatalf("twice: %d", code)
	}
}

// A refusal stays one: the user's no gives nothing.
func TestGradedAccessRefused(t *testing.T) {
	c, _, task, auth := gradedCore(t, nil)
	c.askPermission(task.ID, askPermissionIn{Tool: "cluster.change", Account: "staging"})
	asks := c.asksWhere(`task_id = ? AND server = ? AND state = ?`, task.ID, "cluster", startProposed)
	if len(asks) != 1 {
		t.Fatalf("asks %+v", asks)
	}
	c.decideAccess(context.Background(), asks[0].ID, false)
	if rec := viaRelay(c, "nas", task.ID, "k8s.example.com:6443", "PATCH", "/apis/apps/v1/namespaces/staging/deployments/web", auth, nil); rec.Code != 403 {
		t.Fatalf("refused, then: %d", rec.Code)
	}
}
