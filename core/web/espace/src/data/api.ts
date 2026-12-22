import type { Lang } from "../i18n";

// The data layer's requests: the one place, with stream.ts, that talks to
// eriphe-core. The page reads
// - /espace/boot: its words, the CSRF token, the assistant's name;
// - GET /api/nodes/{id}[?version=n]: a node's page, its body (Markdown)
//   and its blocks ready to draw, its versions, the cards it waits on
//   (web_graph.go);
// - GET /api/nodes/{id}/trace and /md: its trace, its file as it is;
// - GET /api/proposals/{ref}: a proposal's card (web_proposals.go);
// - GET /api/archives: what the user archived;
// and writes
// - POST /messages: what the user says, to the node the bar talks to;
// - POST /cards/{id}/yes|no: a card's answer;
// - POST /brain/retry: once more the turn Eriphe could not answer;
// - the user's gestures (web_gestures.go): PUT /api/nodes/{id}/md (an edit,
//   made on the version it was read at), POST .../ask (a block's button
//   or a page's ask: link, which only asks), .../task (a task ticked, its
//   line written on the last version), .../open (an item read in full), .../archive and
//   .../reopen, PUT /api/espace/view (the pages open, the display settings:
//   the theme, the graph's forces), PUT /api/espace/mode (the display) and
//   PUT /api/subjects/front (the subject Flux brings);
// - POST /presence: whether this tab is in front of the user (presence.ts).
// No control of the page keeps a rule or a preference about what Eriphe
// does: the user says it to Eriphe, who remembers it. Only how the page
// looks is set on it (the theme, the graph's forces). A request without a session gets 401: the page
// goes to the sign-in.

// The workspace as the user left it (espaceView, web_gestures.go): the
// pages open, the one the bar talked to, the last of Eriphe's shows
// taken, the theme ("" follows the system), what the user closed of the
// orb's (orb/model.ts: Closed); the graph's forces the user changed in the
// settings (the others are the defaults, graph/layout.ts) and, false,
// that the open node is not the graph's centre (hud/Settings.tsx).
export type Theme = "" | "light" | "dark";
export type OrbClosed = { answer: number; seen: number; failed: number };
export type View = { open: string[]; talk?: string; shown?: number; theme?: Theme; orb?: OrbClosed; forces?: Record<string, number>; centring?: boolean; fileNodes?: boolean };

// The workspace's display (espace_mode.go): the graph, or Flux, one subject
// at a time (flux/Flux.tsx).
export type Mode = "graph" | "flux";

export type Boot = {
  mode?: Mode; // the graph when absent
  lang: Lang;
  name: string;
  csrf: string;
  strings: Record<string, string>;
  live: boolean;
  view?: View;
  // What Eriphe lacks to think: no AI yet (its wizard left for later), or
  // no brain on this server; absent once it can.
  setup?: "noai" | "nobrain";
  // What the bar may attach to one message (message_files.go): how many
  // files, and how large each, in bytes.
  attach: { many: number; size: number };
  // Settings › Voice (voice.go): listen, a service hears the user, so the
  // bar has a microphone. Absent from the dev server's boot.
  voice?: { listen: boolean };
};

const json = { Accept: "application/json" };

let csrf = ""; // from the boot

// This page's tab id: it tells eriphe-core whether it is in front of the
// user (presence.ts), and gets the notifications routed to it.
export const tab = Math.random().toString(36).slice(2) + Date.now().toString(36);

class SignedOut extends Error {}

// A session that ended sends the page to the sign-in: a page route redirects
// there, /api/ answers 401.
export function signedOut(r: Response): Response {
  if (r.status === 401 || (r.redirected && new URL(r.url).pathname === "/login")) {
    location.assign("/login");
    throw new SignedOut("signed out");
  }
  return r;
}

// boot reads what the app needs from eriphe-core; a boot that cannot be
// read fails: the shell then offers the conversation (main.tsx), never
// made-up data in place of the user's. The dev server has no boot to read:
// its made-up workspace (dev.tsx) gives one.
export async function boot(url: string): Promise<Boot> {
  const r = signedOut(await fetch(url, { credentials: "same-origin", headers: json }));
  if (!r.ok) throw new Error(`${url}: ${r.status}`);
  const b: Boot = { ...(await r.json()), live: true };
  csrf = b.csrf;
  return b;
}

// Reads is how a page reads a node: from eriphe-core, or, on the dev
// server, from its made-up core (dev.tsx, setReads). The one seam between
// the two: nothing else reads a node another way.
export type Reads = {
  page(id: string, version: number): Promise<NodePage | null>;
  trace(id: string): Promise<TraceEntry[]>;
  file(id: string, version: number): Promise<NodeFile | null>;
  open(id: string, ref: string): Promise<Opened>;
  // A page's do: and its yes (tests and samples).
  act?(id: string, line: number, text: string, n: number): Promise<PageAct | null>;
  actYes?(id: string, line: number, text: string, items: string[], n: number): Promise<{ card?: string; error?: string }>;
};

let reads: Reads | null = null;

export function setReads(r: Reads | null): void {
  reads = r;
}

async function getJSON<T>(path: string): Promise<T | null> {
  const r = signedOut(await fetch(path, { credentials: "same-origin", headers: json }));
  if (r.status === 404) return null; // not there, or no longer
  if (!r.ok) throw new Error(`${path}: ${r.status}`);
  return (await r.json()) as T;
}

async function post(path: string, body?: URLSearchParams): Promise<boolean> {
  const r = signedOut(await fetch(path, { method: "POST", credentials: "same-origin", headers: { "X-CSRF-Token": csrf }, body }));
  return r.ok;
}

// sendJSON sends a gesture's JSON: its status and what came back.
async function sendJSON<T>(method: string, path: string, body?: unknown, keepalive = false): Promise<{ status: number; data: T | null }> {
  const r = signedOut(
    await fetch(path, {
      method,
      keepalive,
      credentials: "same-origin",
      headers: { "X-CSRF-Token": csrf, "Content-Type": "application/json", ...json },
      body: body === undefined ? undefined : JSON.stringify(body),
    }),
  );
  const data = r.status === 204 ? null : ((await r.json().catch(() => null)) as T | null);
  return { status: r.status, data };
}

const nodePath = (id: string) => `/api/nodes/${encodeURIComponent(id)}`;

// A node as the graph shows it (graphNode, web_graph.go). status: computed by
// eriphe-core (node_status.go), what waits for the user first. line: while
// it runs, its task's last word of where it is.
export type GraphNode = {
  id: string;
  title?: string;
  // unasked: a skill or an event opened it, not the user (a sign says so)
  unasked?: boolean;
  parent?: string;
  links?: string[];
  // maintained: the skills that keep it up, approved and on (eriphe-core computes it): its satellite, its ∞
  maintained?: string[];
  // weight: how much it weighs, computed once by eriphe-core (node_weight.go): its bubble's size and light
  weight: number;
  status: "idle" | "running" | "waits" | "done";
  created: string;
  updated: string;
  done?: string;
  version: number;
  line?: string;
  // glance: a figure of one of its sources, shown as a tile while it is
  // past its threshold and not seen (node_glance.go, graph/glance.ts)
  glance?: Glance;
  // attention: what waits for the user on it (attention.go), until they
  // open it or answer its card: the graph lights it by its weight.
  attention?: Attention;
  // file: what the file it carries is (nodefile.FileKind); none for a
  // note. The graph draws it small and pale, hidden unless the user shows
  // the files (graph/files.ts).
  file?: FileKind;
};

export type FileKind = "pdf" | "image" | "video" | "audio" | "text";

// Attention is a node's heaviest item in the attention queue: 1 a
// background thing to 5 what interrupts; act when a card waits for a yes.
// at: since when.
export type Attention = { weight: number; why: string; act?: boolean; at?: string };

// Glance is a node's glance as eriphe-core reads it (graphGlance,
// node_glance.go): its label (the author's words), its last value, the reference and the
// variation from it (in percent of it, or in its units: amount), its
// threshold, its recent values; shown: past its threshold; seen: opened
// since it crossed.
export type Glance = {
  label: string;
  unit: "percent" | "amount";
  value: number;
  ref: number;
  delta: number;
  threshold: number;
  series: number[];
  shown?: boolean;
  seen?: boolean;
};

// A node's page (nodePage, web_graph.go): the version shown, its text,
// its versions, the cards it waits on. shift: 1 when
// its creation was empty, the user's v1 being its version 2 (label).
export type NodePage = {
  node: GraphNode;
  version: number;
  archived?: string;
  versions: PageVersion[];
  shift?: number;
  // body: its Markdown as its file holds it, the page drawn (page/Body.tsx)
  body: string;
  // items: its references to catalog servers' items, each where it is
  // written, as a waiting call read it; placed: the cards its card: lines
  // place, not at its foot; code places none on a row (page_items.go)
  items?: PageItem[];
  placed?: string[];
  // cards: those that still ask, at its foot; settled: those decided, for the « ⋯ » menu
  cards: ProposalView[];
  settled?: ProposalView[];
  refs?: Record<string, PageRef>;
  alive?: PageAlive;
  // origin: who wanted it, as eriphe-core recorded it
  origin?: PageOrigin;
  // tags and props: its tags and its other properties, as its version says them
  tags?: string[];
  props?: PageProp[];
  // file: the file the node carries at the version shown (format 5),
  // shown first; then description (what the file is) and cited (the
  // nodes that link it).
  file?: PageMedia;
  description?: string;
  cited?: PageCite[];
};
// A node that links the one shown (pageCite, web_graph.go).
export type PageCite = { id: string; title?: string };
// A reference of a page to a catalog server's item ([text][m1], with
// [m1]: mail:<id>), on its line (pageItem, page_items.go): the item's row
// that opens it (0: none), its id as written, whether its server opens
// it; the item as its server read it when a call still waiting on it was
// kept, misleading when the line's words
// do not say it, unread when it could not be read (the line's words not
// checked). No card: code places none on a row.
export type PageItem = {
  line: number;
  label: string;
  text: string;
  row?: number;
  id: string;
  open?: boolean;
  title?: string;
  detail?: string;
  misleading?: boolean;
  unread?: boolean;
};
// A property of a node (pageProp, web_graph.go): its name, its value or
// list of them, and its kind (text, number, date); media: the files of the
// nodes it links (a photo kept with it), as eriphe-core serves them.
export type PageProp = { key: string; value: unknown; kind: "text" | "number" | "date"; media?: PageMedia[] };
// A file a node carries (pageMedia, web_node_files.go): its address on
// eriphe-core, whether it is an image, what it is (image, pdf, audio,
// video, text), its media type, its extension and its size in bytes.
export type PageMedia = { src: string; image: boolean; kind?: "image" | "pdf" | "audio" | "video" | "text"; type?: string; ext?: string; size?: number };
// What keeps a node a skill maintains alive (pageAlive, node_alive.go): its
// monitors and skills, each named, what it does in code's words.
export type AliveLine = { name: string; what: string };
export type PageOrigin = { unasked?: boolean; text: string };
export type PageAlive = { monitors?: AliveLine[]; skills?: AliveLine[]; updated: string };
// The node a [[link]] of a page's text opens, by the name as written
// (pageRef, web_graph.go): its title; archived, it opens nothing. A name no node
// has is not there.
// file: the file the node carries (format 5), which ![[name]] shows.
export type PageRef = { id: string; title?: string; archived?: boolean; file?: PageMedia };
// file: on a node that carries a file, this version brought it.
export type PageVersion = { n: number; author: string; at: string; file?: boolean };
// What opening an item read (item_open.go): its common fields and the
// whole as JSON; or why not (error: a read that asks a yes is not opened).
export type Opened = {
  title?: string;
  from?: string;
  date?: string;
  body?: string;
  raw?: string;
  // misleading: the page's words for it do not say it (page_items.go)
  misleading?: boolean;
  error?: string;
};

// openItem reads in full an item the page references, by its label: the
// user's gesture (never a yes). eriphe-core finds the item in the page as
// stored.
export async function openItem(id: string, ref: string): Promise<Opened> {
  if (reads) return reads.open(id, ref);
  const r = await sendJSON<Opened>("POST", `${nodePath(id)}/open`, { ref });
  if (r.status === 200 && r.data) return r.data;
  return { error: r.data?.error ?? String(r.status) };
}

export type TraceEntry = { at: string; author: string; text: string };
// A node's file as it is (md), its body as the user edits it (body), the
// version and its hash, and the last version.
export type NodeFile = { md: string; body: string; version: number; hash: string; last: number };

export function nodePage(id: string, version = 0): Promise<NodePage | null> {
  if (reads) return reads.page(id, version);
  return getJSON<NodePage>(`${nodePath(id)}${version ? `?version=${version}` : ""}`);
}

export async function nodeTrace(id: string): Promise<TraceEntry[]> {
  if (reads) return reads.trace(id);
  return (await getJSON<{ entries: TraceEntry[] }>(`${nodePath(id)}/trace`))?.entries ?? [];
}

export function nodeFile(id: string, version = 0): Promise<NodeFile | null> {
  if (reads) return reads.file(id, version);
  return getJSON<NodeFile>(`${nodePath(id)}/md${version ? `?version=${version}` : ""}`);
}

// What a save of the .md tab came to: saved (its version and hash), a
// conflict (a newer version came: its body and hash, nothing written),
// archived, or refused (why: a page that does not read, a secret).
export type Saved =
  | { ok: true; version: number; hash: string }
  | { ok: false; conflict: { version: number; hash: string; body: string } }
  | { ok: false; why: string };

export async function saveFile(id: string, body: string, expect: string): Promise<Saved> {
  const { status, data } = await sendJSON<{ version: number; hash: string; body: string; error: string }>("PUT", `${nodePath(id)}/md`, { body, expect });
  if (status === 200 && data) return { ok: true, version: data.version, hash: data.hash };
  if (status === 409 && data) return { ok: false, conflict: { version: data.version, hash: data.hash, body: data.body } };
  return { ok: false, why: data?.error ?? String(status) };
}

// askLine sends a page's ask: link, the nth of its line: eriphe-core
// reads its words in the page.
export async function askLine(id: string, line: number, n: number): Promise<boolean> {
  return (await sendJSON("POST", `${nodePath(id)}/ask`, { line, n })).status === 204;
}

// An action the page places (do:, page_acts.go), on a heading's items or
// on one item's line (item: that line), as eriphe-core composes it from
// the page as stored: the items it acts on now (each with the row that
// carries its box, and as its server read it), its fixed arguments and
// what Oui does and says for 1, 2… of them ticked, in code's words;
// refused (why, in words) when it acts on nothing. A bare one takes no
// item: one call of its fixed arguments, acts[0] while it is still to ask.
export type ActItem = {
  id: string;
  label: string;
  line: number;
  row: number;
  title?: string;
  detail?: string;
  misleading?: boolean;
  unread?: boolean;
};
export type ActArg = { name: string; value: string; raw?: string };
export type PageAct = {
  line: number;
  n?: number;
  text: string;
  tool: string;
  item?: number;
  bare?: boolean;
  args?: ActArg[];
  refused?: string;
  why?: string;
  items: ActItem[];
  acts?: string[];
  verbs?: string[];
  // card: the card its last yes made, shown on its line (never at the foot).
  card?: string;
};

// composeAct is the nth do: (from 0) of a page's line, the line as the
// page read it.
export async function composeAct(id: string, line: number, text: string, n = 0): Promise<PageAct | null> {
  if (reads?.act) return reads.act(id, line, text, n);
  const r = await sendJSON<PageAct>("POST", `${nodePath(id)}/do`, { line, text, n });
  return r.status === 200 ? r.data : null;
}

// actYes is the user's yes on the nth do: of a line, on the items
// ticked: the card it made, or why it did not run.
export async function actYes(id: string, line: number, text: string, items: string[], n = 0): Promise<{ card?: string; error?: string }> {
  if (reads?.actYes) return reads.actYes(id, line, text, items, n);
  const r = await sendJSON<{ card?: string; error?: string }>("POST", `${nodePath(id)}/do/yes`, { line, text, items, n });
  if (r.status === 200 && r.data?.card) return { card: r.data.card };
  return { error: r.data?.error ?? String(r.status) };
}

// tick writes a task's state into its line (text, the line as the page
// read it; line, its number, a hint), on the node's last version.
export async function tick(id: string, line: number, text: string, state: string): Promise<boolean> {
  return (await sendJSON("POST", `${nodePath(id)}/task`, { line, text, state })).status === 200;
}

export async function archive(id: string): Promise<boolean> {
  return (await sendJSON("POST", `${nodePath(id)}/archive`)).status === 204;
}

// label is a version as the user numbers it.
export const label = (n: number, shift = 0) => Math.max(1, n - shift);

export async function reopen(id: string): Promise<boolean> {
  return (await sendJSON("POST", `${nodePath(id)}/reopen`)).status === 204;
}

// An archived node, the top of what one archive took (archivedNode).
export type ArchivedNode = GraphNode & { archived: string; with: number; byEriphe?: boolean };

export async function archives(): Promise<ArchivedNode[]> {
  return (await getJSON<{ archives: ArchivedNode[] }>("/api/archives"))?.archives ?? [];
}

// putView keeps what is open; keepalive, as the page leaves.
export async function putView(v: View, keepalive = false): Promise<boolean> {
  return (await sendJSON("PUT", "/api/espace/view", v, keepalive)).status === 204;
}

// putMode changes the workspace's display.
export async function putMode(mode: Mode): Promise<boolean> {
  return (await sendJSON("PUT", "/api/espace/mode", { mode })).status === 204;
}

// cameBack is when the user had left, as they come back from an absence
// and have not seen what moved since; "" else. sawBack: they saw it.
export async function cameBack(): Promise<string> {
  return (await getJSON<{ left?: string }>("/api/espace/back"))?.left ?? "";
}
export async function sawBack(left: string): Promise<boolean> {
  return (await sendJSON("PUT", "/api/espace/back", { left })).status === 204;
}

// The "subjects" event (subjects_view.go): what Flux shows. front: the
// subject in front, as its scene (body, Markdown; refs: the nodes it names),
// what is awaited of the user, the cards that wait for their yes, and where a
// task's permission is answered; next: those that come, in order; cards: those that wait
// and no subject holds.
export type SubjectFront = { subject: number; title: string; body: string; awaits?: string; cards?: string[]; node?: string; ready: boolean; refs?: Record<string, PageRef>; approve?: string };
export type SubjectNext = { id: number; title: string; awaits?: string; weight: number; later?: string; ready: boolean };
export type Subjects = { front?: SubjectFront; next: SubjectNext[]; cards?: string[] };

// bringSubject puts a subject in front of the user, 0 for none.
export async function bringSubject(id: number): Promise<boolean> {
  return (await sendJSON("PUT", "/api/subjects/front", { id })).status === 204;
}

// A message of the user's that waits for Eriphe (waitingLine,
// messages_waiting.go): sent, not yet read; files: the names of the files
// attached to it; node: the node it was said to, with its title; none:
// the home.
export type Waiting = { seq: number; text: string; files?: string[]; node?: string; title?: string };

// Eriphe's words where they belong (orbWords, web_orb.go): node, none for
// the home; a few plain lines (more: the subject's page says the rest),
// or at the home an answer of more than a line, whole, as Markdown
// (whole).
export type OrbWords = { seq: number; node?: string; text: string; more?: boolean; full?: string; whole?: boolean };

// The "orb" event (orbEvent, web_orb.go): what Eriphe's orb shows,
// whatever page the bar talks to. asked: the seq of the user's last
// message Eriphe read; work: Eriphe is at work, on that node (none: the
// home), and what it is writing; answer: its answer to that message;
// failed: it could not answer it; cards: the cards that wait for the
// user's yes that no node holds, shown above the bar (one a node holds
// waits in its page: the graph shows it, not the orb). Nothing Eriphe says or does unasked is the orb's.
export type OrbFeed = {
  asked?: number;
  work?: { node?: string; draft?: string };
  answer?: OrbWords;
  failed?: { seq: number; node?: string };
  cards?: string[];
  // The user's messages that wait for Eriphe, whatever node they were
  // said to, oldest first.
  waiting?: Waiting[];
};

// Sending is what came of a message sent: ok, or why it could not go:
// refused, eriphe-core's own words (a file it does not take, too large:
// sendError, web_files.go); else none, it could not be reached.
export type Sending = { ok: true } | { ok: false; refused?: string };

// send writes to Eriphe, said to a node (it belongs to it) or to the home,
// with the files attached to it (message_files.go): as a form when it has
// none, as multipart when it has some.
export async function send(text: string, node?: string | null, files: readonly File[] = [], subject?: number): Promise<Sending> {
  const fields: Record<string, string> = { text, from: "workspace" };
  if (node) fields.node = node;
  if (subject) fields.subject = String(subject); // what they answer (talk.go)
  let body: URLSearchParams | FormData = new URLSearchParams(fields);
  if (files.length) {
    const form = new FormData();
    for (const [k, v] of Object.entries(fields)) form.set(k, v);
    for (const f of files) form.append("files", f, f.name);
    body = form;
  }
  const r = signedOut(await fetch("/messages", { method: "POST", credentials: "same-origin", headers: { "X-CSRF-Token": csrf }, body }));
  if (r.ok) return { ok: true };
  const refused = r.status === 400 || r.status === 413 ? (await r.text().catch(() => "")).trim() : "";
  return refused ? { ok: false, refused } : { ok: false };
}

// Transcribed is what POST /api/voice/transcribe answered (web_voice.go):
// the words heard, or why not, in the user's words ("" when it could not
// be reached).
export type Transcribed = { text: string } | { error: string };

// transcribe sends what the bar recorded (orb/dictate.ts) to be written as
// text; type is the recorder's, with its codec.
export async function transcribe(audio: Blob, type: string): Promise<Transcribed> {
  const body = new FormData();
  body.append("audio", audio, "speech");
  body.append("type", type);
  const r = signedOut(await fetch("/api/voice/transcribe", { method: "POST", credentials: "same-origin", headers: { "X-CSRF-Token": csrf, ...json }, body }));
  const v = (await r.json().catch(() => null)) as { text?: unknown; error?: unknown } | null;
  if (r.ok && typeof v?.text === "string") return { text: v.text };
  return { error: typeof v?.error === "string" ? v.error : "" };
}

// withdraw takes back a message that waits for Eriphe: taken when Eriphe
// had read it already.
export async function withdraw(seq: number): Promise<"ok" | "taken" | "error"> {
  const r = await sendJSON("DELETE", `/messages/${seq}`).catch(() => null);
  if (r?.status === 204 || r?.status === 404) return "ok"; // 404: gone already
  return r?.status === 409 ? "taken" : "error";
}

// A notification routed to this tab (inApp, route_send.go): shown in the
// page; its url opens it.
export type Note = { id: number; body: Record<string, string>; url: string };

// A proposal as a page or a block shows it (proposalView, web_proposals.go).
export type ProposalView = {
  ref: string;
  card: number;
  // kind is what the proposal is (intention, access, rule…): what its
  // card asks depends on it.
  kind?: string;
  state: string; // pending, approved, rejected, gone
  text: string;
  context?: string; // where it acts, said quietly beside its text (« compte Gmail »)
  why?: string;
  // summary: what a yes makes, in plain sentences of code's (a view's);
  // fields: its technical words, a detail one under Détails, a Markdown
  // one (a skill's instructions) drawn as such.
  summary?: string[];
  // A raw one is a call's exact call, one click further than Détails.
  fields?: { name: string; value: string; detail?: boolean; markdown?: boolean; raw?: boolean }[];
  // Where it comes from, in words, with its node; what its Oui does: facts
  // of eriphe-core's, never the model's words.
  node?: string;
  from?: string;
  yes?: string;
  exec?: "running" | "done" | "failed";
  execWhy?: string;
  // Failed: why, in the tool's own words.
  execError?: string;
  // A card of several calls: each one the user may leave out (its id,
  // what it acts on, how many items, where it stands), and what Oui says
  // for 1, 2… items chosen (call_fold.go).
  choices?: Choice[];
  acts?: string[];
  // What its yes button says: always a verb, never a bare « Oui »
  // (card_verb.go: « Envoyer », « Jeter les 102 »).
  verb: string;
};

// stillAsks tells a card that still asks something of the user: it waits,
// or its yes runs. Done, failed, declined or withdrawn, it is decided:
// it leaves the page (its ⋯ menu lists it), and the orb says how it went.
export function stillAsks(p: Pick<ProposalView, "state" | "exec">): boolean {
  return p.state === "pending" || (p.state === "approved" && p.exec === "running");
}

// n: how many items a choice acts on (what Oui counts); items: those
// items, by id (call_fold.go).
export type Choice = { id: number; text: string; n: number; state: string; items?: string[] };

export function proposal(ref: string): Promise<ProposalView | null> {
  return getJSON<ProposalView>(`/api/proposals/${encodeURIComponent(ref)}`);
}

// What a Proposal component answers: the proposal it shows. Its card's
// Oui or Non decides it.
// A Oui with a choice names the calls ticked (only) and those unticked
// (left): only those are decided.
export type Answer = { surfaceId: string; componentId: string; ref: string; yes: boolean; at?: string; only?: number[]; left?: number[] };

// retryBrain gives Eriphe the turn that failed once more (brain_errors.go).
export function retryBrain(): Promise<boolean> {
  return post("/brain/retry");
}

// answerCard says yes or no to a card; a yes with a choice, to the
// calls ticked (only), the others (left) refused; a no naming some of its
// calls (left, a row's ✕), to those alone: the card waits on.
export function answerCard(card: number, yes: boolean, only?: number[], left?: number[]): Promise<boolean> {
  if (!yes && left?.length) return post(`/cards/${card}/no`, new URLSearchParams({ left: left.join(",") }));
  if (!yes || !only) return post(`/cards/${card}/${yes ? "yes" : "no"}`);
  return post(`/cards/${card}/yes`, new URLSearchParams({ only: only.join(","), left: (left ?? []).join(",") }));
}

// answerProposal answers the card of the proposal a block shows, read again
// first: a proposal no card carries, or decided since, is not answered.
export async function answerProposal(a: Answer): Promise<boolean> {
  const p = await proposal(a.ref);
  if (!p || p.state !== "pending" || !p.card) return false;
  return answerCard(p.card, a.yes, a.only, a.left);
}

// What moved: the refs of the proposals made or decided, or all of them;
// nodes, the nodes their cards are linked to (card_moves.go).
export type Moved = { refs: string[]; nodes?: string[]; all?: boolean };
