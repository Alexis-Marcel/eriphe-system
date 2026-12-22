package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Services: MCP servers run as long-lived containers on a device, like a
// Kubernetes Deployment of one replica behind a Service: eriphe-core keeps
// what each should be (its spec, its device), the device keeps its container
// running and serves it as a streamable HTTP MCP endpoint through the
// tunnel, and eriphe-core reaches it there (dialService). Who wants them is
// not this module's business: its owners say (service_owners.go), the
// catalog for its local servers (catalog_services.go), a channel for its
// own.
//
//	GET  /v1/device/assignments              the device's tasks, and its services
//	POST /v1/device/services/{name}/report   state, restarts, last error
//	device: /v1/services/{name}/mcp          the service's MCP endpoint

// RunSpec is how a service runs (a catalog server's `run`, a channel's
// own). Its secrets stay in files, read when its device fetches it.
type RunSpec struct {
	Image     string `json:"image"`
	Transport string `json:"transport"`      // stdio (the device holds its stdin and stdout) or http
	Port      int    `json:"port,omitempty"` // http: the port it listens on in its container
	Path      string `json:"path,omitempty"` // http: its MCP path, /mcp by default
	// Command line arguments, after the image's entrypoint.
	Args []string            `json:"args,omitempty"`
	Env  map[string]EnvValue `json:"env,omitempty"`

	Device string   `json:"device,omitempty"` // pin it to a device; empty lets the scheduler choose
	Needs  []string `json:"needs,omitempty"`  // device labels required
	// Arch: its image runs on this architecture only (amd64); none: any.
	Arch    string   `json:"arch,omitempty"`
	Prefers []string `json:"prefers,omitempty"` // cpu, memory or a device label

	Volume   bool   `json:"volume,omitempty"`   // a persistent /data, kept on its device
	User     string `json:"user,omitempty"`     // uid:gid, 1000:1000 by default; never root
	Writable bool   `json:"writable,omitempty"` // a writable root filesystem (read-only by default)
	Egress   *bool  `json:"egress,omitempty"`   // reach the network; true by default

	// Own: one of Eriphe's own images, which runs the version of
	// eriphe-core (pinnedImage); its owner says so, never a configuration.
	Own bool `json:"-"`
}

// EnvValue is a literal, or a secret read from a file: "x" or {"file": "/secrets/x"}.
type EnvValue struct {
	Value string
	File  string
}

func (e *EnvValue) UnmarshalJSON(raw []byte) error {
	if err := json.Unmarshal(raw, &e.Value); err == nil {
		return nil
	}
	var f struct {
		File string `json:"file"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil || f.File == "" {
		return errors.New(`an environment value is a string or {"file": "/path"}`)
	}
	e.File = f.File
	return nil
}

func (e EnvValue) MarshalJSON() ([]byte, error) {
	if e.File != "" {
		return json.Marshal(map[string]string{"file": e.File})
	}
	return json.Marshal(e.Value)
}

const (
	transportStdio = "stdio"
	transportHTTP  = "http"
	defaultUser    = "1000:1000"
)

var (
	serviceName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	envName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	userSpec    = regexp.MustCompile(`^([0-9]+)(:[0-9]+)?$`)
)

// normalize checks a run spec and fills in its defaults.
func (s RunSpec) normalize() (RunSpec, error) {
	if s.Image == "" || strings.ContainsAny(s.Image, " \t\n") || strings.HasPrefix(s.Image, "-") {
		return s, fmt.Errorf("bad image %q", s.Image)
	}
	switch s.Transport {
	case transportStdio:
		if s.Port != 0 || s.Path != "" {
			return s, errors.New("port and path are for the http transport")
		}
	case transportHTTP:
		if s.Port < 1 || s.Port > 65535 {
			return s, errors.New("the http transport needs the container's port")
		}
		if s.Path == "" {
			s.Path = "/mcp"
		}
		if !strings.HasPrefix(s.Path, "/") {
			return s, fmt.Errorf("bad path %q", s.Path)
		}
	default:
		return s, fmt.Errorf("transport is stdio or http, not %q", s.Transport)
	}
	for name, v := range s.Env {
		if !envName.MatchString(name) {
			return s, fmt.Errorf("bad environment variable name %q", name)
		}
		if v.File != "" && !filepath.IsAbs(v.File) && !strings.HasPrefix(v.File, vaultPrefix) {
			return s, fmt.Errorf("env %s: the file must be an absolute path or vault:<name>", name)
		}
	}
	if s.Device != "" && !deviceName.MatchString(s.Device) {
		return s, fmt.Errorf("bad device %q", s.Device)
	}
	if s.Arch != "" && s.Arch != "amd64" && s.Arch != "arm64" {
		return s, fmt.Errorf("arch is amd64 or arm64, not %q", s.Arch)
	}
	for _, l := range append(append([]string{}, s.Needs...), s.Prefers...) {
		if l == "" || strings.ContainsAny(l, " ,") {
			return s, fmt.Errorf("bad label %q", l)
		}
	}
	if s.User == "" {
		s.User = defaultUser
	}
	m := userSpec.FindStringSubmatch(s.User)
	if m == nil {
		return s, fmt.Errorf("user is uid or uid:gid in numbers, not %q", s.User)
	}
	if strings.TrimLeft(m[1], "0") == "" {
		return s, errors.New("a service never runs as root")
	}
	if s.Egress == nil {
		yes := true
		s.Egress = &yes
	}
	return s, nil
}

// checkServices validates run specs, by service name.
func checkServices(specs map[string]RunSpec) (map[string]RunSpec, error) {
	out := map[string]RunSpec{}
	for name, s := range specs {
		if !serviceName.MatchString(name) {
			return nil, fmt.Errorf("service %q: a name of lowercase letters, digits and dashes", name)
		}
		n, err := s.normalize()
		if err != nil {
			return nil, fmt.Errorf("service %s: %w", name, err)
		}
		if n.Own {
			n.Image, n.Own = pinnedImage(n.Image, version), false
		}
		out[name] = n
	}
	return out, nil
}

// Eriphe's own images (RunSpec.Own: the mail's, the calendar's, a
// channel's) read what eriphe-core writes them, which changes with it:
// they run the image of eriphe-core's version, not whatever image a
// machine pulled once (a device pulls an image it does not have, never a
// newer one). A new version of eriphe-core changes their specs, so their
// devices run the new image. The images are published under the same tags
// as eriphe-core's (.github/workflows/ci.yml): 0.79.0 for a release,
// sha-<commit> for a build of main. A development build ("dev") and an
// image named with its tag or digest are left as they are.
func pinnedImage(image, version string) string {
	if strings.Contains(image, "@") || strings.LastIndexByte(image, ':') > strings.LastIndexByte(image, '/') {
		return image
	}
	switch _, sha, dev := strings.Cut(version, "-dev+"); {
	case dev && sha != "":
		return image + ":sha-" + sha
	case dev, version == "", version == "dev", strings.ContainsAny(version, "+ "):
		return image
	}
	return image + ":" + version
}

func (s RunSpec) hash() string {
	raw, _ := json.Marshal(s)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:8])
}

func (s RunSpec) placement() placement {
	return placement{Service: true, Needs: s.Needs, Prefers: s.Prefers, Image: s.Image, Arch: s.Arch}
}

// lendService reads a service's environment, secrets included, for its
// device. The values are never stored or logged.
func lendService(s RunSpec) (map[string]string, error) {
	env := map[string]string{}
	for name, v := range s.Env {
		if v.File == "" {
			env[name] = v.Value
			continue
		}
		secret, err := readSecret(v.File)
		if err != nil {
			return nil, fmt.Errorf("env %s: %w", name, err)
		}
		env[name] = secret
	}
	return env, nil
}

// A device gone for longer than this loses its services to another device,
// unless they are pinned to it or keep data on it.
const serviceDeviceGrace = 5 * time.Minute

// serviceMoveAfter is how many failed starts on a device make a tool try
// another one.
const serviceMoveAfter = 3

// registerServices makes specs the desired services: new ones are placed,
// changed ones restart (on another device if theirs no longer fits), and
// those left out are removed, their containers stopped by their device. A
// service's volume stays on its device. specs are every service, every
// owner's: reconcileServices gathers them.
func (c *core) registerServices(specs map[string]RunSpec) error {
	specs, err := checkServices(specs)
	if err != nil {
		return err
	}
	rows, err := c.store.services()
	if err != nil {
		return err
	}
	have := map[string]*ServiceRow{}
	for _, r := range rows {
		have[r.Name] = r
	}
	for name, spec := range specs {
		old := have[name]
		delete(have, name)
		if old != nil && old.Hash == spec.hash() {
			continue
		}
		if err := c.store.putService(name, spec); err != nil {
			return err
		}
		c.failedOn.Delete(name) // a new spec gets a new chance everywhere
		if old != nil && old.Device != "" {
			// A new pin, or new needs: the device may not fit any more.
			devices, _ := c.store.devices()
			if spec.Device != "" && spec.Device != old.Device || !deviceFits(devices, old.Device, spec.placement()) {
				c.store.unassignService(name, "")
			}
		}
	}
	for name := range have {
		if err := c.store.deleteService(name); err != nil {
			return err
		}
		log.Printf("service %s removed", name)
	}
	c.placeServices()
	c.bump()
	return nil
}

func deviceFits(devices []DeviceRow, name string, p placement) bool {
	for _, n := range devices {
		if n.Name == name {
			return p.fits(n)
		}
	}
	return false
}

// movable says whether the scheduler may move a service: one pinned to a
// device, or keeping a /data there, stays.
func movable(s RunSpec) bool { return s.Device == "" && !s.Volume }

// serviceDevices narrows the devices a tool may go to. A tool must answer at
// 8 am and at midnight: the always-on devices first, the others only when
// none of those can run it. The device it kept failing on (service_avoid.go)
// is left out while another online device can take it: with none, the tool
// waits there rather than for a machine that is off.
func serviceDevices(devices []DeviceRow, p placement, avoid string) []DeviceRow {
	var steady, rest, avoided []DeviceRow
	for _, n := range devices {
		switch {
		case !p.fits(n):
		case n.Name == avoid:
			avoided = append(avoided, n)
		case parseInfo(n).AlwaysOn:
			steady = append(steady, n)
		default:
			rest = append(rest, n)
		}
	}
	pick := steady
	if len(pick) == 0 {
		pick = rest
	}
	online := func(n DeviceRow) bool { return n.Online }
	switch {
	case !slices.ContainsFunc(pick, online) && slices.ContainsFunc(avoided, online):
		return avoided
	case len(pick) == 0:
		return devices // none other: the scheduler says why
	}
	return pick
}

// elsewhere reports whether an online device other than the one to avoid
// can take a tool that keeps failing there.
func elsewhere(devices []DeviceRow, p placement, avoid string) bool {
	return slices.ContainsFunc(serviceDevices(devices, p, avoid), func(n DeviceRow) bool {
		return n.Online && n.Name != avoid
	})
}

// steadyOnline reports whether an online always-on device, other than the
// one to avoid, can run p.
func steadyOnline(devices []DeviceRow, p placement, avoid string) bool {
	return slices.ContainsFunc(steadyDevices(devices, p), func(n DeviceRow) bool { return n.Name != avoid })
}

// placeServices gives a device to the services without one, and takes theirs
// from the services whose device has been gone too long. It runs when a device
// answers, and every 15 seconds.
func (c *core) placeServices() {
	c.placing.Lock()
	defer c.placing.Unlock()
	rows, err := c.store.services()
	if err != nil {
		log.Printf("store: %v", err)
		return
	}
	devices, err := c.store.devices()
	if err != nil {
		log.Printf("store: %v", err)
		return
	}
	byName := map[string]DeviceRow{}
	for _, n := range devices {
		byName[n.Name] = n
	}
	changed := false
	for _, r := range rows {
		if r.Desired != desiredRunning {
			continue
		}
		avoid := c.avoided(r.Name)
		if r.Device != "" {
			n, known := byName[r.Device]
			fits := r.Spec.placement().fits(n)
			switch {
			case n.Online && fits && (parseInfo(n).AlwaysOn || !movable(r.Spec) || !steadyOnline(devices, r.Spec.placement(), avoid)):
				continue
			case n.Online && fits:
				// A tool on a machine that sleeps, now that one that does not can take it.
			case n.Online && !movable(r.Spec):
				continue // it waits for its device to run services again
			case n.Online:
				// Its device cannot run it now (its container engine does not
				// answer): it goes elsewhere meanwhile, and comes back once the
				// device can again, if that one is always on. Nothing is avoided.
			case !known:
				// The device was forgotten: its services, volumes or not, go elsewhere.
			case n.Suspended && r.Spec.Device == "" && !r.Spec.Volume:
				// Its access is cut (device_access.go): what can move goes now.
			case r.Spec.Device != "" || r.Spec.Volume:
				continue // it waits for its device
			case time.Since(n.LastSeen) < serviceDeviceGrace:
				continue
			}
			log.Printf("service %s leaves device %s", r.Name, r.Device)
			c.store.unassignService(r.Name, fmt.Sprintf("device %s is gone", r.Device))
			r.Device = ""
			changed = true
		}
		candidates := devices
		if movable(r.Spec) {
			candidates = serviceDevices(devices, r.Spec.placement(), avoid)
		}
		name, err := schedule(candidates, r.Spec.Device, r.Spec.placement(), c.serviceLoad)
		if err != nil {
			if err.Error() != r.PendingReason {
				c.store.updateService(r.Name, map[string]any{"pending_reason": err.Error()})
			}
			continue
		}
		if ok, _ := c.store.assignService(r.Name, name); ok {
			log.Printf("service %s placed on %s", r.Name, name)
			changed = true
		}
	}
	if changed {
		c.bump()
	}
}

// serviceLoad is what a device already runs, for the scheduler's score.
func (c *core) serviceLoad(device string) (int, error) {
	tasks, err := c.store.activeCount(device)
	if err != nil {
		return 0, err
	}
	return tasks + c.store.serviceCount(device), nil
}

// deviceService is one service as its device receives it, with its secrets.
type deviceService struct {
	Name string            `json:"name"`
	Hash string            `json:"hash"`
	Spec deviceServiceSpec `json:"spec"`
}

type deviceServiceSpec struct {
	Image     string            `json:"image"`
	Transport string            `json:"transport"`
	Port      int               `json:"port,omitempty"`
	Path      string            `json:"path,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	User      string            `json:"user"`
	Writable  bool              `json:"writable,omitempty"`
	Volume    bool              `json:"volume,omitempty"`
	Egress    bool              `json:"egress"`
}

// serviceAssignments are the services a device must run, their secrets read
// now. One whose secret cannot be read fails, and is left out.
func (c *core) serviceAssignments(device string) ([]deviceService, error) {
	rows, err := c.store.services()
	if err != nil {
		return nil, err
	}
	out := []deviceService{}
	for _, r := range rows {
		if r.Device != device || r.Desired != desiredRunning {
			continue
		}
		env, err := lendService(r.Spec)
		if err != nil {
			msg := err.Error()
			if r.State != stateFailed || r.Error != msg {
				log.Printf("service %s fails: %v", r.Name, err)
				c.store.updateService(r.Name, map[string]any{"state": stateFailed, "error": msg})
			}
			continue
		}
		if _, set := env["TZ"]; !set && c.conf().TimeZone != "" {
			env["TZ"] = c.conf().TimeZone // its dates in the user's zone, like the tasks'
		}
		s := r.Spec
		out = append(out, deviceService{Name: r.Name, Hash: r.Hash, Spec: deviceServiceSpec{
			Image: s.Image, Transport: s.Transport, Port: s.Port, Path: s.Path, Args: s.Args, Env: env,
			User: s.User, Writable: s.Writable, Volume: s.Volume, Egress: s.Egress == nil || *s.Egress}})
	}
	return out, nil
}

// serviceReport is what a device says about one of its services.
type serviceReport struct {
	State    string `json:"state"` // starting, running, failed (restarting), stopped
	Restarts int    `json:"restarts"`
	Error    string `json:"error,omitempty"`
}

func (c *core) handleServiceReport(w http.ResponseWriter, r *http.Request) {
	device, ok := c.deviceFromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	s, err := c.store.service(r.PathValue("name"))
	if err != nil || s.Device != device {
		http.Error(w, "no such service on this device", http.StatusNotFound)
		return
	}
	var in serviceReport
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "bad report", http.StatusBadRequest)
		return
	}
	switch in.State {
	case "starting", stateRunning, stateFailed, stateStopped:
	default:
		http.Error(w, "unknown state", http.StatusBadRequest)
		return
	}
	c.store.updateService(s.Name, map[string]any{"state": in.State, "restarts": in.Restarts,
		"error": tail(in.Error, 2000)})
	if in.State == stateRunning && s.State != stateRunning {
		c.serviceRuns(s.Name, device)
		c.serviceRunning(s.Name)
	}
	if in.State == stateFailed && in.Restarts >= serviceMoveAfter && movable(s.Spec) {
		go c.moveFailed(s.Name, device, in.Restarts)
	}
	w.WriteHeader(http.StatusNoContent)
}

// moveFailed takes a service that keeps failing on a device (an image the
// machine cannot pull, say) to another one, if another online device can
// take it: else it stays, its device spacing out its restarts. The device is
// then avoided for a while (service_avoid.go), longer each time, until the
// service runs there or its spec changes. Only the service's own failures
// count: a device whose container engine does not answer counts none
// (device/service.go), it is unavailable and its services wait elsewhere
// (placeServices).
func (c *core) moveFailed(name, device string, restarts int) {
	devices, err := c.store.devices()
	if err != nil {
		log.Printf("store: %v", err)
		return
	}
	s, err := c.store.service(name)
	if err != nil || s.Device != device || !elsewhere(devices, s.Spec.placement(), device) {
		return
	}
	d := c.avoid(name, device)
	log.Printf("service %s failed %d times on %s, trying another device; %s avoided for %s", name, restarts, device, device, d)
	c.store.unassignService(name, fmt.Sprintf("failed on device %s", device))
	c.placeServices()
	c.bump()
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// handleServices lists the services and where they run (admin only).
func (c *core) handleServices(w http.ResponseWriter, _ *http.Request) {
	rows, err := c.store.services()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if rows == nil {
		rows = []*ServiceRow{}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	writeJSON(w, http.StatusOK, rows)
}

// serviceEndpoint is how eriphe-core reaches a running service: its device's
// MCP endpoint, through the tunnel. The client has no timeout: an MCP
// session keeps a stream open.
func (c *core) serviceEndpoint(name string) (*http.Client, string, error) {
	s, err := c.store.service(name)
	if err != nil {
		return nil, "", err
	}
	switch {
	case s.Device == "":
		reason := s.PendingReason
		if reason == "" {
			reason = "not placed yet"
		}
		return nil, "", fmt.Errorf("service %s has no device: %s", name, reason)
	case s.State != stateRunning:
		msg := fmt.Sprintf("service %s is %s on %s", name, s.State, s.Device)
		if s.Error != "" {
			msg += ": " + s.Error
		}
		return nil, "", errors.New(msg)
	}
	n := c.device(s.Device)
	if !n.connected() {
		return nil, "", fmt.Errorf("service %s: device %s is not connected", name, s.Device)
	}
	return n.stream, "http://device/v1/services/" + name + "/mcp", nil
}

// dialService opens an MCP transport to a running service: for the
// catalog's pool (its dialLocal), and for a serviceClient.
func (c *core) dialService(_ context.Context, name string) (mcp.Transport, error) {
	client, url, err := c.serviceEndpoint(name)
	if err != nil {
		return nil, err
	}
	return &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: client}, nil
}
