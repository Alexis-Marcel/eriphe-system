package main

import (
	"maps"
	"slices"
)

// Presets of accesses: an access filled in for a kind of service, as data.
// Nothing else in the code knows these services: a preset only fills the
// access's form (web_lent_access.go), which the user completes (its hosts,
// its connection, its authority) and may change in every field.

// accessPreset is an access to start from.
type accessPreset struct {
	ID     string // in the address: /settings/credentials/new?preset=<id>
	Name   string // the access's name suggested
	Access Access
}

// kubeconfig is a configuration of kubectl that reaches the access's host
// with its placeholder: the device's relay and eriphe-core put the token
// in, and the authority is the task's.
const kubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: cluster
  cluster:
    server: {{server}}
users:
- name: eriphe
  user:
    token: {{placeholder}}
contexts:
- name: cluster
  context:
    cluster: cluster
    user: eriphe
current-context: cluster
`

var accessPresets = []accessPreset{
	{ID: "kubernetes", Name: "cluster", Access: Access{
		Use: "A Kubernetes cluster, as the user: kubectl reads its configuration (install kubectl from dl.k8s.io if it is missing).", Hosts: []string{"k8s.example.org:6443"},
		ConfigEnv: "KUBECONFIG", Config: kubeconfig,
		Classes: []string{
			// Secrets first, whatever reads them.
			"* /api/v1/namespaces/{place}/secrets/** secrets",
			"* /api/v1/secrets/** secrets",
			"* /api/v1/watch/namespaces/{place}/secrets/** secrets",
			"* /api/v1/watch/secrets/** secrets",
			// Into a container, or through a pod, a service or a node: a GET that acts.
			"* /api/v1/namespaces/{place}/pods/*/exec/** exec",
			"* /api/v1/namespaces/{place}/pods/*/attach/** exec",
			"* /api/v1/namespaces/{place}/pods/*/portforward/** exec",
			"* /api/v1/namespaces/{place}/pods/*/proxy/** exec",
			"* /api/v1/namespaces/{place}/services/*/proxy/** exec",
			"* /api/v1/nodes/*/proxy/** exec",
			// Who the user is, and what they may do: read.
			"POST /apis/authentication.k8s.io/*/selfsubjectreviews read",
			"POST /apis/authorization.k8s.io/*/selfsubjectaccessreviews read",
			"POST /apis/authorization.k8s.io/*/selfsubjectrulesreviews read",
			// In a namespace.
			"GET,HEAD /api/v1/namespaces/{place}/** read",
			"GET,HEAD /apis/*/*/namespaces/{place}/** read",
			"DELETE /api/v1/namespaces/{place}/** delete",
			"DELETE /apis/*/*/namespaces/{place}/** delete",
			"POST,PUT,PATCH /api/v1/namespaces/{place}/** change",
			"POST,PUT,PATCH /apis/*/*/namespaces/{place}/** change",
			// The rest of the cluster: its nodes, its namespaces, its roles.
			"GET,HEAD /** read",
			"POST,PUT,PATCH,DELETE /** cluster",
		},
		Grid: map[string]string{"read": gridFree, "exec": gridApproval, "change": gridApproval, "delete": gridNever,
			"secrets": gridNever, "cluster": gridNever},
	}},
}

// The Google Cloud command line reads an access token from a file, and
// asks for no other: the token of a Google connection with the
// cloud-platform scope, its placeholder in the file.
var googleCloudHosts = []string{
	"cloudresourcemanager.googleapis.com", "compute.googleapis.com", "sqladmin.googleapis.com",
	"certificatemanager.googleapis.com", "container.googleapis.com", "run.googleapis.com",
	"logging.googleapis.com", "monitoring.googleapis.com", "storage.googleapis.com",
	"iam.googleapis.com", "serviceusage.googleapis.com", "dns.googleapis.com",
	"secretmanager.googleapis.com", "artifactregistry.googleapis.com", "cloudbuild.googleapis.com",
}

func init() {
	accessPresets = append(accessPresets, accessPreset{ID: "google-cloud", Name: "gcloud", Access: Access{
		Use:   "Google Cloud, as the user: gcloud reads its token from its file (install the Google Cloud CLI if it is missing). Its hosts are the APIs it uses: add one gcloud needs.",
		Hosts: googleCloudHosts, ConfigEnv: "CLOUDSDK_AUTH_ACCESS_TOKEN_FILE", Config: "{{placeholder}}",
		Classes: []string{
			// A secret's value, and who may do what.
			"* /**/secrets/*/versions/*:access secrets",
			"POST /**/*:setIamPolicy iam",
			"POST /*/projects/{place}/serviceAccounts/*/keys iam",
			"POST /**/*:getIamPolicy read",
			"POST /**/*:testIamPermissions read",
			// What reads with a POST: lists, searches, queries.
			"POST /**/*:list read",
			"POST /**/*:search* read",
			"POST /**/*:query read",
			"POST /**/*:batchGet* read",
			// In a project: /compute/v1/projects/p/..., /v1/projects/p/...
			"GET,HEAD /*/*/projects/{place}/** read",
			"GET,HEAD /*/projects/{place}/** read",
			"GET,HEAD /** read",
			"DELETE /*/*/projects/{place}/** delete",
			"DELETE /*/projects/{place}/** delete",
			"DELETE /** delete",
			"POST,PUT,PATCH /*/*/projects/{place}/** change",
			"POST,PUT,PATCH /*/projects/{place}/** change",
			"POST,PUT,PATCH /** change",
		},
		Grid: map[string]string{"read": gridFree, "change": gridApproval, "delete": gridNever, "secrets": gridNever, "iam": gridNever},
	}})
}

func accessPresetOf(id string) (accessPreset, bool) {
	for _, p := range accessPresets {
		if p.ID == id { // a copy: what fills a form never changes the preset
			p.Access.Hosts, p.Access.Classes, p.Access.Grid = slices.Clone(p.Access.Hosts), slices.Clone(p.Access.Classes), maps.Clone(p.Access.Grid)
			return p, true
		}
	}
	return accessPreset{}, false
}
