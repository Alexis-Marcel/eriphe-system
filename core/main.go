// eriphe-core is Eriphe's control plane: it keeps the state of devices and
// tasks, schedules tasks on devices, follows them, lends accesses, and gives
// the brain its tools over MCP.
//
//	eriphe-core -data /data                                      # no file: defaults, files in /data
//	eriphe-core -config core.json
//	eriphe-core join-token -config core.json -name pc            # prints how to join a new device
//	eriphe-core join-token -config core.json -name pc -rejoin    # lets device pc join again
//	eriphe-core join-token -data /data -name pc -quiet           # prints the token alone
//	eriphe-core auth reset                                       # the workspace's sign-in back to the password
//	eriphe-core auth show                                        # how one signs in, without secrets
//	eriphe-core auth oidc -issuer … -client-id … -client-secret-stdin -allow-sub …   # an identity provider
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	_ "time/tzdata" // the calendar form checks time zones; the image has no zoneinfo

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// version is set at build time (the image: X.Y.Z for a release,
// X.Y.Z-dev+<commit> for a build of main, see the Dockerfile and the
// README's "Versions").
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "join-token" {
		joinTokenCommand(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "remote-address" {
		if err := remoteAddressCommand(os.Stdout, os.Args[2:]); err != nil {
			log.Fatal(err) // remote.go
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "auth" {
		authCommand(os.Args[2:]) // web_signin.go
		return
	}
	path := flag.String("config", "", "configuration file (without one, defaults in -data)")
	data := flag.String("data", envOr("ERIPHE_DATA", defaultData), "where eriphe-core keeps its files without a configuration file (env ERIPHE_DATA)")
	flag.Parse()
	cfg, err := loadOrDefault(*path, *data)
	if err != nil {
		log.Fatal(err)
	}
	// The container runs in UTC: every time shown to me or the brain is in my zone.
	time.Local = cfg.location
	log.Printf("time zone: %s", cfg.TimeZone)
	store, err := openStore(cfg.DB)
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	// The vault first: every secret of the configuration may be in it.
	if err := startVault(cfg, store); err != nil {
		log.Printf("vault: %v", err)
	}
	token, err := readSecret(cfg.TokenFile)
	if err != nil {
		log.Fatalf("token: %v", err)
	}
	// The intentions an older eriphe-core kept in memory.db, copied once
	// into core.db before anything reads them (intentions_import.go).
	if got, err := importIntentions(store, cfg.memoryDB()); err != nil {
		log.Fatalf("intentions: importing %s: %v (move it aside to start without its intentions)", cfg.memoryDB(), err)
	} else if got.Intentions > 0 || got.Log > 0 {
		log.Printf("intentions: %d intentions and %d log entries imported from %s into core.db; %s is kept, no longer read",
			got.Intentions, got.Log, cfg.memoryDB(), filepath.Base(cfg.memoryDB()))
	}
	c := newCore(cfg, store)
	c.token = token
	c.startMachineTLS() // machine_tls.go
	// The graph's nodes, in their own repository (nodes.go).
	if nodes, err := openNodes(cfg, store.db, c.userLang()); err != nil {
		log.Printf("nodes: %v", err)
	} else {
		c.useNodes(nodes)
		// The files of messages kept apart before #830, copied once into
		// file nodes; their folder is left as it is (attachments_convert.go).
		if n, err := c.convertAttachments(); err != nil {
			log.Printf("attachments: %v", err)
		} else if n > 0 {
			log.Printf("attachments: %d copied into file nodes; %s is kept, no longer read", n, c.oldAttachmentDir())
		}
	}
	if err := c.reconcileServices(); err != nil {
		log.Fatalf("services: %v", err)
	}
	c.run(context.Background())
	c.pool.run(context.Background())
	if _, err := c.ensureToolReview(); err != nil { // « Outils à revoir » (tool_review.go)
		log.Printf("tools review: %v", err)
	}

	server := newMCPServer(c)
	c.self = server
	mux := http.NewServeMux()
	// The API token, or an assistant's (self_url), which opens nothing else.
	mux.Handle("/mcp", selfMCPHandler(server, token))
	mux.Handle("POST /v1/messages", bearer(token, http.HandlerFunc(c.handlePostMessage)))
	mux.Handle("GET /v1/messages", bearer(token, http.HandlerFunc(c.handleGetMessages)))
	// The channels the user added, each with its own token (channel_in.go,
	// channel_out.go); /v1/voice is the same, for Home Assistant's
	// integration before it moved.
	mux.Handle("POST /v1/channel", http.HandlerFunc(c.handleChannelIn))
	mux.Handle("GET /v1/channel", http.HandlerFunc(c.handleChannelInfo))
	mux.Handle("GET /v1/channel/out", http.HandlerFunc(c.handleChannelOut))
	mux.Handle("POST /v1/voice", http.HandlerFunc(c.handleChannelIn))
	mux.Handle("GET /v1/voice", http.HandlerFunc(c.handleChannelInfo))
	c.taskRoutes(mux, token)
	c.serverRoutes(mux, token)
	c.catalogRoutes(mux, token)
	c.assistantRoutes(mux, token) // assistants.go
	c.vaultRoutes(mux, token)
	c.folderRoutes(mux, token)       // folders.go
	c.deviceAccessRoutes(mux, token) // device_access.go
	mux.Handle("POST /v1/join-tokens", bearer(token, http.HandlerFunc(c.handleJoinToken)))
	mux.Handle("GET /v1/devices", bearer(token, http.HandlerFunc(c.handleDevices)))
	mux.Handle("GET /v1/version", bearer(token, http.HandlerFunc(c.handleVersion)))
	mux.Handle("DELETE /v1/devices/{name}", bearer(token, http.HandlerFunc(c.handleDeleteDevice)))
	mux.Handle("GET /v1/devices/tls", bearer(token, http.HandlerFunc(c.handleDevicesTLS)))
	mux.Handle("PUT /v1/devices/tls", bearer(token, http.HandlerFunc(c.handleDevicesTLS)))
	// Devices authenticate with their join token, then with their own secret.
	mux.HandleFunc("POST /v1/devices/join", c.handleJoin)
	mux.HandleFunc("GET /v1/devices/connect", c.handleConnect)
	mux.HandleFunc("GET /v1/device/assignments", c.handleAssignments)
	mux.HandleFunc("POST /v1/device/tasks/{id}/report", c.handleReport)
	mux.Handle("/v1/device/tasks/{id}/mcp/{server}", c.taskMCPHandler())
	mux.Handle("/v1/device/tasks/{id}/model/{path...}", c.taskModelHandler())     // model_relay.go
	mux.Handle("/v1/device/tasks/{id}/access", c.taskAccessHandler())             // lent_access.go
	mux.Handle("POST /v1/device/tasks/{id}/ssh", c.taskSSHHandler())              // lent_ssh.go
	mux.Handle("GET /v1/device/tasks/{id}/ssh/connect", c.taskSSHTunnelHandler()) // lent_ssh.go
	mux.HandleFunc("GET /v1/device/tasks/{id}/skills/{sha}", c.handleTaskSkill)   // skills_tasks.go
	mux.HandleFunc("POST /v1/device/tasks/{id}/files", c.handleTaskFilePut)       // task_files.go
	mux.HandleFunc("GET /v1/device/tasks/{id}/files/{node}", c.handleTaskFileGet) // task_files.go
	mux.HandleFunc("POST /v1/device/services/{name}/report", c.handleServiceReport)
	mux.HandleFunc("POST /v1/device/certificate", c.handleDeviceCertificate)
	mux.HandleFunc("GET /v1/device/sync/{peer}", c.handleDeviceSync) // sync_relay.go
	mux.Handle("GET /v1/services", bearer(token, http.HandlerFunc(c.handleServices)))
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	// Remote access over the tailnet (remote.go): the same API, and the workspace.
	c.remote = newRemoteAccess(store, cfg.DB, mux)
	if c.machines != nil {
		c.remote.clientCAs = c.machines.pool
	}
	go c.runAssistants(context.Background(), token)
	go c.runIntentions(context.Background()) // brain_wake.go
	go c.runNodes(context.Background())
	go c.runEvents(context.Background())   // event_sources.go
	go c.runSkills(context.Background())   // skill_runs.go
	go c.runMonitors(context.Background()) // monitors.go
	go c.updates.run(context.Background())
	if cfg.Web != nil {
		go func() { log.Fatalf("web: %v", c.serveWeb(cfg)) }()
	}

	log.Printf("eriphe-core %s listening on %s", version, cfg.Listen)
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.Serve(c.apiListener(ln)))
}

// joinTokenCommand asks the running eriphe-core for a join token and prints
// the command that joins a device with it.
func joinTokenCommand(args []string) {
	fs := flag.NewFlagSet("join-token", flag.ExitOnError)
	path := fs.String("config", "", "configuration file (without one, defaults in -data)")
	data := fs.String("data", envOr("ERIPHE_DATA", defaultData), "eriphe-core's data directory, without a configuration file (env ERIPHE_DATA)")
	ttl := fs.Duration("ttl", 24*time.Hour, "how long the token is valid")
	name := fs.String("name", "", "name of the device the token is for (required)")
	rejoin := fs.Bool("rejoin", false, "let the device already registered under -name join again, with a new secret")
	quiet := fs.Bool("quiet", false, "print the token alone, for a script")
	fs.Parse(args)
	if !deviceName.MatchString(*name) {
		log.Fatal("give the device's name: join-token -name pc (lowercase letters, digits, dashes)")
	}
	cfg, err := loadOrDefault(*path, *data)
	if err != nil {
		log.Fatal(err)
	}
	if strings.HasPrefix(cfg.TokenFile, vaultPrefix) {
		store, err := openStore(cfg.DB)
		if err != nil {
			log.Fatalf("store: %v", err)
		}
		if err := startVault(cfg, store); err != nil {
			log.Fatalf("vault: %v", err)
		}
	}
	token, err := readSecret(cfg.TokenFile)
	if err != nil {
		log.Fatalf("token: %v", err)
	}
	_, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		log.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+port+"/v1/join-tokens?"+joinQuery(*name, *rejoin, *ttl), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Token   string    `json:"token"`
		Expires time.Time `json:"expires"`
		CAHash  string    `json:"ca_hash"`
	}
	if resp.StatusCode != http.StatusCreated {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		log.Fatalf("eriphe-core answered %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		log.Fatal(err)
	}
	if *quiet {
		fmt.Println(out.Token)
		return
	}
	url := cfg.PublicURL
	if url == "" {
		url = "http://<this machine>:" + port
		if out.CAHash != "" {
			url = "https://<this machine>:" + port // the device checks the CA from its join on
		}
	}
	where := "On the new machine:"
	if *rejoin {
		where = "On the machine, after deleting device.json in the device's root:"
	}
	pin := ""
	if out.CAHash != "" {
		pin = " -ca-hash " + out.CAHash
	}
	fmt.Printf("Join token for %s, single use, valid until %s:\n\n  %s\n\n%s\n\n  eriphe-device -core %s -join-token %s -name %s%s\n",
		*name, out.Expires.Local().Format("2006-01-02 15:04"), out.Token, where, url, out.Token, *name, pin)
}

func joinQuery(name string, rejoin bool, ttl time.Duration) string {
	q := neturl.Values{"name": {name}, "ttl": {ttl.String()}}
	if rejoin {
		q.Set("rejoin", "1")
	}
	return q.Encode()
}

func bearer(token string, next http.Handler) http.Handler { return bearerAny(next, token) }

// bearerAny lets a request through with any of tokens.
// selfMCPHandler serves eriphe-core's own MCP server at /mcp: to the API
// token, or an assistant's (self_url), which opens nothing else.
func selfMCPHandler(server *mcp.Server, token string) http.Handler {
	return bearerAny(mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true},
	), token, assistantToken(token))
}

func bearerAny(next http.Handler, tokens ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if clearFromInternet(r) {
			http.Error(w, errClearFromInternet, http.StatusForbidden)
			return
		}
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		ok := 0
		for _, token := range tokens {
			ok |= subtle.ConstantTimeCompare([]byte(got), []byte(token))
		}
		if ok != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
