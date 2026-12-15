import { useCallback, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import * as api from "../data/api";
import { closePage, openPage, step, store, talkTo, useGraph } from "../data/store";
import { titleOf } from "../graph/model";
import { useWords } from "../i18n";
import { Bar } from "../orb/Bar";
import { useOrb } from "../orb/useOrb";
import { Words } from "../orb/Words";
import { Page } from "../page/Page";
import { cuts, itemKey, next, queue } from "./model";
import { Near } from "./Near";
import { Overview } from "./Overview";

// Flux, the workspace's other display (espace_mode.go): one subject at a
// time, brought to the user from the attention queue. The same pages, the
// same bar; only how they come changes.
//
// The subject in front is the page the bar talks to (the store's talk);
// the pages open behind it are those the user came from, and closing it
// comes back to them; one that waits, closed, is put off. The user answers (an ask: link, its card), and the
// subject goes to Eriphe's orb: a moment later, in which they may stay,
// the next one comes. Nothing ever takes the place of what they read: what
// is heavier says so in Eriphe's line, once. With nothing in front, the
// overview, until the next subject is ready: it is announced, then comes,
// unless the user writes, says not now, or put it off.

export const LEAVES_AFTER = 1600; // ms the user has to stay on what they answered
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
  const [point, setPoint] = useState(false); // the overview, over the subject in front
  const [left, setLeft] = useState<string | null>(null); // the subject just answered, about to go
  const [held, setHeld] = useState(false); // « not now »: nothing comes by itself
  const [told, setTold] = useState<ReadonlySet<string>>(new Set()); // the items that spoke and were put aside
  const [brought, setBrought] = useState<string | null>(null); // a page Eriphe opened while the user wrote
  const [away, setAway] = useState(""); // back from an absence: when they left, until they go on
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
          setAway(at);
          setPoint(true);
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
    if (!away || point) return;
    void api.sawBack(away).catch(() => undefined);
    setAway("");
  }, [away, point]);

  const go = useCallback((id: string, behind = false) => {
    setPoint(false);
    setLeft(null);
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
  const key = point ? null : front;
  useLayoutEffect(() => {
    const el = card.current;
    if (!key || !el || still()) return;
    el.animate([{ transform: toOrb(el, orb.current, 0.3), opacity: 0 }, { opacity: 1, offset: 0.6 }, { transform: "none", opacity: 1 }], { duration: 460, easing: "cubic-bezier(.22,.8,.25,1)" });
  }, [key]);

  // Answered: an ask: link says it (onAsked); a card, when it was what
  // waited on the subject in front and nothing waits there any more.
  const was = useRef<{ id: string | null; act: boolean }>({ id: null, act: false });
  useEffect(() => {
    if (was.current.id === front && was.current.act && front && !here) setLeft(front);
    was.current = { id: front, act: !!here?.act };
  }, [front, here]);
  useEffect(() => {
    if (!left) return;
    if (left !== front) return setLeft(null);
    const id = setTimeout(() => (writing() ? setLeft(null) : void leave(left, true)), LEAVES_AFTER);
    return () => clearTimeout(id);
  }, [left, front, leave]);

  // A page Eriphe opens (node_show) comes in front, the one read stays
  // behind it; while the user writes, it waits to be asked.
  const known = useRef(open);
  useEffect(() => {
    const fresh = open.find((id) => !known.current.includes(id) && id !== talk);
    known.current = open;
    if (!fresh) return;
    if (writing()) return setBrought(fresh);
    setPoint(false);
    step(store, talkTo, fresh);
  }, [open, talk]);

  // Nothing in front: the next subject is announced, then comes; not while
  // Eriphe answers, nor while the user writes.
  const coming = !front && !held && !away && show.mode === "rest" ? waiting.find((n) => !n.attention!.later)?.id : undefined;
  useEffect(() => {
    if (!coming) return;
    const id = setInterval(() => !writing() && document.visibilityState === "visible" && go(coming), COMES_AFTER);
    return () => clearInterval(id);
  }, [coming, go]);

  const cut = front && !left ? cuts(nodes, front) : undefined;
  const cutting = cut && !told.has(itemKey(cut)) ? cut : undefined;

  const put = (id: string, how: "seen" | "later") => void api.attend(id, how).catch(() => false).then(() => leave(id, false));

  // Eriphe's line: what it answers, else what happens now, with what the
  // user may say to it.
  const act = (label: string, f: () => void, primary = false) => (
    <button key={label} type="button" className={primary ? "btn primary" : "btn"} onClick={f}>
      {label}
    </button>
  );
  const nextUp = after && act(t("espace.flux.next"), () => front && void leave(front, false), true);
  let said: ReactNode = null, acts: ReactNode[] = [], hot = false;
  if (left) {
    const n = open.length > 1 ? open.filter((x) => x !== left).at(-1) : after?.id;
    said = n ? t("espace.flux.left.next", title(n)) : t("espace.flux.left");
    acts = [act(t("espace.flux.stay"), () => setLeft(null))];
  } else if (brought && nodes[brought]) {
    said = t("espace.flux.brought", title(brought));
    acts = [act(t("espace.flux.show"), () => go(brought, true), true), act(t("espace.flux.after"), () => setBrought(null))];
  } else if (cutting) {
    hot = cutting.attention!.weight >= 5;
    said = t("espace.flux.cut", title(cutting.id), cutting.attention!.why);
    acts = [act(t("espace.flux.show"), () => go(cutting.id, true), true), act(t("espace.flux.after"), () => setTold(new Set(told).add(itemKey(cutting))))];
  } else if (away) {
    const first = waiting[0] && waiting[0].id !== front ? waiting[0] : undefined;
    const to = front ?? first?.id;
    said = to ? t("espace.flux.return", title(first?.id ?? to)) : t("espace.flux.return.none");
    acts = [act(t("espace.flux.go"), () => (first ? go(first.id) : setPoint(false)), true), front && first && act(t("espace.flux.resume"), () => setPoint(false))];
  } else if (point && front) {
    said = t("espace.flux.back", title(front));
    acts = [act(t("espace.flux.resume"), () => setPoint(false), true)];
  } else if (front) {
    said = here ? here.why : nodes[front].status === "running" ? nodes[front].line || t("espace.page.running") : after ? t("espace.flux.free.next", title(after.id)) : t("espace.flux.free");
    acts = here ? [!here.act && act(t("espace.flux.seen"), () => put(front, "seen")), act(t("espace.flux.after"), () => put(front, "later"))] : [nextUp];
  } else if (coming) {
    said = t("espace.flux.coming", title(coming));
    acts = [act(t("espace.flux.notnow"), () => setHeld(true))];
  } else if (waiting.length) {
    said = t("espace.flux.held");
    acts = [act(t("espace.flux.go"), () => go(waiting[0].id), true)];
  } else {
    said = t("espace.flux.idle");
  }
  // What Eriphe says of the subject in front, or with none there, is the
  // line. Of another one, the line stays this subject's: its words come
  // above, under that subject's name, and its work is the orb's to show.
  const speaks = show.mode !== "rest" && !cutting && !left && !brought;
  const elsewhere = speaks && !!front && show.node !== front;
  const answering = speaks && !elsewhere;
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
      <span ref={orb} className={`fx-orb${show.mode === "work" ? " working" : ""}`} aria-hidden="true" />
      {answering ? (
        <div className="fx-said">
          <Words show={show} dismiss={dismiss} unfold={unfold} />
        </div>
      ) : (
        <p className="fx-said" role="status">
          {said}
        </p>
      )}
      <span className="fx-acts">{acts}</span>
    </div>
    </>
  );
  const count = (
    <button type="button" className="fx-count" aria-pressed={point || !front} title={t("espace.flux.point")} disabled={!front} onClick={() => setPoint(!point)}>
      {waiting.length === 0 ? t("espace.flux.count.none") : waiting.length === 1 ? t("espace.flux.count.one") : t("espace.flux.count.many", waiting.length)}
    </button>
  );

  return (
    <main className="fx">
      <div className="fx-stage">
        {key ? (
          <>
            <div className="fx-card" ref={card} key={key}>
              <Page id={key} live={boot.live} talking={false} onTalk={() => undefined} onClose={() => (here ? put(key, "later") : void leave(key, false))} onOpen={(id) => go(id, true)} onAsked={() => setLeft(key)} />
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
