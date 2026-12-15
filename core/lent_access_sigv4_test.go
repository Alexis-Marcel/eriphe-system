package main

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// AWS's own example of a signed request (IAM's ListUsers, in its
// Signature Version 4 documentation).
func TestSigV4Example(t *testing.T) {
	r := httptest.NewRequest("GET", "https://iam.amazonaws.com/?Action=ListUsers&Version=2010-05-08", nil)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	k := sigv4Key{ID: "AKIDEXAMPLE", Secret: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"}
	now, _ := time.Parse("20060102T150405Z", "20150830T123600Z")
	if err := resign(r, r.URL, "iam.amazonaws.com", "us-east-1", "iam", k, now); err != nil {
		t.Fatal(err)
	}
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request, SignedHeaders=content-type;host;x-amz-date, " +
		"Signature=5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"
	if got := r.Header.Get("Authorization"); got != want {
		t.Fatalf("Authorization\n got %s\nwant %s", got, want)
	}
	if r.Header.Get("X-Amz-Date") != "20150830T123600Z" {
		t.Fatal("no date")
	}
	// A body signed chunk by chunk is refused; S3's hash is signed as it is.
	r.Header.Set("X-Amz-Content-Sha256", signedChunks)
	if err := resign(r, r.URL, "s3.amazonaws.com", "us-east-1", "s3", k, now); err == nil {
		t.Fatal("chunks were signed again")
	}
	r.Header.Set("X-Amz-Content-Sha256", unsignedBody)
	if err := resign(r, r.URL, "s3.amazonaws.com", "us-east-1", "s3", k, now); err != nil || !strings.Contains(r.Header.Get("Authorization"), "x-amz-content-sha256") {
		t.Fatalf("unsigned body: %v %s", err, r.Header.Get("Authorization"))
	}
	if sigv4Query(url.Values{"b": {"2"}, "a-b": {"1"}, "a": {"2", "1"}}) != "a=1&a=2&a-b=1&b=2" {
		t.Error("query order")
	}
}

func TestWildcardHosts(t *testing.T) {
	for _, cs := range []struct {
		pattern, target string
		ok              bool
	}{
		{"*.example.org:443", "api.example.org:443", true},
		{"*.example.org:443", "a.b.example.org:443", true},
		{"*.example.org:443", "example.org:443", false},
		{"*.example.org:443", "evilexample.org:443", false},
		{"*.example.org:443", "api.example.org:8443", false},
		{"api.example.org:443", "api.example.org:443", true},
	} {
		if targetMatches(cs.pattern, cs.target) != cs.ok {
			t.Errorf("%s ~ %s", cs.pattern, cs.target)
		}
	}
	for host, ok := range map[string]bool{"*.example.org": true, "*.org": false, "*example.org": false, "a.*.example.org": false} {
		if _, err := accessTarget(host); (err == nil) != ok {
			t.Errorf("%s: %v", host, err)
		}
	}
}

// awsCore is a core with the AWS preset as an access, on the fake
// Internet's *.example.com, lent to a task.
func awsCore(t *testing.T, edit func(*Access), secret string) (*core, *fakeService, *TaskRow) {
	t.Helper()
	c := startCore(t)
	svc := startService(t)
	p, _ := accessPresetOf("aws")
	a := p.Access
	a.Hosts = []string{"*.example.com"}
	if edit != nil {
		edit(&a)
	}
	if err := c.putAccess(putCreate, "aws", a, secret); err != nil {
		t.Fatal(err)
	}
	return c, svc, lendAccess(t, c, ResourceRef{Kind: resAccess, Ref: "aws"})
}

// What the AWS command line sends, signed with the placeholder.
func awsCall(c *core, task *TaskRow, host, method, target, body string, more map[string]string) *httptest.ResponseRecorder {
	service, _, _ := strings.Cut(host, ".")
	auth := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/20260101/eu-west-3/%s/aws4_request, SignedHeaders=host;x-amz-date, Signature=0123",
		accessPlaceholder(task.ID, "aws"), service)
	mux := http.NewServeMux()
	mux.Handle("/v1/device/tasks/{id}/access", c.taskAccessHandler())
	req := httptest.NewRequest(method, "/v1/device/tasks/"+task.ID+"/access", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer x")
	req.Header.Set("Eriphe-Device", "nas")
	req.Header.Set(accessHostHeader, host)
	req.Header.Set(accessTargetHeader, target)
	req.Header.Set(accessAuthHeader, auth)
	req.Header.Set("X-Amz-Date", "20260101T000000Z")
	if body != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	}
	for k, v := range more {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestSignedAccess(t *testing.T) {
	c, svc, task := awsCore(t, nil, "AKIDEXAMPLE:the-secret-key")
	rec := awsCall(c, task, "ec2.example.com:443", "POST", "/", "Action=DescribeInstances&Version=2016-11-15", nil)
	if rec.Code != 200 {
		t.Fatalf("describe: %d %s", rec.Code, rec.Body)
	}
	got := svc.last(t)
	auth := got.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/") || !strings.Contains(auth, "/eu-west-3/ec2/aws4_request") ||
		strings.Contains(auth, "Signature=0123") || svc.body != "Action=DescribeInstances&Version=2016-11-15" || got.Host != "ec2.example.com" {
		t.Fatalf("sent %s %q to %s", auth, svc.body, got.Host)
	}
	if strings.Contains(rec.Header().Get("X-Echo"), "AKIDEXAMPLE") {
		t.Fatal("the key id came back")
	}
	if rec := awsCall(c, task, "ec2.example.com:443", "POST", "/", "Action=TerminateInstances&InstanceId.1=i-1", nil); rec.Code != 403 || !strings.Contains(rec.Body.String(), "never allows delete") {
		t.Fatalf("terminate: %d %s", rec.Code, rec.Body)
	}
	// The action in the query, the form hidden behind a hash, twice: never read.
	if rec := awsCall(c, task, "ec2.example.com:443", "GET", "/?Action=TerminateInstances&InstanceId.1=i-1", "", nil); rec.Code != 403 {
		t.Fatalf("terminate in the query: %d %s", rec.Code, rec.Body)
	}
	if rec := awsCall(c, task, "ec2.example.com:443", "POST", "/", "Action=TerminateInstances", map[string]string{"X-Amz-Content-Sha256": unsignedBody}); rec.Code != 403 {
		t.Fatalf("terminate behind a hash: %d %s", rec.Code, rec.Body)
	}
	if rec := awsCall(c, task, "ec2.example.com:443", "POST", "/?Action=DescribeInstances", "Action=TerminateInstances", nil); rec.Code != 403 || !strings.Contains(rec.Body.String(), "more than once") {
		t.Fatalf("two actions: %d %s", rec.Code, rec.Body)
	}
	if rec := awsCall(c, task, "secretsmanager.example.com:443", "POST", "/", `{}`, map[string]string{"X-Amz-Target": "secretsmanager.BatchGetSecretValue", "Content-Type": "application/x-amz-json-1.1"}); rec.Code != 403 {
		t.Fatalf("secrets in a batch: %d", rec.Code)
	}
	if rec := awsCall(c, task, "ec2.example.com:443", "POST", "/", "Action=RunInstances", nil); rec.Code != 403 || !strings.Contains(rec.Body.String(), "aws.change") {
		t.Fatalf("run: %d %s", rec.Code, rec.Body)
	}
	if rec := awsCall(c, task, "secretsmanager.example.com:443", "POST", "/", `{"SecretId":"db"}`, map[string]string{"X-Amz-Target": "secretsmanager.GetSecretValue", "Content-Type": "application/x-amz-json-1.1"}); rec.Code != 403 {
		t.Fatalf("a secret: %d", rec.Code)
	}
	if rec := awsCall(c, task, "s3.example.com:443", "GET", "/bucket/key.txt", "", map[string]string{"X-Amz-Content-Sha256": unsignedBody}); rec.Code != 200 {
		t.Fatalf("an object: %d %s", rec.Code, rec.Body)
	}
	// Signed for STS, at a regional endpoint: kept apart, whatever its host.
	if rec := awsCall(c, task, "sts.eu-west-3.example.com:443", "POST", "/", "Action=GetSessionToken", nil); rec.Code != 403 || !strings.Contains(rec.Body.String(), "never allows iam") {
		t.Fatalf("a session token: %d %s", rec.Code, rec.Body)
	}
	if rec := awsCall(c, task, "sts.eu-west-3.example.com:443", "POST", "/", "Action=GetCallerIdentity", nil); rec.Code != 200 {
		t.Fatalf("who: %d %s", rec.Code, rec.Body)
	}
	if rec := viaRelay(c, "nas", task.ID, "ec2.example.com:443", "GET", "/", "AWS4-HMAC-SHA256 Credential=AKIAOTHER/20260101/eu-west-3/ec2/aws4_request", nil); rec.Code != 403 {
		t.Fatalf("another key: %d", rec.Code)
	}
	lent := c.lentAccesses(task.ID, task.Resources)
	if len(lent) != 1 || lent[0].Hosts[0] != "*.example.com:443" || !strings.Contains(lent[0].Config, "aws_access_key_id = "+accessPlaceholder(task.ID, "aws")) {
		t.Fatalf("lent %+v", lent)
	}
	for _, bad := range []Access{{Sign: "sigv4", Role: "arn:aws:iam::123456789012:role/x", Secret: "vault:x", Hosts: []string{"a.example.org"}},
		{Sign: "other", Secret: "vault:x", Hosts: []string{"a.example.org"}}, {Role: "x", Secret: "vault:x", Hosts: []string{"a.example.org"}}} {
		if err := bad.check("x"); err == nil {
			t.Errorf("%+v was taken", bad)
		}
	}
}

// With a connection, the role is taken with the account's ID token, and
// its temporary key signs, its session token with it.
func TestSignedAccessTakesARole(t *testing.T) {
	f := newFakeOIDC(t)
	var asked url.Values
	sts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		asked, _ = url.ParseQuery(string(raw))
		type creds struct {
			AccessKeyID     string `xml:"AccessKeyId"`
			SecretAccessKey string
			SessionToken    string
			Expiration      time.Time
		}
		out := struct {
			XMLName     xml.Name `xml:"AssumeRoleWithWebIdentityResponse"`
			Credentials creds    `xml:"AssumeRoleWithWebIdentityResult>Credentials"`
		}{Credentials: creds{"ASIATEMP", "temp-secret", "the-session-token", time.Now().Add(time.Hour)}}
		xml.NewEncoder(w).Encode(out)
	}))
	defer sts.Close()
	oldURL, oldTransport := stsURL, stsTransport
	stsURL, stsTransport = sts.URL, sts.Client().Transport
	t.Cleanup(func() {
		stsURL, stsTransport = oldURL, oldTransport
		sigv4Keys.Lock()
		sigv4Keys.m = map[string]sigv4Key{}
		sigv4Keys.Unlock()
	})
	c := startCore(t)
	t.Cleanup(func() { declaredSet.Lock(); declaredSet.m = map[string]declaredProvider{}; declaredSet.Unlock() })
	if err := c.putDeclared("company", declaredProvider{Label: "Company", Issuer: f.srv.URL, ClientID: "the-client", Redirect: "http://localhost:8000"}, ""); err != nil {
		t.Fatal(err)
	}
	cn := signInDeclared(t, c, f)
	svc := startService(t)
	p, _ := accessPresetOf("aws")
	a := p.Access
	a.Hosts, a.Connection, a.Role = []string{"*.example.com"}, cn.ID, "arn:aws:iam::123456789012:role/eriphe"
	if err := c.putAccess(putCreate, "aws", a, ""); err != nil {
		t.Fatal(err)
	}
	task := lendAccess(t, c, ResourceRef{Kind: resAccess, Ref: "aws"})
	if rec := awsCall(c, task, "ec2.example.com:443", "POST", "/", "Action=DescribeRegions", nil); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := svc.last(t)
	if !strings.Contains(got.Header.Get("Authorization"), "Credential=ASIATEMP/") || got.Header.Get("X-Amz-Security-Token") != "the-session-token" ||
		!strings.Contains(got.Header.Get("Authorization"), "x-amz-security-token") {
		t.Fatalf("sent %v", got.Header)
	}
	if asked.Get("Action") != "AssumeRoleWithWebIdentity" || asked.Get("RoleArn") != a.Role || !strings.HasPrefix(asked.Get("WebIdentityToken"), "eyJ") {
		t.Fatalf("asked %v", asked)
	}
	// The key is kept: a second call asks nothing.
	asked = nil
	awsCall(c, task, "ec2.example.com:443", "POST", "/", "Action=DescribeRegions", nil)
	if asked != nil {
		t.Fatal("the role was taken again")
	}
}
