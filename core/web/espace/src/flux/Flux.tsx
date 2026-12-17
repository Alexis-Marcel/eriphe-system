import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { Markdown } from "../a2ui/markdown";
import * as api from "../data/api";
import { closePage, openPage, step, store, talkTo, useGraph } from "../data/store";
import { titleOf } from "../graph/model";
import { useWords } from "../i18n";
import { Bar } from "../orb/Bar";
import { useOrb } from "../orb/useOrb";
import { Words } from "../orb/Words";
import { Page } from "../page/Page";
import { cuts, itemKey, next, queue, readingTime } from "./model";
import { Near } from "./Near";
import { Overview } from "./Overview";

// Flux, the workspace's other display (espace_mode.go): one subject at a
// time, brought to the user from the attention queue. The same pages, the
// same bar; only how they come changes.
//
// The subject in front is the page the bar talks to (the store's talk); the
// pages open behind it are those the user came from, and closing it comes
// back to them; one that waits, closed, is put off. With the bar at the
// home, the overview.
//
// There is no button to move on: the user writes, or picks an answer of the
// page's, and Eriphe judges whether the subject is settled (flux_move.go).
// Its answer comes first, on the subject they wrote about, with what comes
// next under it; once there was time to read it (readingTime), the subject
// goes into Eriphe's orb and the next one comes, with Eriphe's words on what
// it wants of the user. A card answered does the same, after what Eriphe
// says of it. Nothing ever takes the place of what they read: what
// is heavier says so in Eriphe's line. With nothing in front, the next
// subject is announced, then comes, unless the user writes, asked for the
// overview, or put it off.

export const LEAVES_AFTER = 1600; // ms the line says what comes next before the subject goes, with no answer to read
export const HEARD_AFTER = 20_000; // ms a card answered waits for what Eriphe says of it
export const COMES_AFTER = 2000; // ms between a subject's announcement and its coming

const still = () => matchMedia("(prefers-reduced-motion: reduce)").matches;

// writing tells whether the user has something begun: a message in the
// bar, a page's text being edited.
export function writing(): boolean {
  const bar = document.querySelector<HTMLInputElement>(".cs-bar input:not([type=file])");
  return !!bar?.value || !!document.activeElement?.closest(".cm-editor, textarea");
}

// toOrb is the move that brings an element onto the orb, at a scale.
function toOrb(el: Element, orb: Element | null, scale: number): string {
  const a = el.getBoundingClientRect(), o = orb?.getBoundingClientRect();
  if (!o) return "none";
  return `translate(${o.x + o.width / 2 - a.x - a.width / 2}px, ${o.y + o.height / 2 - a.y - a.height / 2}px) scale(${scale})`;
}

export function Flux({ boot }: { boot: api.Boot }) {
  const { t } = useWords();
  const nodes = useGraph((s) => s.nodes);
  const open = useGraph((s) => s.open);
  const talk = useGraph((s) => s.talk);
  const { show, dismiss, unfold } = useOrb();
  const front = talk && nodes[talk] ? talk : null;
  const leaving = useGraph((s) => s.leaving);
  const [left, setLeft] = useState<string | null>(null); // the subject settled, about to go
  const [heard, setHeard] = useState<string | null>(null); // its card answered, Eriphe about to speak
  const [starts, setStarts] = useState(false); // from the home, the first subject is about to come
  const [held, setHeld] = useState(false); // the overview, asked for: nothing comes by itself
  const [brought, setBrought] = useState<string | null>(null); // a page Eriphe opened while the user wrote
  const [away, setAway] = useState(""); // back from an absence: when they left, until they go on
  const [folded, setFolded] = useState<string | null>(null); // the answer put away, by its key
  const card = useRef<HTMLDivElement>(null);
  const orb = useRef<HTMLSpanElement>(null);
  const moving = useRef(false);

  const title = (id: string) => titleOf(nodes[id], t("espace.external"));
  const waiting = queue(nodes);
  const here = front ? nodes[front].attention : undefined;
  const after = next(nodes, front);

  // With no subject in front but pages open (as the graph leaves them),
  // the last one is.
  useEffect(() => {
    if (!talk && open.length) step(store, talkTo, open.at(-1)!);
  }, []); // eslint-disable-line react-hooks/exhaustive-deps

  // Back after an absence, the overview first, with what moved meanwhile:
  // nothing comes before they say so. Asked as the page opens, and as they
  // come back to it.
  useEffect(() => {
    if (!boot.live) return;
    const ask = () =>
      document.visibilityState === "visible" &&
      void api.cameBack().then(
        (at) => {
          if (!at) return;
          step(store, talkTo, null);
          setHeld(true);
          setAway(at);
        },
        () => undefined,
      );
    ask();
    window.addEventListener("focus", ask);
    document.addEventListener("visibilitychange", ask);
    return () => {
      window.removeEventListener("focus", ask);
      document.removeEventListener("visibilitychange", ask);
    };
  }, [boot.live]);
  // They went on: a subject is in front, on any way there.
  useEffect(() => {
    if (!away || !front) return;
    void api.sawBack(away).catch(() => undefined);
    setAway("");
  }, [away, front]);

  const go = useCallback((id: string, behind = false) => {
    setLeft(null);
    setStarts(false);
    setHeld(false);
    setBrought(null);
    step(store, openPage, id, behind);
  }, []);

  // leave takes the subject off: into the orb when the user gave it to
  // Eriphe; then the page behind it, else the next one waiting.
  const leave = useCallback(async (id: string, given: boolean) => {
    if (moving.current) return;
    moving.current = true;
    setLeft(null);
    const el = card.current;
    if (el && !still()) {
      const to = given ? [{ transform: "none", opacity: 1 }, { opacity: 0.9, offset: 0.5 }, { transform: toOrb(el, orb.current, 0.05), opacity: 0 }] : [{ opacity: 1 }, { opacity: 0 }];
      await el.animate(to, { duration: given ? 420 : 160, easing: given ? "cubic-bezier(.5,0,.8,.5)" : "ease", fill: "forwards" }).finished.catch(() => undefined);
      if (given) orb.current?.animate([{ transform: "scale(1)" }, { transform: "scale(1.28)" }, { transform: "scale(1)" }], 360);
    }
    moving.current = false;
    const s = store.getState();
    const n = s.open.some((x) => x !== id) ? undefined : next(s.nodes, id);
    if (n) step(store, openPage, n.id, false);
    else step(store, closePage, id);
  }, []);

  // A subject comes out of the orb; coming back from the overview too.
  const key = front;
  useLayoutEffect(() => {
    const el = card.current;
    if (!key || !el || still()) return;
    el.animate([{ transform: toOrb(el, orb.current, 0.3), opacity: 0 }, { opacity: 1, offset: 0.6 }, { transform: "none", opacity: 1 }], { duration: 460, easing: "cubic-bezier(.22,.8,.25,1)" });
  }, [key]);

  // Eriphe moved on: from the subject in front, or, with none, to the first
  // that waits. One the user left meanwhile is not called back.
  const done = useRef(leaving?.seq);
  useEffect(() => {
    if (!leaving || leaving.seq === done.current) return;
    done.current = leaving.seq;
    if (front && leaving.node === front) setLeft(front);
    else if (!front && !leaving.node) setStarts(true);
  }, [leaving, front]);
  // A card answered settles the subject in front, when it was what waited
  // there and nothing does any more: once Eriphe said what came of it (it
  // moves on then), or had nothing to say.
  const was = useRef<{ id: string | null; act: boolean }>({ id: null, act: false });
  useEffect(() => {
    if (was.current.id === front && was.current.act && front && !here) setHeard(front);
    was.current = { id: front, act: !!here?.act };
  }, [front, here]);
  useEffect(() => {
    if (!heard) return;
    if (heard !== front || here || left) return setHeard(null);
    const id = setTimeout(() => setLeft(heard), HEARD_AFTER);
    return () => clearTimeout(id);
  }, [heard, front, here, left]);
  // They wrote again: Eriphe judges anew, nothing goes by what it said before.
  const sent = useGraph((s) => s.sent);
  useEffect(() => {
    if (!sent) return;
    setLeft(null);
    setHeard(null);
    setStarts(false);
  }, [sent]);
  // Its answer is read before the subject goes.
  const busy = show.mode === "work" && show.node === front;
  const stays = show.mode === "answer" && show.node === front ? readingTime(show.words?.full ?? show.words?.text ?? "") : LEAVES_AFTER;
  useEffect(() => {
    if (!left) return;
    if (left !== front) return setLeft(null);
    if (busy) return;
    const id = setTimeout(() => (writing() ? setLeft(null) : void leave(left, true)), stays);
    return () => clearTimeout(id);
  }, [left, front, busy, stays, leave]);
  useEffect(() => {
    if (!starts) return;
    if (front) return setStarts(false);
    if (busy) return;
    const id = setTimeout(() => {
      const first = queue(store.getState().nodes)[0];
      if (first && !writing()) go(first.id);
      else setStarts(false);
    }, stays);
    return () => clearTimeout(id);
  }, [starts, front, busy, stays, go]);

  // A page Eriphe opens (node_show) comes in front, the one read stays
  // behind it; while the user writes, it waits to be asked.
  const known = useRef(open);
  useEffect(() => {
    const fresh = open.find((id) => !known.current.includes(id) && id !== talk);
    known.current = open;
    if (!fresh) return;
    if (writing()) return setBrought(fresh);
    step(store, talkTo, fresh);
  }, [open, talk]);
  useEffect(() => {
    if (!brought) return;
    const id = setInterval(() => !writing() && go(brought, true), COMES_AFTER);
    return () => clearInterval(id);
  }, [brought, go]);

  // Nothing in front: the next subject is announced, then comes; not while
  // Eriphe answers, nor while the user writes.
  const coming = !front && !held && !away && show.mode === "rest" ? waiting.find((n) => !n.attention!.later)?.id : undefined;
  useEffect(() => {
    if (!coming) return;
    const id = setInterval(() => !writing() && document.visibilityState === "visible" && go(coming), COMES_AFTER);
    return () => clearInterval(id);
  }, [coming, go]);

  const met = useRef(new Set<string>()); // the items they had in front: never announced again
  if (front && here) met.current.add(itemKey(nodes[front]));
  const cutting = front && !left ? cuts(nodes, front, met.current) : undefined;

  const put = (id: string) => void api.putOff(id).catch(() => false).then(() => leave(id, false));

  // The overview on request, and back to the subject left there.
  const overview = () => {
    if (!front) return go(open.at(-1)!, true);
    setHeld(true);
    step(store, talkTo, null);
  };

  // Eriphe's line: what it answers, else what happens now.
  const then = left ? (open.length > 1 ? open.filter((x) => x !== left).at(-1) : after?.id) : undefined;
  const says = (): string => {
    if (left) return then ? t("espace.flux.left.next", title(then)) : t("espace.flux.left");
    if (heard) return t("espace.flux.heard");
    if (brought && nodes[brought]) return t("espace.flux.brought", title(brought));
    if (cutting) return t("espace.flux.cut", title(cutting.id), cutting.attention!.why);
    if (away) return waiting.length ? t("espace.flux.return", title(waiting[0].id)) : t("espace.flux.return.none");
    if (front) return here ? here.why : nodes[front].status === "running" ? nodes[front].line || t("espace.page.running") : after ? t("espace.flux.free.next", title(after.id)) : t("espace.flux.free");
    if (coming) return t("espace.flux.coming", title(coming));
    if (open.length && nodes[open.at(-1)!]) return t("espace.flux.back", title(open.at(-1)!));
    return t(waiting.length ? "espace.flux.held" : "espace.flux.idle");
  };
  const said = says(), hot = !!cutting && cutting.attention!.weight >= 5;
  // What Eriphe says of the subject in front, or with none there, is the
  // line. Of another one, the line stays this subject's: its words come
  // above, under that subject's name, and its work is the orb's to show.
  const speaks = show.mode !== "rest" && !cutting && !brought;
  const elsewhere = speaks && !!front && show.node !== front;
  // Its answer on this subject is whole, and stays until the user moves
  // on; a click on the page puts it away, the orb brings it back.
  const answer = speaks && !!front && !elsewhere && show.mode === "answer" ? show.key : null;
  useLayoutEffect(() => {
    if (answer) unfold();
  }, [answer, unfold]);
  const answering = speaks && !elsewhere && (!answer || answer !== folded);
  // What Eriphe says of the subject in front as it comes: what it is, and
  // what it wants of the user.
  const intro = front && !answering && !left && !heard && !brought && !cutting ? here?.say : undefined;
  const other = elsewhere && show.mode !== "work" && (
    <div className="fx-other">
      {show.node && (
        <button type="button" className="orb-on" title={title(show.node)} onClick={() => go(show.node!, true)}>
          {t("espace.orb.on", title(show.node))}
        </button>
      )}
      <Words show={show} dismiss={dismiss} unfold={unfold} />
    </div>
  );
  const line = (
    <>
    {other}
    <div className={`fx-line${hot ? " hot" : ""}`}>
      <span ref={orb} className={`fx-orb${show.mode === "work" || heard ? " working" : ""}`} aria-hidden={answer ? undefined : "true"}>
        {answer && <button type="button" aria-label={t("espace.orb.last")} title={t("espace.orb.last")} aria-expanded={answering} onClick={() => setFolded(answering ? answer : null)} />}
      </span>
      {answering ? (
        <div className="fx-said">
          <Words show={show} dismiss={answer ? () => setFolded(answer) : dismiss} unfold={unfold} />
        </div>
      ) : intro ? (
        <div className="fx-said" role="status">
          <div className="orb-answer">
            <Markdown text={intro} newTab={t("espace.a2.newtab")} />
          </div>
        </div>
      ) : (
        <p className="fx-said" role="status">
          {said}
        </p>
      )}
    </div>
    {left && then && answering && (
      <button type="button" className="fx-then" onClick={() => void leave(left, true)}>
        {t("espace.flux.then", title(then))}
      </button>
    )}
    </>
  );
  const count = (
    <button type="button" className="fx-count" aria-pressed={!front} title={t("espace.flux.point")} disabled={!open.length} onClick={overview}>
      {waiting.length === 0 ? t("espace.flux.count.none") : waiting.length === 1 ? t("espace.flux.count.one") : t("espace.flux.count.many", waiting.length)}
    </button>
  );

  return (
    <main className="fx">
      <div className="fx-stage">
        {key ? (
          <>
            <div className="fx-card" ref={card} key={key} onClick={() => answer && setFolded(answer)}>
              <Page id={key} live={boot.live} talking={false} onTalk={() => undefined} onClose={() => (here ? put(key) : void leave(key, false))} onOpen={(id) => go(id, true)} flux />
            </div>
            <Near id={key} onOpen={(id) => go(id, true)} />
          </>
        ) : (
          <Overview left={away || undefined} onOpen={(id) => go(id)} />
        )}
      </div>
      <Bar boot={boot} narrow={false} line={line} count={count} />
    </main>
  );
}
