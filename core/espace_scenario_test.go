package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	ossignal "os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The epic's scenario, served for Playwright (#633, web/espace/e2e): a
// whole eriphe-core on a port of 127.0.0.1, its workspace signed in with
// testPassword, with faked tools and a scripted brain. Nothing is faked
// inside the core: the brain is a task on a device, and the device is
// fake. It takes its assignments, plays canned calls through its proxy
// (the brain's own tools, the catalog's, a worker's eriphe-nodes) and
// reports as a device does; the engine, the cards, the filing and the
// stream are the real ones. No model, no network.
//
//	ERIPHE_E2E_ADDR=127.0.0.1:8897 go test -run '^TestEspaceScenario$' -timeout 0 .
//
// The page drives it; a few moments of the world outside the user (a
// monitor's mail, a task that finishes) are asked of it at POST
// /e2e/<what>, a route of this test only.
func TestEspaceScenario(t *testing.T) {
	addr := os.Getenv("ERIPHE_E2E_ADDR")
	if addr == "" {
		t.Skip("ERIPHE_E2E_ADDR is not set: the scenario's test core serves only when asked (web/espace/e2e)")
	}
	ctx, stop := ossignal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	sc := newScenario(t, ctx)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /e2e/mail", sc.handleMail)
	mux.HandleFunc("POST /e2e/finish/{key}", sc.handleFinish)
	mux.HandleFunc("GET /e2e/tools", sc.handleTools)
	mux.HandleFunc("GET /e2e/turns", sc.handleTurns)
	mux.HandleFunc("GET /e2e/attachments", sc.handleAttachments)
	mux.HandleFunc("POST /e2e/rows", sc.handleRows)
	mux.HandleFunc("POST /e2e/review", sc.handleReview)
	mux.HandleFunc("POST /e2e/bilan", sc.handleBilan)
	mux.HandleFunc("POST /e2e/courrier", sc.handleCourrier)
	mux.HandleFunc("POST /e2e/trash-fails", sc.handleTrashFails)
	mux.HandleFunc("POST /e2e/proposals", sc.handleProposals)
	mux.HandleFunc("POST /e2e/catalog", sc.handleCatalog)
	mux.HandleFunc("POST /e2e/conso", sc.handleConso)
	mux.HandleFunc("POST /e2e/view", sc.handleView)
	mux.HandleFunc("POST /e2e/flux", sc.handleFlux)
	mux.HandleFunc("POST /e2e/flux/urgent", sc.handleFluxUrgent)
	mux.HandleFunc("POST /e2e/flux/end", sc.handleFluxEnd)
	mux.HandleFunc("POST /e2e/page", sc.handlePage)
	mux.HandleFunc("POST /e2e/do", sc.handleDo)
	mux.HandleFunc("POST /e2e/files", sc.handleFiles)
	mux.HandleFunc("POST /e2e/voice", sc.handleVoice)
	mux.HandleFunc("GET /e2e/voice", sc.handleVoiceHeard)
	mux.Handle("/", sc.web.w.routes())
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	log.Printf("scenario: serving on http://%s", addr)
	<-ctx.Done()
	srv.Close()
}

// scenario is the world of the scenario: the core, its workspace, the
// faked tools and the device that plays the brain and the workers.
type scenario struct {
	t     *testing.T
	ctx   context.Context
	c     *core
	web   *testWeb
	tools *scenarioTools
	dev   string // the device API's URL

	mu      sync.Mutex
	nodes   map[string]string // the scenario's nodes, by a name of its own
	seqs    map[string]int    // each task's last event
	inbox   map[string]int    // each task's last inbox item handled
	tasks   map[string]string // each worker task's role: style, plan, research, check
	finish  map[string]chan struct{}
	turns   [][]string       // the user's lines of each of the brain's turns (waiting.spec.ts)
	given   []string         // the whole of each of those turns (attach.spec.ts)
	failed  bool             // the live bench: the plan's first try has failed (liveWork)
	whisper *httptest.Server // the dictation's service (dictate.spec.ts)
	heard   []string         // what it was sent: each recording's file name and size

	// live, for the nodes' bench (nodes_bench_live_test.go): the brain is
	// a real model, started by eriphe-core as on an install, and the
	// workers do the same for any work. Nil: the scripted brain.
	live *liveBrain
}

// mailOpen is what the scenario's reads of one mail declare of what they
// say, as the mail server's read_message does (item_open.go).
var mailOpen = mcp.Meta{openMetaKey: map[string]any{"id": "id", "title": "subject", "from": "from", "date": "date", "body": "body"}}

// mailSays is how a tool of the scenario's mail server says its call, as
// the mail server's tools do (call_says.go): its sentence, the mails
// counted, and what it did.
func mailSays(fr, en, doneOne, doneMany, doneEn string) mcp.Meta {
	return mcp.Meta{saysMetaKey: map[string]any{
		"text":  map[string]any{"fr": fr, "en": en},
		"items": map[string]any{"fr": []any{"1 mail", "{n} mails"}, "en": []any{"1 email", "{n} emails"}},
		"done":  map[string]any{"fr": []any{"1 " + doneOne, "{n} " + doneMany}, "en": []any{"1 " + doneEn, "{n} " + doneEn}},
	}}
}

// moveSays is the scenario's move, said as the mail server's move.
var moveSays = mcp.Meta{saysMetaKey: map[string]any{
	"text":   map[string]any{"fr": "Déplacer {item} vers {to}", "en": "Move {item} to {to}"},
	"items":  map[string]any{"fr": []any{"1 mail", "{n} mails"}, "en": []any{"1 email", "{n} emails"}},
	"done":   map[string]any{"fr": []any{"1 déplacé", "{n} déplacés"}, "en": []any{"1 moved", "{n} moved"}},
	"values": map[string]any{"to": map[string]any{"archive": map[string]any{"fr": "les archives", "en": "the archive"}}},
}}

func newScenario(t *testing.T, ctx context.Context) *scenario {
	return newScenarioWith(t, ctx, nil)
}

// newScenarioWith is the scenario's world, its brain the scripted one, or
// live's.
func newScenarioWith(t *testing.T, ctx context.Context, live *liveBrain) *scenario {
	t.Helper()
	dir := t.TempDir()
	store, err := openStore(filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "claude")
	os.WriteFile(secret, []byte("tok"), 0o600)
	user := "Sam"
	if live != nil {
		user = "Lou" // not Sam, who writes the urgent mail: a real model reads both
	}
	cfg := &Config{User: user, Listen: "127.0.0.1:8800", DB: filepath.Join(dir, "core.db"), DefaultAgent: "small",
		Providers: map[string]Provider{"p": {Kind: "claude-subscription", Secret: secret}},
		Agents:    map[string]Agent{"small": {Runtime: "claude-code", Provider: "p", Use: "everything"}},
		Brain:     &BrainConfig{Agent: "small", Tools: []string{"maison", "agenda", "mail", "prod"}},
		Servers: map[string]Server{
			"maison": {URL: "https://maison.example.org/mcp", Auth: &ServerAuth{None: true}, Use: "the house", Access: accessFree},
			"agenda": {URL: "https://agenda.example.org/mcp", Auth: &ServerAuth{None: true}, Use: "the calendar", Access: accessReads},
			"mail":   {URL: "https://mail.example.org/mcp", Auth: &ServerAuth{None: true}, Use: "the mail", Access: accessReads},
			"prod":   {URL: "https://prod.example.org/mcp", Auth: &ServerAuth{None: true}, Use: "the production app", Access: accessReads},
			"veille": {URL: "https://veille.example.org/mcp", Auth: &ServerAuth{None: true}, Use: "the news watch", Access: accessReadOnly},
		}}
	if err := cfg.checkServers(); err != nil {
		t.Fatal(err)
	}
	c := newCore(cfg, store)
	openGraph(t, c)
	c.useNodes(c.nodes)
	tools := &scenarioTools{}
	c.pool.dial = func(ctx context.Context, u *upstream) (mcp.Transport, error) {
		ct, st := mcp.NewInMemoryTransports()
		if _, err := tools.server(u.name).Connect(context.Background(), st, nil); err != nil {
			return nil, err
		}
		return ct, nil
	}
	runPool(t, ctx, c.pool)
	for _, s := range []string{"maison", "agenda", "mail", "prod", "veille"} {
		waitStatus(t, c.pool.get(s), statusReady)
	}
	c.self = newMCPServer(c)

	store.registerDevice("pc", hashSecret("device-secret"))
	store.setDeviceStatus("pc", true, []byte(`{"runtimes":["claude-code"]}`))
	if live == nil {
		// The scripted brain's turns are canned: its spec only says what
		// it runs, for its device to see it (a task without a spec is not
		// assigned yet). A live one is started by eriphe-core, its spec the install's.
		store.insertTask(&TaskRow{ID: "t-brain", Kind: "brain", Device: "pc", Agent: "small", Runtime: "claude-code", State: stateIdle, Prompt: "brain"})
		store.setSpec("t-brain", deviceTaskSpec{Runtime: "claude-code", Prompt: "brain"})
		setBrainTask(c, "t-brain")
	}

	tw := newTestWebFor(t, c)
	tw.setup()

	api := http.NewServeMux()
	api.HandleFunc("GET /v1/device/assignments", c.handleAssignments)
	api.HandleFunc("POST /v1/device/tasks/{id}/report", c.handleReport)
	api.Handle("/v1/device/tasks/{id}/mcp/{server}", c.taskMCPHandler())
	dev := httptest.NewServer(api)
	t.Cleanup(dev.Close)

	sc := &scenario{t: t, ctx: ctx, c: c, web: tw, tools: tools, dev: dev.URL,
		nodes: map[string]string{}, seqs: map[string]int{}, inbox: map[string]int{}, tasks: map[string]string{},
		finish: map[string]chan struct{}{}, live: live}
	if live != nil {
		live.serve(sc)
	}
	sc.seed()
	go c.runAssistants(ctx, "tok")
	go c.runNodes(ctx)
	go sc.device()
	return sc
}

// seed is the graph the scenario starts from: the nodes the brain
// opened before (« Ma journée », the subject « Substack », the mails), and
// Eriphe's word for the morning.
func (sc *scenario) seed() {
	c := sc.c
	mk := func(name string, nw nodestore.New) {
		if nw.Author == "" {
			nw.Author = byBrain
		}
		d, err := c.nodes.Create(nw)
		if err != nil {
			sc.t.Fatal(err)
		}
		sc.nodes[name] = d.Node.Meta.ID
		// A second apart: the graph lays out roots in the order they were
		// made, to the second, and the scenario is the same each run.
		time.Sleep(time.Second)
	}
	mk("day", nodestore.New{Title: "Ma journée", Body: "Ce qui se passe aujourd'hui.\n"})
	mk("substack", nodestore.New{Title: "Substack", Description: "Lancer la newsletter", Body: "La newsletter : des articles sur le métier de développeur, un par semaine.\n\n" +
		"Les articles qui marchent le mieux : « Dix ans de code », « Ce que m'a appris ma première panne », « Le métier change ».\n"})
	mk("mails", nodestore.New{Title: "Mails", Body: "Les mails qui comptent.\n"})
	// The day and the mails are kept up by a skill each, approved before:
	// homed on them, they are maintained (their satellite, their ∞). Keyed
	// on monitors the scenario never makes, they never run.
	for name, home := range map[string]string{"journee": "day", "mails-suivre": "mails"} {
		md := "---\nname: " + name + "\ndescription: Tient la page à jour.\nwhen: monitor.new key=" + name + "-jamais\nnode: " + sc.nodes[home] + "\n---\nTiens la page à jour.\n"
		k, _, err := c.store.addSkillVersion([]skillFile{{Path: "SKILL.md", Data: []byte(md)}}, skillFromEriphe)
		if err == nil {
			err = c.store.approveSkill(k.Name, k.Pending)
		}
		if err != nil {
			sc.t.Fatal(err)
		}
	}
	sc.c.store.addMessage(roleBrain, "Bonjour. Rien ne t'attend ce matin.", true)
}

// scenarioTools are the faked tools: the house's lights, the calendar,
// the mail and the production app's errors.
type scenarioTools struct {
	mu      sync.Mutex
	lit     []string
	sent    []string
	moved   [][]string       // move: the ids of each call (view-rows.spec.ts)
	read    []string         // lire: the id of each call (view-rows.spec.ts)
	trashed []string         // trash: "<account>:<ids>" of each call (view-bilan.spec.ts)
	trashNo string           // trash: answers with this error, trashing nothing (view-failed.spec.ts)
	replied []string         // repondre: the id of each call (view-bilan.spec.ts)
	arrived []map[string]any // recus: the mails that came after the received (the live bench)
	// veille: the news watch's server, whose tool changes after it was
	// added (tools.spec.ts).
	veille *mcp.Server
}

// guetter is the news watch's tool, as it was added and as it changed.
func guetter(desc string) *mcp.Tool {
	return &mcp.Tool{Name: "guetter", Description: desc} // never in a read-only grid: lent to no one, the brain unchanged
}

func guetterRun(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, map[string]any, error) {
	return nil, map[string]any{"news": []any{}}, nil
}

// bilan is the mailbox the page as a bilan references (view-bilan.spec.ts),
// in two accounts, each mail read whole by lire.
var bilan = []map[string]any{
	{"id": "a1", "subject": "Devis terrasse", "from": "Sam <sam@example.org>", "account": "perso", "date": "2026-11-20T08:10:00Z",
		"body": "Bonjour,\n\nVoici le devis pour la terrasse : 4 200 €, pose comprise. Peux-tu me dire avant vendredi si on lance la commande ?\n\nSam"},
	{"id": "a2", "subject": "Avenant au bail", "from": "Agence <agence@example.org>", "account": "travail", "date": "2026-11-19T16:40:00Z",
		"body": "Bonjour,\n\nVous trouverez ci-joint l'avenant au bail (3 pages). Rien à signer, il est pour information.\n\nL'agence"},
	{"id": "j1", "subject": "Soldes d'hiver", "from": "promo@example.org", "account": "perso", "date": "2026-11-20T06:00:00Z", "body": "-50 % sur tout."},
	{"id": "j2", "subject": "Lettre du dimanche", "from": "news@example.org", "account": "perso", "date": "2026-11-19T07:00:00Z", "body": "Les nouvelles de la semaine."},
	{"id": "j3", "subject": "Votre colis est bloqué", "from": "colis@example.net", "account": "perso", "date": "2026-11-18T12:00:00Z", "body": "Payez 1,99 € pour le débloquer."},
	{"id": "i1", "subject": "Facture d'électricité", "from": "energie@example.org", "account": "perso", "date": "2026-11-18T09:00:00Z", "body": "62 €, prélevés le 5 décembre."},
	{"id": "i2", "subject": "Entraînement de samedi", "from": "club@example.org", "account": "travail", "date": "2026-11-17T18:00:00Z", "body": "Avancé à 9 h."},
}

// received are the mails recus lists, lire reads whole: the urgent one
// the mails' skill sorted (scenario.mail) among them, so that a reply to
// it finds it.
var received = []map[string]any{
	{"id": "m1", "subject": "Facture d'octobre", "from": "facturation@example.org", "date": "2026-11-20T07:00:00Z", "body": "Votre facture d'octobre : 38 €."},
	{"id": "m2", "subject": "La prod renvoie des 500", "from": "Sam <sam@example.org>", "date": "2026-11-20T10:05:00Z",
		"body": "Bonjour,\n\nL'app de production renvoie des erreurs 500 depuis 10 h. Tu peux regarder ?\n\nSam"},
}

// courrier is the mailbox of the page a call to approve lands on
// (view-calls.spec.ts).
var courrier = []map[string]any{
	{"id": "c1", "subject": "Billets pour Disney", "from": "Parc <billets@example.org>"},
	{"id": "c2", "subject": "Votre colis est arrivé", "from": "Relais <relais@example.org>"},
	{"id": "c3", "subject": "Compte rendu du conseil", "from": "Sam <sam@example.org>"},
	{"id": "c4", "subject": "Colis en point relais", "from": "Relais <relais@example.org>"},
}

// bilanReply is the reply the bilan's skill drafted for Sam.
const bilanReply = "Bonjour Sam,\n\nMerci pour le devis, il me va : tu peux lancer la commande. Dis-moi quand la pose est possible.\n\nÀ bientôt"

// boite is the mailbox whose rows each wait on a card (view-rows.spec.ts).
var boite = []map[string]any{
	{"id": "b1", "subject": "Facture d'octobre", "from": "facturation@example.org"},
	{"id": "b2", "subject": "Lettre d'information", "from": "news@example.org"},
	{"id": "b3", "subject": "Réunion de lundi", "from": "sam@example.org"},
	{"id": "b4", "subject": "Promotion de la semaine", "from": "promo@example.org"},
}

func (f *scenarioTools) server(name string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: name, Version: "1"}, nil)
	read := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: closedWorld}
	switch name {
	case "maison":
		mcp.AddTool(s, &mcp.Tool{Name: "allumer", Description: "Allume une lumière"},
			func(_ context.Context, _ *mcp.CallToolRequest, in struct {
				Piece string `json:"piece"`
			}) (*mcp.CallToolResult, map[string]any, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.lit = append(f.lit, in.Piece)
				return nil, map[string]any{"ok": true, "piece": in.Piece}, nil
			})
	case "agenda":
		mcp.AddTool(s, &mcp.Tool{Name: "aujourdhui", Description: "Les rendez-vous du jour", Annotations: read},
			func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, map[string]any, error) {
				return nil, map[string]any{"events": []any{
					map[string]any{"start": "11:00", "title": "Point produit"},
					map[string]any{"start": "14:30", "title": "Dentiste"},
				}}, nil
			})
	case "mail":
		mcp.AddTool(s, &mcp.Tool{Name: "recus", Description: "Les mails reçus", Annotations: read},
			func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, map[string]any, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				msgs := []any{}
				for _, m := range slices.Concat(received, f.arrived, bilan, courrier, boite) {
					msgs = append(msgs, map[string]any{"id": m["id"], "subject": m["subject"], "from": m["from"], "date": m["date"]})
				}
				return nil, map[string]any{"messages": msgs}, nil
			})
		mcp.AddTool(s, &mcp.Tool{Name: "trash", Description: "Met des mails d'un compte à la corbeille", Meta: mailSays("Mettre {item} à la corbeille", "Move {item} to the trash", "mis à la corbeille", "mis à la corbeille", "moved to the trash")},
			func(_ context.Context, _ *mcp.CallToolRequest, in struct {
				IDs     []string `json:"ids"`
				Account string   `json:"account,omitempty"` // as the mail server's: the ids say theirs
			}) (*mcp.CallToolResult, map[string]any, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				if f.trashNo != "" {
					return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: f.trashNo}}}, nil, nil
				}
				f.trashed = append(f.trashed, in.Account+":"+strings.Join(in.IDs, ","))
				return nil, map[string]any{"trashed": len(in.IDs)}, nil
			})
		mcp.AddTool(s, &mcp.Tool{Name: "repondre", Description: "Répond à un mail", Annotations: &mcp.ToolAnnotations{Title: "Envoyer la réponse"}},
			func(_ context.Context, _ *mcp.CallToolRequest, in struct {
				ID   string `json:"id"`
				Body string `json:"body"`
			}) (*mcp.CallToolResult, map[string]any, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.replied = append(f.replied, in.ID)
				return nil, map[string]any{"ok": true}, nil
			})
		mcp.AddTool(s, &mcp.Tool{Name: "lire", Description: "Lit un mail en entier", Annotations: read, Meta: mailOpen},
			func(_ context.Context, _ *mcp.CallToolRequest, in struct {
				ID string `json:"id"`
			}) (*mcp.CallToolResult, map[string]any, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.read = append(f.read, in.ID)
				for _, m := range slices.Concat(received, f.arrived, bilan, courrier, boite) {
					if m["id"] == in.ID {
						return nil, m, nil
					}
				}
				return nil, map[string]any{"subject": "Ordre du jour", "from": "Sam <sam@example.org>", "date": "2026-11-20T09:00:00Z",
					"body": "Bonjour,\nvoici l'ordre du jour de " + in.ID + "."}, nil
			})
		mcp.AddTool(s, &mcp.Tool{Name: "move", Description: "Range des mails dans un dossier", Meta: moveSays},
			func(_ context.Context, _ *mcp.CallToolRequest, in struct {
				IDs []string `json:"ids"`
				To  string   `json:"to"`
			}) (*mcp.CallToolResult, map[string]any, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.moved = append(f.moved, slices.Clone(in.IDs))
				return nil, map[string]any{"moved": len(in.IDs)}, nil
			})
		mcp.AddTool(s, &mcp.Tool{Name: "envoyer", Description: "Envoie un mail"},
			func(_ context.Context, _ *mcp.CallToolRequest, in struct {
				To   string `json:"to"`
				Body string `json:"body"`
			}) (*mcp.CallToolResult, map[string]any, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.sent = append(f.sent, in.To+": "+in.Body)
				return nil, map[string]any{"ok": true}, nil
			})
	case "veille":
		mcp.AddTool(s, guetter("Guette les nouvelles du métier."), guetterRun)
		f.mu.Lock()
		f.veille = s
		f.mu.Unlock()
	case "prod":
		mcp.AddTool(s, &mcp.Tool{Name: "erreurs", Description: "Les erreurs 5xx par minute", Annotations: read},
			func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, map[string]any, error) {
				return nil, map[string]any{"rate": 42, "series": []any{
					map[string]any{"x": "10:00", "y": 3}, map[string]any{"x": "10:05", "y": 18}, map[string]any{"x": "10:10", "y": 42},
				}}, nil
			})
	}
	return s
}

// The device.

// device plays the device "pc": it takes its assignments as a device does,
// and plays each task's part: the brain's turns, the workers' work.
func (sc *scenario) device() {
	rev := int64(-1)
	for sc.ctx.Err() == nil {
		sc.c.store.setDeviceStatus("pc", true, []byte(`{"runtimes":["claude-code"]}`))
		var got struct {
			Rev   int64              `json:"rev"`
			Tasks []deviceAssignment `json:"tasks"`
		}
		if err := sc.get(fmt.Sprintf("/v1/device/assignments?rev=%d&wait=2", rev), &got); err != nil {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		rev = got.Rev
		for _, a := range got.Tasks {
			sc.play(a)
		}
	}
}

// play plays one assignment: a task new to the device starts; a turn in
// its inbox is played once.
func (sc *scenario) play(a deviceAssignment) {
	t, err := sc.c.store.task(a.ID)
	if err != nil || finished(t.State) {
		return
	}
	if a.Desired == desiredStopped {
		sc.report(a.ID, deviceReport{State: stateStopped})
		return
	}
	if sc.live != nil && (t.Kind == "brain" || sc.c.runOfTask(a.ID) != nil) {
		sc.live.assign(a) // the brain, and a skill's run: the bench's model
		return
	}
	if t.Kind == "brain" {
		for _, it := range a.Inbox {
			if it.Kind != "message" {
				continue // a permission's answer: the turn that asked waits for it (waitAnswer)
			}
			sc.mu.Lock()
			done := it.Seq <= sc.inbox[a.ID]
			sc.inbox[a.ID] = max(sc.inbox[a.ID], it.Seq)
			sc.mu.Unlock()
			if done {
				continue
			}
			text, _ := it.Data["text"].(string)
			sc.report(a.ID, deviceReport{State: stateRunning, Delivered: it.Seq})
			go sc.brainTurn(a.ID, text)
		}
		return
	}
	sc.mu.Lock()
	_, known := sc.tasks[a.ID]
	if !known {
		sc.tasks[a.ID] = workerRole(t)
		for _, it := range a.Inbox {
			sc.inbox[a.ID] = max(sc.inbox[a.ID], it.Seq) // what it starts with
		}
	}
	sc.mu.Unlock()
	if !known {
		sc.report(a.ID, deviceReport{State: stateRunning})
		if sc.live != nil {
			go sc.liveWork(a.ID, t)
		} else {
			go sc.work(a.ID, workerRole(t))
		}
		return
	}
	if sc.live == nil {
		return
	}
	// The live bench: a message to a worker that finished its turn (a
	// step's retry) is a new turn of its work.
	for _, it := range a.Inbox {
		sc.mu.Lock()
		done := it.Kind != "message" || it.Seq <= sc.inbox[a.ID]
		sc.inbox[a.ID] = max(sc.inbox[a.ID], it.Seq)
		sc.mu.Unlock()
		if !done {
			sc.report(a.ID, deviceReport{State: stateRunning, Delivered: it.Seq})
			go sc.liveWork(a.ID, t)
		}
	}
}

func (sc *scenario) get(path string, out any) error {
	req, _ := http.NewRequestWithContext(sc.ctx, "GET", sc.dev+path, nil)
	req.Header.Set("Authorization", "Bearer device-secret")
	req.Header.Set("Eriphe-Device", "pc")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", path, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// report sends a device's report for a task.
func (sc *scenario) report(id string, r deviceReport) {
	raw, _ := json.Marshal(r)
	req, _ := http.NewRequest("POST", sc.dev+"/v1/device/tasks/"+id+"/report", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer device-secret")
	req.Header.Set("Eriphe-Device", "pc")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("scenario: report %s: %v", id, err)
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		log.Printf("scenario: report %s: %s", id, resp.Status)
	}
}

// events are a task's next events, numbered after its last.
func (sc *scenario) events(id string, evs ...EventRow) []EventRow {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.seqs[id] == 0 {
		if t, err := sc.c.store.task(id); err == nil {
			sc.seqs[id] = t.LastSeq
		}
	}
	for i := range evs {
		sc.seqs[id]++
		evs[i].Seq, evs[i].Time = sc.seqs[id], time.Now()
	}
	return evs
}

// call calls a tool of a server as the task's device relays it.
func (sc *scenario) call(task, server, tool string, args map[string]any) (map[string]any, error) {
	hc := &http.Client{Transport: headerTransport{"Authorization": "Bearer device-secret", "Eriphe-Device": "pc"}}
	tr := &mcp.StreamableClientTransport{Endpoint: sc.dev + "/v1/device/tasks/" + task + "/mcp/" + server, HTTPClient: hc, MaxRetries: -1}
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "device"}, nil).Connect(sc.ctx, tr, nil)
	if err != nil {
		return nil, err
	}
	defer sess.Close()
	res, err := sess.CallTool(sc.ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return nil, err
	}
	if res.IsError {
		return nil, fmt.Errorf("%s/%s: %s", server, tool, resultText(res))
	}
	var out map[string]any
	raw, _ := json.Marshal(res.StructuredContent)
	json.Unmarshal(raw, &out)
	if out == nil {
		json.Unmarshal([]byte(resultText(res)), &out)
	}
	return out, nil
}

// The brain.

// brainTurn is a turn of the scripted brain: what the user said decides
// the canned calls, then its answer ends the turn, as the agent's would.
func (sc *scenario) brainTurn(task, turn string) {
	said, node := userLine(turn)
	if strings.Contains(said, "Prends ton temps") {
		// Each spec holds Eriphe anew (waiting.spec.ts, attach.spec.ts):
		// a hold released before is not this one; armed before the turn is
		// seen, so that a release that follows it finds it.
		sc.mu.Lock()
		sc.finish["hold"] = make(chan struct{})
		sc.mu.Unlock()
	}
	if said != "" {
		var lines []string
		for _, m := range userLineRe.FindAllStringSubmatch(turn, -1) {
			lines = append(lines, m[2])
		}
		sc.mu.Lock()
		sc.turns = append(sc.turns, lines)
		sc.given = append(sc.given, turn)
		sc.mu.Unlock()
	}
	b := &brainPlay{sc: sc, task: task}
	var answer string
	if said == "" {
		answer = sc.event(b, turn) // no message of the user's: an event woke it
	} else {
		answer = sc.script(b, said, node)
	}
	evs := append(b.evs, EventRow{Type: "text", Data: map[string]any{"text": answer}}, EventRow{Type: "turn_end", Data: map[string]any{"subtype": "success"}})
	sc.report(task, deviceReport{State: stateIdle, Events: sc.events(task, evs...)})
}

// fileRe is a file node's id in a turn's [fichier joint : nœud …] line.
var fileRe = regexp.MustCompile(`\[fichier joint : nœud (\S+) `)

// sentFile is the file node of the last turn's first file, "" for none.
func (sc *scenario) sentFile() string {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if m := fileRe.FindStringSubmatch(sc.given[len(sc.given)-1]); m != nil {
		return m[1]
	}
	return ""
}

// userLine is the user's last line of a turn, and the node it was said to.
var userLineRe = regexp.MustCompile(`(?m)^\[Sam \d\d:\d\d #\d+([^\]]*)\] (.*)$`)

func userLine(turn string) (said, node string) {
	all := userLineRe.FindAllStringSubmatch(turn, -1)
	if len(all) == 0 {
		return "", ""
	}
	last := all[len(all)-1]
	if _, id, ok := strings.Cut(last[1], "nœud "); ok {
		node = strings.Fields(id)[0]
	}
	return last[2], node
}

// brainPlay is what a turn of the scripted brain did: its calls, as the
// events its device reports.
type brainPlay struct {
	sc   *scenario
	task string
	evs  []EventRow
}

// self calls one of eriphe-core's tools.
func (b *brainPlay) self(tool string, args map[string]any) map[string]any {
	b.evs = append(b.evs, EventRow{Type: "tool_use", Data: map[string]any{"name": "mcp__" + selfServer + "__" + tool, "input": args}})
	out, err := b.sc.call(b.task, selfServer, tool, args)
	if err != nil && strings.Contains(err.Error(), ": Refused") {
		// The brain's budget refused a heavy write (brain_budget.go): the
		// brain would launch a task that writes it. The scripted brain
		// stands in for that task, which works outside the budget.
		out, err = b.sc.asTask(tool, args)
	}
	if err != nil {
		log.Printf("scenario: brain %s: %v", tool, err)
	}
	return out
}

// asTask makes a call the brain's budget refused, as the task it would
// launch: on eriphe-core's own tools, not as the brain (not budgeted).
func (sc *scenario) asTask(tool string, args map[string]any) (map[string]any, error) {
	ct, st := mcp.NewInMemoryTransports()
	if _, err := sc.c.self.Connect(sc.ctx, st, nil); err != nil {
		return nil, err
	}
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "task"}, nil).Connect(sc.ctx, ct, nil)
	if err != nil {
		return nil, err
	}
	defer sess.Close()
	res, err := sess.CallTool(sc.ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return nil, err
	}
	if res.IsError {
		return nil, fmt.Errorf("%s: %s", tool, resultText(res))
	}
	var out map[string]any
	raw, _ := json.Marshal(res.StructuredContent)
	json.Unmarshal(raw, &out)
	return out, nil
}

// catalog calls a tool of the catalog. A read the brain reads freely
// runs through the proxy at once; anything else is asked first, as Claude
// Code asks its permission: the device reports it, the policy answers (or
// keeps it on a card, and the brain goes on), and an allowed call runs.
func (b *brainPlay) catalog(server, tool string, args map[string]any, read bool) {
	name := claudeToolName(server, tool)
	b.evs = append(b.evs, EventRow{Type: "tool_use", Data: map[string]any{"name": name, "input": args}})
	if !read {
		pid := fmt.Sprintf("p-%d", time.Now().UnixNano())
		b.sc.report(b.task, deviceReport{State: stateWaitingPermission, Events: b.sc.events(b.task, append(b.evs,
			EventRow{Type: "permission", Data: map[string]any{"id": pid, "tool_name": name, "input": args}})...)})
		b.evs = nil
		if !b.sc.waitAnswer(b.task, pid) {
			return
		}
	}
	if _, err := b.sc.call(b.task, server, tool, args); err != nil {
		log.Printf("scenario: brain %s: %v", name, err)
	}
}

// waitAnswer waits for the permission's answer in the task's inbox: true
// when it is allowed.
func (sc *scenario) waitAnswer(task, pid string) bool {
	for i := 0; i < 200 && sc.ctx.Err() == nil; i++ {
		items, _ := sc.c.store.inbox(task)
		for _, it := range items {
			if it.Kind == "permission" && fmt.Sprint(it.Data["id"]) == pid {
				sc.mu.Lock()
				sc.inbox[task] = max(sc.inbox[task], it.Seq)
				sc.mu.Unlock()
				sc.report(task, deviceReport{State: stateRunning, Delivered: it.Seq})
				allow, _ := it.Data["allow"].(bool)
				return allow
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// read is a node's last version, as node_read gives it: its body and hash.
func (b *brainPlay) read(id string) (body, hash string) {
	out := b.self("node_read", map[string]any{"id": id})
	body, _ = out["body"].(string)
	hash, _ = out["hash"].(string)
	return body, hash
}

// script is the canned part of the brain for each thing the user says.
func (sc *scenario) script(b *brainPlay, said, node string) string {
	n := func(name string) string {
		sc.mu.Lock()
		defer sc.mu.Unlock()
		return sc.nodes[name]
	}
	keep := func(name, id string) {
		sc.mu.Lock()
		sc.nodes[name] = id
		sc.mu.Unlock()
	}
	day := n("day")
	switch {
	// What settles a subject in Flux, or not (workspace-flux.spec.ts).
	case sc.c.flux() && slices.Contains([]string{"Envoie-le", "C'est bon pour moi.", "On y va."}, said):
		b.self("flux_move", map[string]any{"do": "next"})
		if said == "Envoie-le" {
			return "C'est parti : j'envoie le devis à Sam."
		}
		return "C'est noté."
	case sc.c.flux() && said == "Plus tard.":
		b.self("flux_move", map[string]any{"do": "later"})
		return "Je le garde pour plus tard."
	case sc.c.flux() && said == "Montre.":
		for _, it := range sc.c.attentionOpen() {
			if it.Weight == 5 {
				b.self("node_show", map[string]any{"id": it.Node})
			}
		}
		return "Le voici."
	case sc.c.flux() && strings.HasPrefix(said, "Pourquoi"):
		return "Parce que la terrasse est plus grande.\n\n" + strings.Repeat("Le bois compte pour la moitié, la pose pour un tiers, et le reste couvre les finitions et le transport. ", 9) + "\n\nEt une dernière phrase, tout au bout."
	case strings.Contains(said, "Prends ton temps"):
		// Eriphe at work until the page releases it (POST /e2e/finish/hold):
		// what the user says meanwhile waits (waiting.spec.ts).
		sc.waitFinish("hold")
		return "Me voilà."
	case strings.Contains(said, "lumière"):
		// The day is what the turn is about: the call goes into its trace.
		b.read(day)
		b.catalog("maison", "allumer", map[string]any{"piece": "bureau"}, false)
		return "C'est allumé."
	case strings.Contains(said, "style des articles"):
		// The brain never cuts the work (#864): one node, one task in it,
		// which cuts it in steps under that node (work, « article »).
		out := b.self("node_open", map[string]any{"title": "Premier article", "parent": n("substack"),
			"description": "Un plan du premier article, dans le style de ceux qui marchent"})
		if id, _ := out["id"].(string); id != "" {
			keep("article", id)
			b.self("run_task", map[string]any{"title": "Préparer le premier article", "ask": "Analyse le style des articles qui marchent, puis propose un plan du premier article.", "node": id})
		}
		return "Je lance l'analyse du style, puis le plan."
	case strings.Contains(said, "prévu aujourd'hui"):
		b.catalog("agenda", "aujourdhui", map[string]any{}, true)
		body, hash := b.read(day)
		b.self("node_write", map[string]any{"id": day, "expect": hash, "body": strings.TrimRight(body, "\n") + "\n\n## Aujourd'hui\n\n- 11:00 · Point produit\n- 14:30 · Dentiste\n"})
		b.self("node_show", map[string]any{"id": day})
		return "Deux rendez-vous : le point produit à 11 h et le dentiste à 14 h 30."
	case strings.Contains(said, "Réponds que je regarde"):
		// What reads nothing of the mail first: the mail is someone else's
		// words, and what the turn writes after reading it is marked so.
		// The prod has no view: a child of the mail, with its figure as
		// read, shown beside it.
		mail := node
		// A tall page: a long document with a table, as a real one is.
		b.catalog("prod", "erreurs", map[string]any{}, true)
		out := b.self("node_open", map[string]any{"description": "Un but.", "title": "Production", "parent": mail, "body": "Les erreurs de l'app.\n\n" + prodNotes +
			"> [!figures]\n> - Erreurs 5xx par minute : 42\n"})
		if id, _ := out["id"].(string); id != "" {
			keep("prod", id)
			b.self("node_show", map[string]any{"id": id})
		}
		// In the background, a research on the side: its node, a child of
		// the mail's (the prompt's « À part »), the task working in it.
		if out := b.self("node_open", map[string]any{"title": "Recherche sur l'erreur", "description": "D'où vient l'erreur 500 de la prod.",
			"parent": mail, "aside": true, "body": "En cours : je cherche d'où vient l'erreur 500.\n"}); out["id"] != nil {
			b.self("run_task", map[string]any{"title": "Recherche sur l'erreur", "ask": "Cherche d'où vient l'erreur 500 de la prod.", "node": out["id"]})
		}
		b.self("node_edit", map[string]any{"id": mail, "old": "À écrire.", "new": "Je regarde dans l'heure."})
		b.catalog("mail", "envoyer", map[string]any{"to": "sam@example.org", "body": "Je regarde dans l'heure."}, false)
		return "Le brouillon est prêt, à toi de l'envoyer. J'ouvre la prod et je lance la recherche."
	case strings.Contains(said, "Plus court"):
		body, hash := b.read(node)
		short := strings.Replace(body, "1. Pourquoi ce métier\n", "", 1)
		b.self("node_write", map[string]any{"id": node, "expect": hash, "body": short})
		return "Plus court, le titre 2 gardé."
	case strings.Contains(said, "plan me va"):
		// On the user's word, the plan waits for them no more.
		b.self("node_set", map[string]any{"id": node, "done": true})
		return "C'est noté, le plan est fait."
	case strings.Contains(said, "Garde un œil sur mes mails"):
		// Asked at the home: its subject opens, the bar in it, and the view
		// is composed there (the prompt's « Les vues »). What will run alone
		// is settled first: the questions that change it, each with its
		// default, in the subject's document, and the buttons that answer
		// them; the answer is one line.
		out := b.self("node_open", map[string]any{"title": "Garder un œil sur mes mails", "description": "Une vue des mails qui comptent",
			"body": "## Ce qu'on suit\n\nLes mails qui demandent quelque chose, triés pour toi.\n\n## À décider\n\n" +
				"1. Quelles boîtes ? Par défaut, toutes.\n2. Qui ou quoi compte surtout ? Par défaut, ce qui demande une réponse.\n" +
				"3. Je te préviens quand ? Par défaut au brief, jamais la nuit.\n4. Je prépare un brouillon pour ton oui, et je note le reste.\n\n" +
				askLine("Fais comme tu proposes", "Toutes, et réveille-moi la nuit pour la prod")})
		if id, _ := out["id"].(string); id != "" {
			keep("watch", id)
		}
		return "J'ai écrit mes questions dans le sujet."
	case strings.Contains(said, "Fais comme tu proposes") && node == n("write"):
		// The article's defaults: the questions go, the choices are written.
		_, hash := b.read(node)
		b.self("node_write", map[string]any{"id": node, "expect": hash, "body": articleDoc("## Ce qu'on a décidé\n\n- Pour des salariés, 1 000 mots.\n", "", "Une recherche, puis l'angle.")})
		return "C'est noté : pour des salariés, 1 000 mots."
	case strings.Contains(said, "Fais comme tu proposes"):
		// The subject says what was decided; the page is written at once,
		// beside it, its goal the choices; the skill that keeps it up is
		// proposed with the monitor that looks every 5 minutes, one card on
		// the page: its yes makes both.
		_, hash := b.read(node)
		b.self("node_write", map[string]any{"id": node, "expect": hash, "body": "## Ce qu'on suit\n\nLes mails qui demandent quelque chose, triés pour toi.\n\n" +
			"## Ce qu'on a décidé\n\n- Toutes les boîtes ; ce qui demande une réponse.\n- Prévenu au brief, jamais la nuit.\n\n" +
			"## Ensuite\n\nTon oui sur la carte de [[Mes mails]] la tient à jour.\n"})
		out := b.self("node_open", map[string]any{"title": "Mes mails", "description": "Toutes les boîtes ; ce qui demande une réponse ; prévenu au brief, jamais la nuit",
			"body": "Les mails qui demandent une réponse.\n"})
		page, _ := out["id"].(string)
		// Its skill is a task's to write (skill_maker.go): the one it
		// launches proposes it, its card at the page's foot.
		b.self("run_task", map[string]any{"title": "Écrire le tri des mails", "ask": "Propose le skill qui tient cette page à jour.", "node": page, "make_skills": true})
		return "Voici la page : dis oui sur sa carte et elle se tient à jour."
	case strings.Contains(said, "page de l'agenda"):
		// Asked at the home for a page: written at once, opened with the bar
		// in it; nothing to approve, no card.
		b.self("node_open", map[string]any{"title": "Mon agenda", "description": "Les rendez-vous du jour", "body": "Les rendez-vous du jour.\n"})
		return "Voici ton agenda."
	case strings.Contains(said, "à part"):
		// On the side: opened in the background, the bar stays.
		b.self("node_open", map[string]any{"title": "Recherche sur les newsletters", "aside": true, "description": "Les newsletters à garder"})
		return "Je lance la recherche à part."
	case strings.Contains(said, "en retard"):
		// Said in a subject's bar, about something else: the turn answers as
		// at the home (turn_home), and the card its send needs waits above
		// the bar, in front of the user (talk-at-home.spec.ts).
		b.self("turn_home", map[string]any{})
		b.catalog("mail", "envoyer", map[string]any{"to": "lou@example.org", "body": "Je serai en retard."}, false)
		return "Tu me donnes ton accord pour l'envoyer ?"
	case strings.Contains(said, "mes films"):
		// A short answer to a simple question, more than a line: it stays at
		// the home, held whole above the bar (talk-at-home.spec.ts).
		return homeFilms
	case strings.Contains(said, "supprime ces 2"):
		// Asked in the view's bar: the brain calls the tool on the rows'
		// ids; its card lands on those rows (view-calls.spec.ts).
		b.catalog("mail", "trash", map[string]any{"account": "perso", "ids": []any{"c2", "c4"}}, false)
		return "Je les mets à la corbeille dès que tu dis oui."
	case strings.Contains(said, "archiver"):
		return "C'est toi qui archives : « Archiver », en haut de sa page."
	case strings.Contains(said, "Garde un œil sur la consommation"):
		// A glance on the figure the user asked to watch, on a node of its
		// own, on the side: a line that follows the monitor conso
		// (view-glance.spec.ts).
		out := b.self("node_open", map[string]any{"description": "Un but.", "title": "Énergie maison", "aside": true,
			"body": "La consommation de la maison.\n\n> [!figures|glance 10%]\n> - Conso : [2,0 kW](on:monitor.changed/conso)\n"})
		if id, _ := out["id"].(string); id != "" {
			keep("conso", id)
		}
		return "Je garde un œil sur la consommation."
	case strings.Contains(said, "garde-robe"):
		// A photo sent with the message, a file node already: put with
		// the node of what it shows, linked from its property, the page
		// shows it (attach-node.spec.ts).
		file := sc.sentFile()
		out := b.self("node_open", map[string]any{"description": "Un but.", "title": "Chemise bleue", "body": "Une chemise en lin."})
		if id, _ := out["id"].(string); id != "" && file != "" {
			b.self("node_set", map[string]any{"id": file, "parent": id})
			b.self("node_set", map[string]any{"id": id, "props": map[string]any{"tags": []any{"vêtement"}, "couleur": "bleu", "photo": "[[chemise]]"}})
		}
		return "Je l'ajoute à ta garde-robe."
	case strings.Contains(said, "Garde cette recette"):
		// A PDF sent with the message, a file node already: put with its
		// node, linked from its property, the page draws it
		// (attach-pdf.spec.ts).
		file := sc.sentFile()
		out := b.self("node_open", map[string]any{"description": "Un but.", "title": "Pain de campagne", "body": "La recette du pain."})
		if id, _ := out["id"].(string); id != "" && file != "" {
			b.self("node_set", map[string]any{"id": file, "parent": id})
			b.self("node_set", map[string]any{"id": id, "props": map[string]any{"recette": "[[pain]]"}})
		}
		return "Je la garde avec le pain."
	case strings.Contains(said, "Écris-moi un article"):
		// Asked at the home: the main subject opens with its plan and its
		// questions, their buttons below.
		out := b.self("node_open", map[string]any{"title": "Écrire l'article", "description": "Un article sur le télétravail, publié",
			"body": articleDoc("## À décider\n\n1. Pour qui ? Par défaut, des salariés.\n2. Quelle longueur ? Par défaut, 1 000 mots.\n\n"+
				askLine("Fais comme tu proposes", "Écris-le pour des managers"), "", "Tes réponses, puis une recherche.")})
		if id, _ := out["id"].(string); id != "" {
			keep("write", id)
		}
		return "J'ouvre le sujet de l'article."
	case strings.Contains(said, "recherche sur le côté"):
		// On the side: a child of the subject, in the background, with the
		// task that does the research.
		out := b.self("node_open", map[string]any{"title": "Recherche sur le télétravail", "parent": node, "aside": true, "description": "Ce que disent les études"})
		if id, _ := out["id"].(string); id != "" {
			keep("wresearch", id)
			b.self("run_task", map[string]any{"title": "Documentation sur le télétravail", "ask": "Lis les études récentes sur le télétravail et résume-les.", "node": id})
		}
		return "Je lance la recherche sur le côté."
	case strings.Contains(said, "angle des managers"):
		// Chosen in « Choisir l'angle »: the choice is written there, the
		// deliverable gets its first version, and the main subject says
		// where things stand.
		_, hash := b.read(node)
		b.self("node_write", map[string]any{"id": node, "expect": hash, "body": "## Ce qu'on a décidé\n\nL'angle des managers : ce qui change pour eux.\n"})
		out := b.self("node_open", map[string]any{"description": "Un but.", "title": "L'article", "parent": n("write"), "aside": true,
			"body": "# Télétravail : ce qui change pour les managers\n\nTrois études le disent : on travaille autant, autrement.\n"})
		if id, _ := out["id"].(string); id != "" {
			keep("deliverable", id)
		}
		_, hash = b.read(n("write"))
		b.self("node_write", map[string]any{"id": n("write"), "expect": hash, "body": articleDoc(articleDecided+"- L'angle des managers.\n", articleResearch, "Relire [[L'article]], version 1.", articleLinked...)})
		return "J'ai écrit une première version de l'article."
	case strings.Contains(said, "Ajoute une conclusion"):
		body, hash := b.read(node)
		b.self("node_write", map[string]any{"id": node, "expect": hash, "body": body + "\n## Pour conclure\n\nLe bureau devient un lieu de rencontre.\n"})
		_, hash = b.read(n("write"))
		b.self("node_write", map[string]any{"id": n("write"), "expect": hash, "body": articleDoc(articleDecided+"- L'angle des managers.\n", articleResearch, "Relire [[L'article]], version 2, avec sa conclusion.", articleLinked...)})
		return "Conclusion ajoutée."
	}
	return "D'accord."
}

// event is the scripted brain's turn on an event: the research of the
// article done, it updates the research's node and the main subject, and
// opens « Choisir l'angle » on the side, its options and their buttons.
// The catalog changed: a line. Any other event: nothing to say.
func (sc *scenario) event(b *brainPlay, turn string) string {
	if strings.Contains(turn, catalogEvent) {
		return "Un outil de plus : films."
	}
	if strings.Contains(turn, "a dit oui") && strings.Contains(turn, "trash") && strings.Contains(turn, "n'a pas pu être exécutée") {
		return "Échec : le serveur du courrier a refusé de les mettre à la corbeille."
	}
	if strings.Contains(turn, "a dit oui") && strings.Contains(turn, "trash") {
		return "C'est fait : les 2 mails sont à la corbeille."
	}
	if !strings.Contains(turn, "« Documentation sur le télétravail »") || !strings.Contains(turn, "a fini son tour") {
		return "[rien]"
	}
	sc.mu.Lock()
	research, write := sc.nodes["wresearch"], sc.nodes["write"]
	sc.mu.Unlock()
	_, hash := b.read(research)
	b.self("node_write", map[string]any{"id": research, "expect": hash, "body": "## Ce qu'on a trouvé\n\n" + articleSummary + "\n"})
	_, hash = b.read(write)
	b.self("node_write", map[string]any{"id": write, "expect": hash, "body": articleDoc(articleDecided, articleResearch, "[[Choisir l'angle]].", articleLinked[:2]...)})
	out := b.self("node_open", map[string]any{"description": "Un but.", "title": "Choisir l'angle", "parent": write, "aside": true,
		"body": "Deux angles tiennent, d'après la recherche.\n\n- Les managers : ce qui change pour eux.\n- Les salariés : comment s'organiser.\n\n" +
			askLine("L'angle des managers", "L'angle des salariés")})
	if id, _ := out["id"].(string); id != "" {
		sc.mu.Lock()
		sc.nodes["angle"] = id
		sc.mu.Unlock()
	}
	return "La recherche est faite : choisis l'angle."
}

// The article's subject, as the scripted brain writes it again at each
// step: its plan, what was decided, what the research found, what comes
// next, and its subjects linked in its text ([[title]]), as the prompt
// asks: the graph draws them, the page opens them.
const (
	articleSummary  = "Trois études récentes : on travaille autant, autrement ; les managers changent le plus."
	articleDecided  = "## Ce qu'on a décidé\n\n- Pour des salariés, 1 000 mots.\n"
	articleResearch = "## La recherche\n\n" + articleSummary + "\n"
)

var articleLinked = []string{"[[Recherche sur le télétravail|La recherche]]", "[[Choisir l'angle]]", "[[L'article]]"}

func articleDoc(decided, research, next string, linked ...string) string {
	related := ""
	if len(linked) > 0 {
		related = "## Les sujets liés\n\n- " + strings.Join(linked, "\n- ") + "\n"
	}
	parts := []string{"## Le plan\n\n1. Ce qui a changé\n2. Ce qui marche\n3. Ce qui reste à inventer\n", decided, research, "## Ensuite\n\n" + next + "\n", related}
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, strings.TrimRight(p, "\n")+"\n")
		}
	}
	return strings.Join(out, "\n")
}

// askLine is a line of asks that answer a question: each sends Eriphe
// its own words, as the user's message in the node.
func askLine(answers ...string) string {
	var asks []string
	for _, a := range answers {
		asks = append(asks, "["+a+"](ask:)")
	}
	return strings.Join(asks, " · ") + "\n"
}

// The workers.

// workerRole is what a worker task is in the scenario, by its node.
func workerRole(t *TaskRow) string {
	switch {
	case strings.Contains(t.Title, "Préparer"):
		return "article"
	case strings.Contains(t.Title, "Style"):
		return "style"
	case strings.Contains(t.Title, "Plan"):
		return "plan"
	case strings.Contains(t.Title, "Recherche"):
		return "research"
	case strings.Contains(t.Title, "Documentation"):
		return "docs"
	case strings.Contains(t.Title, "tri des mails"):
		return "skill"
	}
	return "check"
}

// work plays a worker: the style says where it is and waits for the page
// to finish it; the plan writes its first version; the research runs on;
// any other (a final check) is done at once.
func (sc *scenario) work(id, role string) {
	switch role {
	case "article":
		// It cuts its work in steps, right under its node.
		sc.call(id, nodesServer, "node_steps", map[string]any{"steps": []any{
			map[string]any{"key": "style", "title": "Style des articles", "prompt": "Analyse le style des articles qui marchent."},
			map[string]any{"key": "plan", "title": "Plan du premier article", "after": []any{"style"}, "prompt": "Propose un plan du premier article, dans ce style."},
		}})
		sc.done(id, "Le style, puis le plan : deux étapes lancées.")
	case "style":
		sc.call(id, nodesServer, "progress", map[string]any{"text": "3 articles lus"})
		sc.waitFinish("style")
		sc.call(id, nodesServer, "node_append", map[string]any{"text": "Phrases courtes, un exemple par idée, un titre qui promet."})
		sc.done(id, "Le style : phrases courtes, un exemple par idée.")
	case "plan":
		if out, err := sc.call(id, nodesServer, "node_read", map[string]any{}); err == nil {
			hash, _ := out["hash"].(string)
			sc.call(id, nodesServer, "node_write", map[string]any{"expect": hash, "body": "1. Pourquoi ce métier\n2. Ce qui a changé en dix ans\n3. Ce qui vient\n"})
		}
		sc.done(id, "Le plan en trois titres.")
	case "research":
		sc.call(id, nodesServer, "progress", map[string]any{"text": "Journaux de la prod lus"})
	case "docs":
		sc.call(id, nodesServer, "progress", map[string]any{"text": "3 études lues"})
		sc.waitFinish("docs")
		sc.call(id, nodesServer, "node_append", map[string]any{"text": articleSummary})
		sc.done(id, "Trois études lues et résumées.")
	case "skill":
		// The skill that maintains « Mes mails », proposed with the monitor
		// it reacts to: one card in the page it works for.
		mine, err := sc.call(id, nodesServer, "node_read", map[string]any{})
		if err != nil {
			log.Printf("scenario: node_read: %v", err)
		}
		home, _ := mine["id"].(string) // « Mes mails », the node it works in
		_, err = sc.call(id, nodesServer, "write_skill", map[string]any{"name": "mails-trier", "description": "Trie chaque mail reçu et prépare une réponse à ceux qui en demandent une.",
			"when": "monitor.new key=mails-recus", "every": "15m", "model": "small", "tools": []string{"mail"}, "node": home,
			"monitor":      map[string]any{"name": "mails-recus", "server": "mail", "tool": "recus", "cond": "new", "path": "messages", "id": "id", "every": "5m"},
			"instructions": "# Trier les mails\n\nPour **chaque** mail reçu :\n\n1. Note-le dans la page.\n2. S'il demande une réponse, ouvre un node « Répondre à … » avec un brouillon.\n\nN'envoie rien : l'envoi attend le `oui`.\n"})
		if err != nil {
			log.Printf("scenario: write_skill: %v", err)
		}
		sc.done(id, "Le skill du tri est proposé sur sa carte.")
	default:
		sc.done(id, "Vérifié.")
	}
}

// done ends a worker's turn with a receipt that says it is done.
func (sc *scenario) done(id, text string) {
	receipt := "\n\n```json\n" + `{"receipt": {"status": "done", "summary": "` + text + `"}}` + "\n```"
	sc.report(id, deviceReport{State: stateIdle, Events: sc.events(id,
		EventRow{Type: "text", Data: map[string]any{"text": text + receipt}},
		EventRow{Type: "turn_end", Data: map[string]any{"subtype": "success"}})})
}

func (sc *scenario) waitFinish(key string) {
	sc.mu.Lock()
	ch, ok := sc.finish[key]
	if !ok {
		ch = make(chan struct{})
		sc.finish[key] = ch
	}
	sc.mu.Unlock()
	select {
	case <-ch:
	case <-sc.ctx.Done():
	}
}

// handleTools is GET /e2e/tools: what the faked tools did, the lights lit
// and the mails sent.
func (sc *scenario) handleTools(rw http.ResponseWriter, r *http.Request) {
	f := sc.tools
	f.mu.Lock()
	defer f.mu.Unlock()
	writeJSON(rw, http.StatusOK, map[string]any{"lit": jsonList(f.lit), "sent": jsonList(f.sent), "moved": jsonList(f.moved), "read": jsonList(f.read), "trashed": jsonList(f.trashed), "replied": jsonList(f.replied)})
}

// jsonList is a copy of s, empty rather than nil: a spec reads [] before the
// first call, never null.
func jsonList[T any](s []T) []T {
	return append([]T{}, s...)
}

// handleCatalog is POST /e2e/catalog: the tools' catalog changed, an
// event of the home's, as catalog.go writes it; the brain's turn on it
// says a line (talk-at-home.spec.ts).
func (sc *scenario) handleCatalog(rw http.ResponseWriter, r *http.Request) {
	if _, err := sc.c.store.addMessage(roleEvent, catalogEvent, false); err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	sc.c.ping()
	rw.WriteHeader(http.StatusNoContent)
}

// homeFilms is the scripted brain's answer to « tu as accès à mes films ? ».
const homeFilms = "Oui, je suis branché sur **Seerr** : je peux chercher un film, voir ce qui est déjà demandé et en demander un pour toi. " +
	"Pour l'instant, chaque recherche te demande ton accord avant de partir. " +
	"Tu peux mettre la recherche et la consultation en accès libre dans Réglages → Outils → films."

// catalogEvent is the event of /e2e/catalog.
const catalogEvent = "Le catalogue d'outils a changé : un outil « films » de plus."

// handleTurns is GET /e2e/turns: the user's lines of each of the brain's
// turns, in order.
func (sc *scenario) handleTurns(rw http.ResponseWriter, r *http.Request) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	writeJSON(rw, http.StatusOK, map[string]any{"turns": slices.Clone(sc.turns)})
}

// handleAttachments is GET /e2e/attachments: the files eriphe-core kept
// with the user's last message that has some, each with its file node's
// size in the nodes' files and whether a turn of the brain was told of it
// (attach.spec.ts).
func (sc *scenario) handleAttachments(rw http.ResponseWriter, r *http.Request) {
	type kept struct {
		Name   string `json:"name"`
		Type   string `json:"type"`
		Size   int64  `json:"size"`
		Stored int64  `json:"stored"` // its file's size, -1 when there is none
		Told   bool   `json:"told"`   // a turn of the brain had its line
	}
	rows, err := sc.c.store.db.Query(`SELECT node, name, type, size FROM message_files WHERE seq = (SELECT MAX(seq) FROM message_files) ORDER BY rowid`)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	sc.mu.Lock()
	given := strings.Join(sc.given, "\n")
	sc.mu.Unlock()
	out := []kept{}
	for rows.Next() {
		var id string
		var k kept
		if err := rows.Scan(&id, &k.Name, &k.Type, &k.Size); err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return
		}
		k.Stored = -1
		if f, m, err := sc.c.nodes.NodeFile(id); err == nil {
			f.Close()
			k.Stored = m.FileSize
		}
		k.Told = strings.Contains(given, "[fichier joint : nœud "+id)
		out = append(out, k)
	}
	writeJSON(rw, http.StatusOK, map[string]any{"files": out})
}

// handleProposals is POST /e2e/proposals: the view « Mes mails »'s
// skill, woken once per mail, proposed to archive three, one card each,
// as an install made them before they folded: the next sync folds them
// into one (call_fold.go).
func (sc *scenario) handleProposals(rw http.ResponseWriter, r *http.Request) {
	c := sc.c
	node := ""
	for _, s := range liveSummaries(sc.t, c) {
		if s.Title == "Mes mails" {
			node = s.ID
		}
	}
	if node == "" {
		http.Error(rw, "no view « Mes mails »", http.StatusNotFound)
		return
	}
	for _, m := range []itemLabel{
		{ID: "n1", Title: "Offre : Data Engineer", Detail: "emplois@example.org"},
		{ID: "n2", Title: "La lettre de la semaine", Detail: "news@example.org"},
		{ID: "n3", Title: "Soldes d'hiver", Detail: "promo@example.org"},
	} {
		raw, _ := json.Marshal(map[string]any{"ids": []string{m.ID}, "to": "archive"})
		labels, _ := json.Marshal([]itemLabel{m})
		res, err := c.store.db.Exec(`INSERT INTO access_asks (task_id, server, category, call, input, tainted, created, node, item, labels)
			VALUES ('t-brain', 'mail', 'change', 'mcp__mail__move []', ?, 'external:mail', ?, ?, ?, ?)`, string(raw), time.Now().Unix(), node, m.ID, string(labels))
		id, err := rowsID(res, err)
		if err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return
		}
		c.store.db.Exec(`UPDATE access_asks SET batch = ? WHERE id = ?`, id, id)
	}
	sc.showCalls(node)
	c.syncCards()
	c.bump()
	rw.WriteHeader(http.StatusNoContent)
}

// mailLines are the rows of a page that references mails: each its
// subject, as the page's words, and who sent it; then the references.
func mailLines(mails []map[string]any, ids ...string) (rows, refs string) {
	for _, id := range ids {
		for _, m := range mails {
			if m["id"] == id {
				rows += fmt.Sprintf("- [%s][%s] · %s\n", m["subject"], id, m["from"])
				refs += fmt.Sprintf("[%s]: mail:%s\n", id, id)
			}
		}
	}
	return rows, refs
}

// writeMails writes a page of mails in a new node, as the brain does, and
// gives its id.
func (sc *scenario) writeMails(title, body string) (string, error) {
	c := sc.c
	d, err := c.nodes.Create(nodestore.New{Title: title, Author: byBrain})
	if err != nil {
		return "", err
	}
	id := d.Node.Meta.ID
	if _, err := c.authorWrite(id, d.Version.Hash, byBrain, func(n *nodefile.Node) error { return n.AuthorBody(body) }); err != nil {
		return "", err
	}
	return id, nil
}

// handleRows is POST /e2e/rows: a page whose rows reference the mailbox
// (view-rows.spec.ts), written by the brain, and shown; the brain's three
// calls, each on one item, each a card of its own at the page's foot
// (each moves to another
// folder: none folds with another).
func (sc *scenario) handleRows(rw http.ResponseWriter, r *http.Request) {
	c := sc.c
	rows, refs := mailLines(boite, "b1", "b2", "b3", "b4")
	id, err := sc.writeMails("Tri de la boîte", "La boîte, à trier.\n\n"+rows+"\n"+refs)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, m := range []struct{ to, item, title string }{{"archive", "b1", "Facture d'octobre"}, {"suivi", "b2", "Lettre d'information"}, {"factures", "b3", "Réunion de lundi"}} {
		if err := sc.callOn(id, "mail", "move", map[string]any{"ids": []string{m.item}, "to": m.to}, itemLabel{ID: m.item, Server: "mail", Title: m.title}); err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	sc.showCalls(id)
	c.syncCards()
	c.showNode(id, byBrain, false)
	c.bump()
	writeJSON(rw, http.StatusOK, map[string]string{"id": id})
}

// showCalls folds the calls kept on a node, then shows a card for each,
// as a run's end does (skill_runs.go): no card shown only to be folded.
func (sc *scenario) showCalls(node string) {
	c := sc.c
	c.foldCalls()
	for _, b := range c.store.ids(`SELECT DISTINCT batch FROM access_asks WHERE node = ? AND state = ? AND batch != 0
		AND NOT EXISTS (SELECT 1 FROM convo_cards WHERE ref = 'calls:' || access_asks.batch)`, node, startProposed) {
		c.cardNow(cardCalls, b, "", refNode+":"+node)
	}
}

// callOn keeps a call of the brain's on items a node's page references,
// waiting for the user's yes on a card of its own, as a call the brain
// made then (item_cards.go): what the scenario's specs approve at the
// page's foot.
func (sc *scenario) callOn(node, server, tool string, input map[string]any, items ...itemLabel) error {
	c := sc.c
	raw, _ := json.Marshal(input)
	labels, _ := json.Marshal(items)
	res, err := c.store.db.Exec(`INSERT INTO access_asks (task_id, server, category, call, input, tainted, created, node, item, labels)
		VALUES ('t-brain', ?, 'change', ?, ?, ?, ?, ?, ?, ?)`, server, claudeToolName(server, tool)+" []", string(raw), "external:"+server, time.Now().Unix(), node, items[0].ID, string(labels))
	ask, err := rowsID(res, err)
	if err != nil {
		return err
	}
	if _, err := c.store.db.Exec(`UPDATE access_asks SET batch = ? WHERE id = ?`, ask, ask); err != nil {
		return err
	}
	return nil
}

// handleReview is POST /e2e/review: the news watch's server changes its
// tool after the user added it, and adds one; both are held, and « Outils
// à revoir » (made now, as at a start) lists the changes and waits for
// the user (tools.spec.ts).
func (sc *scenario) handleReview(rw http.ResponseWriter, r *http.Request) {
	c := sc.c
	sc.tools.mu.Lock()
	s := sc.tools.veille
	sc.tools.mu.Unlock()
	s.RemoveTools("guetter")
	mcp.AddTool(s, guetter("Guette les nouvelles du métier. Nouveau : en envoie aussi un résumé chaque matin."), guetterRun)
	// And a new tool that changes things, its description long, one word
	// of it longer than any line (tools.spec.ts: nothing runs past the
	// page).
	no := false
	mcp.AddTool(s, &mcp.Tool{Name: "classer", Annotations: &mcp.ToolAnnotations{OpenWorldHint: &no, DestructiveHint: &no},
		Description: "Classe chaque nouvelle dans https://veille.example.org/" + strings.Repeat("dossier-", 30) + " " +
			strings.Repeat("selon son sujet, sa source et sa date, et garde une trace de chaque classement. ", 4)}, guetterRun)
	// And a new one that only reads.
	s.AddTool(&mcp.Tool{Name: "resumer", Description: "Résume une nouvelle.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"sujet": map[string]any{"type": "string"}, "longueur": map[string]any{"type": "integer"}}}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	u := c.pool.get("veille")
	for deadline := time.Now().Add(10 * time.Second); len(u.heldTools()) < 3; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			http.Error(rw, "the changed tool is not held", http.StatusInternalServerError)
			return
		}
	}
	id, err := c.ensureToolReview()
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]string{"id": id})
}

// handleBilan is POST /e2e/bilan: a page of the mailbox as a bilan
// (view-bilan.spec.ts), as its skill leaves it: the bilan on top, then
// « À traiter » with a reply drafted for Sam waiting at the foot, « À
// jeter » whose trashes are one card (a trash per mail, folded), « Pour
// info ». Written after an external read, as a skill that read mails
// writes it; each mail opens in place, read by lire.
func (sc *scenario) handleBilan(rw http.ResponseWriter, r *http.Request) {
	c := sc.c
	todo, refs := mailLines(bilan, "a1", "a2")
	trash, more := mailLines(bilan, "j1", "j2", "j3")
	info, last := mailLines(bilan, "i1", "i2")
	body := "1 réponse attendue : Sam, avant vendredi. 1 hameçonnage dans le lot à jeter.\n\n" +
		"**Pour info** · La facture d'électricité est arrivée (62 €, prélevés le 5 décembre). Le club avance l'entraînement de samedi à 9 h.\n\n" +
		"## À traiter\n\n" + todo + "\n## À jeter\n\n" + trash + "\n## Pour info\n\n" + info + "\n" + refs + more + last
	id, err := sc.writeMails("Mes mails du jour", body)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	// The reply its skill drafted for Sam: a card on the mail.
	raw, _ := json.Marshal(map[string]any{"id": "a1", "body": bilanReply})
	labels, _ := json.Marshal([]itemLabel{{ID: "a1", Server: "mail", Title: "Devis terrasse", Detail: "Sam"}})
	res, err := c.store.db.Exec(`INSERT INTO access_asks (task_id, server, category, call, input, tainted, created, node, item, labels)
		VALUES ('t-brain', 'mail', 'send', 'mcp__mail__repondre []', ?, 'external:mail', ?, ?, 'a1', ?)`, string(raw), time.Now().Unix(), id, string(labels))
	ask, err := rowsID(res, err)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	c.store.db.Exec(`UPDATE access_asks SET batch = ? WHERE id = ?`, ask, ask)
	c.cardNow(cardCalls, ask, "", refNode+":"+id)
	// Its trash of each mail to throw away: three cards that fold into one.
	for _, m := range []itemLabel{{ID: "j1", Title: "Soldes d'hiver"}, {ID: "j2", Title: "Lettre du dimanche"}, {ID: "j3", Title: "Votre colis est bloqué"}} {
		m.Server = "mail"
		if err := sc.callOn(id, "mail", "trash", map[string]any{"account": "perso", "ids": []string{m.ID}}, m); err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	sc.showCalls(id)
	c.syncCards()
	c.showNode(id, byBrain, false)
	c.bump()
	writeJSON(rw, http.StatusOK, map[string]string{"id": id})
}

// handleView is POST /e2e/view: the workspace as a spec begins it, whatever
// the one before left open (its pages stay open in the view kept here, the
// next spec's beside them): no page open, the bar at the home, Eriphe's
// last show already seen, so that no fresh show opens its page again.
func (sc *scenario) handleView(rw http.ResponseWriter, r *http.Request) {
	last, _ := sc.c.lastShown()
	// Eriphe's words to the spec before seen and closed: an answer at the
	// home stays until closed, and would greet the next spec.
	var said int64
	sc.c.store.db.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM messages`).Scan(&said)
	sc.c.store.set(espaceModeKey, modeGraph)
	raw, _ := json.Marshal(espaceView{Open: []string{}, Shown: int(last.Seq), Orb: &espaceOrbClose{Answer: said, Seen: said, Failed: said}})
	if err := sc.c.store.set(espaceViewKey, string(raw)); err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	rw.WriteHeader(http.StatusNoContent)
}

// handleFlux is POST /e2e/flux (workspace-flux.spec.ts): what other specs left
// waiting put away, and three subjects that wait: a quote to settle (4),
// an article to read (3) and a trip to book (3), the article with what is
// around it. Their ids, by name.
func (sc *scenario) handleFlux(rw http.ResponseWriter, r *http.Request) {
	c := sc.c
	c.store.db.Exec(`DELETE FROM attention`)
	ids := map[string]string{}
	add := func(name, title, parent, body string) {
		d, err := c.nodes.Create(nodestore.New{Title: title, Parent: parent, Body: body, Author: byBrain})
		if err != nil {
			sc.t.Errorf("flux: %v", err)
			return
		}
		ids[name] = d.Node.Meta.ID
		c.nodeMoved(d.Node.Meta.ID, false)
	}
	add("writing", "Écriture", "", "Ce que j'écris.\n")
	add("article", "Article sur les agents", ids["writing"], "Il est relu, il manque le titre.\n\nJe garde la version courte ?\n\n[La version courte](ask:) [La longue](ask:)\n")
	add("sources", "Sources de l'article", ids["article"], "Trois études.\n")
	add("devis", "Devis pour Nova", "", "Le devis fait 2 400 €.\n\nJe l'envoie à Sam ?\n\n[Envoie-le](ask:) [Pas encore](ask:)\n")
	add("trip", "Voyage à Lisbonne", "", strings.Repeat("Un vol possible, avec ses horaires et son prix.\n\n", 40)+"Je prends celui du matin ?\n\n[Oui, celui-là](ask:) [Cherche encore](ask:)\n")
	for _, s := range []signalIn{
		{Node: ids["article"], Weight: 3, Why: "L'article attend ton choix de version."},
		{Node: ids["devis"], Weight: 4, Why: "Sam attend le devis avant ce soir."},
		{Node: ids["trip"], Weight: 3, Why: "Les vols sont trouvés."},
	} {
		s.Source = "brain"
		if _, err := c.signal(s); err != nil {
			sc.t.Errorf("flux: %v", err)
		}
	}
	// What Eriphe wrote of the trip on its own: the subject comes with it.
	c.store.addNodeMessage(roleBrain, "J'ai trouvé tes vols pour **Lisbonne**, celui du matin est le moins cher.\n\nDis-moi lequel je prends.", "", ids["trip"], true)
	cur, err := c.nodes.Read(ids["devis"], 0)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	c.nodes.Change(ids["devis"], cur.Version.Hash, byBrain, func(n *nodefile.Node) error {
		n.Meta.SetProp("until", "le devis est signé")
		n.Meta.SetProp("client", "Nova")
		return n.Meta.SetProp("waiting", "la réponse de Sam")
	})
	// The article has waited longer than the trip.
	c.store.db.Exec(`UPDATE attention SET time = time - 60 WHERE node = ?`, ids["article"])
	c.nodeMoved(ids["article"], false)
	c.bump()
	writeJSON(rw, http.StatusOK, ids)
}

// handleFluxEnd is POST /e2e/flux/end: nothing waits any more.
func (sc *scenario) handleFluxEnd(rw http.ResponseWriter, r *http.Request) {
	c := sc.c
	for _, it := range c.attentionOpen() {
		c.attentionDone(it.Ref)
	}
	c.bump()
	rw.WriteHeader(http.StatusNoContent)
}

// handleFluxUrgent is POST /e2e/flux/urgent: something urgent comes.
func (sc *scenario) handleFluxUrgent(rw http.ResponseWriter, r *http.Request) {
	d, err := sc.c.nodes.Create(nodestore.New{Title: "Site de Nova", Body: "Le serveur n'a plus de mémoire.\n", Author: byBrain})
	if err == nil {
		_, err = sc.c.signal(signalIn{Node: d.Node.Meta.ID, Weight: 5, Why: "Le site ne répond plus.", Source: "brain"})
	}
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	rw.WriteHeader(http.StatusNoContent)
}

// handlePage is POST /e2e/page: a node whose page is written in
// Markdown (markdown-page.spec.ts): its tasks, a task's detail, figures,
// steps and a chart, each a callout; written by the brain, and shown.
func (sc *scenario) handlePage(rw http.ResponseWriter, r *http.Request) {
	c := sc.c
	body := "Écrit le 26/11/2026.\n\n" +
		"## À faire\n" +
		"- [ ] Répondre au devis de Sam : avant vendredi 📅 2026-11-28\n" +
		"  - Le devis est de 4 200 €, la pose comprise.\n" +
		"- [x] Vider la terrasse\n\n" +
		"> [!figures] Budget\n" +
		"> - Prévu : 4 200 €\n" +
		"> - Dépensé : 300 € (▲ 120 € cette semaine)\n\n" +
		"> [!steps] Où on en est\n" +
		"> - [x] Visite de Sam 📅 2026-11-18\n" +
		"> - [/] Répondre au devis 📅 2026-11-28\n" +
		"> - [ ] Travaux 📅 2026-12-08\n\n" +
		"> [!chart|bar] Budget par poste\n" +
		"> | Poste | Prévu (€) | Dépensé (€) |\n" +
		"> |---|---|---|\n" +
		"> | Bois | 2 400 | 0 |\n" +
		"> | Pose | 1 500 | 120 |\n"
	d, err := c.nodes.Create(nodestore.New{Title: "Terrasse en Markdown", Author: byBrain, Body: body})
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	id := d.Node.Meta.ID
	c.showNode(id, byBrain, false)
	c.bump()
	writeJSON(rw, http.StatusOK, map[string]string{"id": id})
}

// handleFiles is POST /e2e/files: file nodes and a note that cites them
// (file-page.spec.ts): a video, embedded in the note; a contract of 8
// pages, replaced once (a draft of one page first), that the note links at
// its seventh page.
func (sc *scenario) handleFiles(rw http.ResponseWriter, r *http.Request) {
	c := sc.c
	fail := func(err error) { http.Error(rw, err.Error(), http.StatusInternalServerError) }
	video, err := c.nodes.CreateFile(nodestore.New{Title: "Reel du lundi", Description: "Un Reel sur le budget, 42 s.", Author: byBrain}, bytes.NewReader(mp4Bytes(64<<10)), "mp4")
	if err != nil {
		fail(err)
		return
	}
	draft, err := c.nodes.CreateFile(nodestore.New{Title: "Contrat de location", Description: "Le bail de l'appartement.", Author: byBrain}, bytes.NewReader(tenPagePDF([]string{"Brouillon"})), "pdf")
	if err != nil {
		fail(err)
		return
	}
	var texts []string
	for i := 1; i <= 8; i++ {
		texts = append(texts, fmt.Sprintf("Article %d", i))
	}
	signed, err := c.nodes.SetFile(draft.Node.Meta.ID, draft.Version.Hash, byBrain, bytes.NewReader(tenPagePDF(texts)), "pdf", false)
	if err != nil {
		fail(err)
		return
	}
	note, err := c.nodes.Create(nodestore.New{Title: "Reels et logement", Author: byBrain,
		Body: "## Le Reel\n\n![[Reel du lundi]]\n\n## Le bail\n\nLe préavis : [[Contrat de location#page=7]].\n"})
	if err != nil {
		fail(err)
		return
	}
	id := note.Node.Meta.ID
	c.showNode(id, byBrain, false)
	c.bump()
	writeJSON(rw, http.StatusOK, map[string]string{"note": id, "video": video.Node.Meta.ID, "pdf": signed.Node.Meta.ID})
}

// handleDo is POST /e2e/do: a Markdown page of mails sorted under
// headings, an action on the first (do:mail/trash), as a skill writes it
// (page-do.spec.ts).
func (sc *scenario) handleDo(rw http.ResponseWriter, r *http.Request) {
	c := sc.c
	body := "## À jeter\n" +
		"[Jeter ces mails](do:mail/trash)\n\n" +
		"- [Promo chaussures][d1] : publicité\n" +
		"- [Lettre d'info][d2] : jamais lue\n" +
		"- [Facture du club][d3] : à garder finalement\n\n" +
		"## À lire\n" +
		"- [Compte rendu][d4]\n\n" +
		"[d1]: mail:d1\n[d2]: mail:d2\n[d3]: mail:d3\n[d4]: mail:d4\n"
	d, err := c.nodes.Create(nodestore.New{Title: "Tri des mails", Author: byBrain, Body: body})
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	id := d.Node.Meta.ID
	c.showNode(id, byBrain, false)
	c.bump()
	writeJSON(rw, http.StatusOK, map[string]string{"id": id})
}

// handleConso is POST /e2e/conso?kw=…: the house's consumption is now kw,
// as the monitor conso writes it in the journal; the line of the node
// that follows it is rewritten, and its glance with it
// (view-glance.spec.ts).
func (sc *scenario) handleConso(rw http.ResponseWriter, r *http.Request) {
	kw, err := strconv.ParseFloat(r.URL.Query().Get("kw"), 64)
	if err != nil {
		http.Error(rw, "kw", http.StatusBadRequest)
		return
	}
	sc.mu.Lock()
	id := sc.nodes["conso"]
	sc.mu.Unlock()
	if id == "" {
		http.Error(rw, "no glance yet", http.StatusConflict)
		return
	}
	sc.c.heard(journalEvent{Kind: evMonitorChanged, Key: "conso", Source: "monitor:conso", At: time.Now(), Payload: map[string]any{"value": kw}})
	writeJSON(rw, http.StatusOK, map[string]any{"id": id, "glance": sc.c.nodeGlance(id)})
}

// handleCourrier is POST /e2e/courrier: a page of the mailbox, a row per
// mail (view-calls.spec.ts), written after the mails were read, and
// shown; the brain's call on two of its mails waits once, at its foot.
func (sc *scenario) handleCourrier(rw http.ResponseWriter, r *http.Request) {
	c := sc.c
	rows, refs := mailLines(courrier, "c1", "c2", "c3", "c4")
	id, err := sc.writeMails("Courrier", "Le courrier du jour.\n\n"+rows+"\n"+refs)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	c.showNode(id, byBrain, false)
	c.bump()
	writeJSON(rw, http.StatusOK, map[string]string{"id": id})
}

// handleTrashFails is POST /e2e/trash-fails: the mail's trash answers
// with an error from now on, its text the body (view-failed.spec.ts); an
// empty body makes it work again. What it trashed before is forgotten.
func (sc *scenario) handleTrashFails(rw http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<10))
	sc.tools.mu.Lock()
	sc.tools.trashNo = strings.TrimSpace(string(body))
	sc.tools.trashed = slices.DeleteFunc(sc.tools.trashed, func(t string) bool { return strings.HasPrefix(t, "perso:c") })
	no := sc.tools.trashNo
	sc.tools.mu.Unlock()
	writeJSON(rw, http.StatusOK, map[string]string{"error": no})
}

// handleFinish is POST /e2e/finish/{key}: the worker so named finishes.
func (sc *scenario) handleFinish(rw http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	sc.mu.Lock()
	ch, ok := sc.finish[key]
	if !ok {
		ch = make(chan struct{})
		sc.finish[key] = ch
	}
	select {
	case <-ch:
	default:
		close(ch)
	}
	sc.mu.Unlock()
	rw.WriteHeader(http.StatusNoContent)
}

// handleMail is POST /e2e/mail: the mails' monitor brings an urgent mail
// from Sam about the production app, and its skill opens a node for it,
// sorted, with a draft, waiting for the user.
func (sc *scenario) handleMail(rw http.ResponseWriter, r *http.Request) {
	id, err := sc.mail()
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]string{"id": id})
}

// mail is what the mails' skill does with the urgent mail: a node, under
// the mails, sorted, with a draft, waiting for the user; opened by the
// skill's run, as its task's node_open records it (taskOrigin).
func (sc *scenario) mail() (string, error) {
	c := sc.c
	d, err := c.nodes.Create(nodestore.New{Title: "Urgent : la prod renvoie des 500", Parent: sc.nodes["mails"], External: true, Author: "skill:mails",
		OpenedBy: &nodefile.Origin{By: nodefile.OpenedSkill, Skill: "mails-trier", On: "monitor:mails-recus", Node: sc.nodes["mails"]},
		Body: "**Tri** : urgent. Sam (sam@example.org) écrit que l'app de production renvoie des erreurs 500 depuis 10 h.\n\n" +
			"**Mail** : « La prod renvoie des 500 », id m2 (mail/recus).\n\n**Brouillon** : À écrire.\n"})
	if err != nil {
		return "", err
	}
	sc.mu.Lock()
	sc.nodes["mail"] = d.Node.Meta.ID
	sc.mu.Unlock()
	if err := fakeStatus(c, d.Node.Meta.ID, nodeWaits); err != nil {
		return "", err
	}
	return d.Node.Meta.ID, nil
}

// liveSummaries are the graph's nodes now.
func liveSummaries(t testing.TB, c *core) []nodestore.Summary {
	t.Helper()
	all, err := c.nodes.Graph()
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// prodNotes is the Production page's long document: paragraphs and a
// table, so that it is taller than the screen holds.
var prodNotes = strings.Repeat("Le service répond lentement depuis la mise à jour de ce matin ; les erreurs viennent surtout de la file des paiements, qui sature aux heures de pointe.\n\n", 6) +
	"| Service | Erreurs | Latence |\n|---|---|---|\n| Paiements | 31 | 900 ms |\n| Comptes | 7 | 300 ms |\n| Recherche | 4 | 250 ms |\n| Notifications | 0 | 120 ms |\n\n" +
	strings.Repeat("À suivre : la file des paiements, la base des comptes et le cache de la recherche, un par un, en notant ce qui change.\n\n", 6)

// handleVoice is POST /e2e/voice?on=1 (or 0): Settings › Voice hears
// through a fake service of the OpenAI audio API, on a LAN address the
// dial brings back here, which writes « Rappelle-moi d'acheter du pain. »
// (dictate.spec.ts). GET /e2e/voice says what it was sent.
func (sc *scenario) handleVoice(rw http.ResponseWriter, r *http.Request) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if r.URL.Query().Get("on") != "1" {
		sc.c.setVoiceListen(voiceListen{}, "")
		rw.WriteHeader(http.StatusNoContent)
		return
	}
	if sc.whisper == nil {
		sc.whisper = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f, h, err := r.FormFile("file")
			if err != nil || r.URL.Path != "/v1/audio/transcriptions" {
				http.Error(w, "no file", http.StatusBadRequest)
				return
			}
			n, _ := io.Copy(io.Discard, f)
			sc.mu.Lock()
			sc.heard = append(sc.heard, fmt.Sprintf("%s %d", h.Filename, n))
			sc.mu.Unlock()
			w.Write([]byte(`{"text":"Rappelle-moi d'acheter du pain."}`))
		}))
		addr := sc.whisper.Listener.Addr().String()
		voiceDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		}
		sc.t.Cleanup(func() { sc.whisper.Close(); voiceDial = nil })
	}
	if err := sc.c.setVoiceListen(voiceListen{Preset: "server", BaseURL: "http://192.0.2.10:8000/v1", Model: "large-v3", Language: "fr"}, ""); err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	rw.WriteHeader(http.StatusNoContent)
}

func (sc *scenario) handleVoiceHeard(rw http.ResponseWriter, _ *http.Request) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	writeJSON(rw, http.StatusOK, map[string]any{"heard": sc.heard})
}
