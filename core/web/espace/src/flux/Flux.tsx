import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import * as api from "../data/api";
import { closePage, openPage, step, store, talkTo, useGraph } from "../data/store";
import { useWords } from "../i18n";
import { Bar } from "../orb/Bar";
import { useOrb } from "../orb/useOrb";
import { Words } from "../orb/Words";
import { Page } from "../page/Page";
import { next, readingTime, urgent } from "./model";
import { Near } from "./Near";
import { Overview } from "./Overview";
import { Scene } from "./Scene";

// Flux, the workspace's other display (espace_mode.go): one subject at a
// time, as its scene. The scene shows, Eriphe asks: its line, beside its
// orb, says what is awaited of the user, or what it just answered; they
// talk in the bar, and there is nothing to press.
//
// The subjects are eriphe-core's, the one in front too (subjects_view.go):
// Eriphe moves on from the user's words (talk.go). The screen only brings
// the next one when none is in front: announced, then there, unless the
// user writes, asked for the overview, or comes back from an absence.
// Nothing ever takes the place of what they look at: what is urgent says so
// above Eriphe's line.
//
// A note Eriphe opens, or the user from the overview or around a subject,
// is its page, over the scene; closing it comes back to the scene. The bar
// then talks to that note.

export const COMES_AFTER = 2000; // ms between a subject's announcement and its coming

const still = () => matchMedia("(prefers-reduced-motion: reduce)").matches;

// writing tells whether the user has something begun: a message in the
// bar, a page's text being edited.
export function writing(): boolean {
  const bar = document.querySelector<HTMLInputElement>(".cs-bar input:not([type=file])");
  return !!bar?.value || !!document.activeElement?.closest(".cm-editor, textarea");
}

// fromOrb is the move that brings an element out of the orb.
function fromOrb(el: Element, orb: Element | null): string {
  const a = el.getBoundingClientRect(), o = orb?.getBoundingClientRect();
  return o ? `translate(${o.x + o.width / 2 - a.x - a.width / 2}px, ${o.y + o.height / 2 - a.y - a.height / 2}px) scale(0.3)` : "none";
}

export function Flux({ boot, narrow }: { boot: api.Boot; narrow: boolean }) {
  const { t } = useWords();
  const nodes = useGraph((s) => s.nodes);
  const talk = useGraph((s) => s.talk);
  const x = useGraph((s) => s.subjects);
  const last = useGraph((s) => s.last);
  const { show, dismiss, unfold } = useOrb();
  const [entered, setEntered] = useState(false); // the graph's open page is not Flux's
  const [held, setHeld] = useState(false); // the overview, asked for: nothing comes by itself
  const [away, setAway] = useState(""); // back from an absence: when they left, until they go on
  const [folded, setFolded] = useState<string | null>(null); // the answer put away, by its key
  const [read, setRead] = useState<string | null>(null); // the answer there was time to read
  const card = useRef<HTMLDivElement>(null);
  const orb = useRef<HTMLSpanElement>(null);

  const front = x?.front;
  const page = entered && talk && nodes[talk] ? talk : null;
  const coming = next(x), hot = urgent(x);
  const waiting = [...(front ? [{ id: front.subject, title: front.title, awaits: front.awaits, weight: 0, ready: true }] : []), ...(x?.next ?? [])];

  useEffect(() => {
    step(store, talkTo, null);
    setEntered(true);
  }, []);

  // A note Eriphe shows comes over the scene.
  const known = useRef(last?.seq);
  useEffect(() => {
    if (!last || last.seq === known.current) return;
    known.current = last.seq;
    step(store, openPage, last.node, true);
  }, [last]);
  const open = useCallback((id: string) => step(store, openPage, id, true), []);
  const close = (id: string) => {
    step(store, closePage, id);
    step(store, talkTo, null);
  };

  // Back after an absence, the overview first, with what moved meanwhile:
  // nothing comes before they say so. Asked as the page opens, and as they
  // come back to it.
  useEffect(() => {
    if (!boot.live) return;
    const ask = () =>
      document.visibilityState === "visible" &&
      void api.cameBack().then(
        (at) => at && setAway(at),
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
  const back = useCallback(() => {
    if (!away) return;
    void api.sawBack(away).catch(() => undefined);
    setAway("");
  }, [away]);

  // bring puts a subject in front, 0 for none; what Eriphe said before is
  // put away, so that its line says what this one wants.
  const said = show.mode === "answer" ? show.key : null;
  const bring = useCallback(
    (id: number) => {
      setHeld(id === 0);
      setFolded(said);
      if (id) back();
      void api.bringSubject(id).catch(() => undefined);
    },
    [said, back],
  );
  // Eriphe brought one: they went on.
  const was = useRef<number>(undefined); // none known yet: the one there as the page opens is no news
  useEffect(() => {
    if (!x) return;
    if (front && front.subject !== was.current && was.current !== undefined) back();
    was.current = front?.subject ?? 0;
    if (front) setHeld(false);
  }, [!x, front?.subject]); // eslint-disable-line react-hooks/exhaustive-deps

  // An answer is read before a subject comes by itself.
  const words = show.words?.full ?? show.words?.text ?? "";
  useEffect(() => {
    if (!said) return;
    const id = setTimeout(() => setRead(said), readingTime(words));
    return () => clearTimeout(id);
  }, [said, words]);
  const quiet = show.mode !== "work" && (!said || said === read || said === folded);
  const comes = !front && !held && !away && !page && quiet ? coming?.id : undefined;
  useEffect(() => {
    if (!comes) return;
    const id = setInterval(() => !writing() && document.visibilityState === "visible" && bring(comes), COMES_AFTER);
    return () => clearInterval(id);
  }, [comes, bring]);

  // What comes, comes out of the orb.
  const key = page ?? (front && !away ? `s${front.subject}` : null);
  useLayoutEffect(() => {
    const el = card.current;
    if (!key || !el || still()) return;
    el.animate([{ transform: fromOrb(el, orb.current), opacity: 0 }, { opacity: 1, offset: 0.6 }, { transform: "none", opacity: 1 }], { duration: 460, easing: "cubic-bezier(.22,.8,.25,1)" });
  }, [key]);

  // The overview on request, and back to the subject left there.
  const left = useRef(0);
  const overview = () => {
    if (page) return close(page);
    if (away) return back();
    if (front) {
      left.current = front.subject;
      return bring(0);
    }
    const to = x?.next.find((s) => s.id === left.current) ?? x?.next[0];
    if (to) bring(to.id);
  };

  // Eriphe's line: what it answers, else what it awaits, else what comes.
  const line = (): string => {
    if (away) return waiting.length ? t("espace.flux.return", waiting[0].title) : t("espace.flux.return.none");
    if (front) return front.awaits || front.title;
    if (comes) return t("espace.flux.coming", coming!.title);
    return t(x?.next.length ? "espace.flux.held" : "espace.flux.idle");
  };
  const answering = show.mode !== "rest" && !(said && said === folded);
  useLayoutEffect(() => {
    if (said) unfold(); // whole, until the user moves on
  }, [said, unfold]);
  const says = (
    <>
      {hot && (
        <p className="fx-hot" role="alert">
          {hot.awaits ? t("espace.flux.cut", hot.title, hot.awaits) : hot.title}
        </p>
      )}
      <div className="fx-line">
        <span ref={orb} className={`fx-orb${show.mode === "work" ? " working" : ""}`} aria-hidden={said ? undefined : "true"}>
          {said && <button type="button" aria-label={t("espace.orb.last")} title={t("espace.orb.last")} aria-expanded={answering} onClick={() => setFolded(answering ? said : null)} />}
        </span>
        {answering ? (
          <div className="fx-said">
            <Words show={show} dismiss={said ? () => setFolded(said) : dismiss} unfold={unfold} />
          </div>
        ) : (
          <p className="fx-said" role="status">
            {line()}
          </p>
        )}
      </div>
    </>
  );
  const count = (
    <button type="button" className="fx-count" aria-pressed={!key} title={t("espace.flux.point")} disabled={!key && !waiting.length} onClick={overview}>
      {waiting.length === 0 ? t("espace.flux.count.none") : waiting.length === 1 ? t("espace.flux.count.one") : t("espace.flux.count.many", waiting.length)}
    </button>
  );
  const near = page ?? front?.node;

  return (
    <main className="fx">
      <div className="fx-stage">
        {key ? (
          <>
            <div className="fx-card" ref={card} key={key} onClick={() => said && setFolded(said)}>
              {page ? (
                <Page id={page} live={boot.live} talking={false} onTalk={() => undefined} onClose={() => close(page)} onOpen={open} />
              ) : (
                <Scene x={front!} onOpen={open} />
              )}
            </div>
            {near && nodes[near] && <Near id={near} onOpen={open} />}
          </>
        ) : (
          <Overview left={away || undefined} waiting={waiting} onBring={bring} onOpen={open} />
        )}
      </div>
      <Bar boot={boot} narrow={narrow} line={says} count={count} subject={page || away ? undefined : front?.subject} cards={x?.cards ?? []} />
    </main>
  );
}
