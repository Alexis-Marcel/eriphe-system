import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Markdown } from "../a2ui/markdown";
import * as api from "../data/api";
import { useGraph } from "../data/store";
import { useWords } from "../i18n";

// The exchange about the subject in front, whole, in the room beside its
// page (node_talk.go). Where there is no such room (useRoom), Eriphe's
// line says its answer, whole too.

const ROOM = "(min-width: 1260px)";

export function useRoom(): boolean {
  const [room, setRoom] = useState(() => matchMedia(ROOM).matches);
  useEffect(() => {
    const m = matchMedia(ROOM), f = () => setRoom(m.matches);
    m.addEventListener("change", f);
    return () => m.removeEventListener("change", f);
  }, []);
  return room;
}

// useTalk is what was said on a node lately, read again when Eriphe reads a
// message or answers.
export function useTalk(id: string | null, live: boolean): api.TalkLine[] {
  const asked = useGraph((s) => s.orb?.asked);
  const answer = useGraph((s) => s.orb?.answer?.seq);
  const [read, setRead] = useState<{ id: string; lines: api.TalkLine[] } | null>(null);
  useEffect(() => {
    if (!id || !live) return;
    let on = true;
    void api.nodeTalk(id).then((lines) => on && setRead({ id, lines }), () => undefined);
    return () => {
      on = false;
    };
  }, [id, live, asked, answer]);
  return read && read.id === id ? read.lines : [];
}

export function Talk({ lines, draft }: { lines: api.TalkLine[]; draft?: string }) {
  const { t } = useWords();
  const box = useRef<HTMLElement>(null);
  const last = lines.at(-1);
  // The last words in sight: an answer longer than the column, from its
  // start.
  useLayoutEffect(() => {
    const el = box.current, li = el?.querySelector<HTMLElement>("li:last-of-type");
    if (el && li) el.scrollTop = Math.min(li.offsetTop - 8, el.scrollHeight);
  }, [last?.seq]);
  return (
    <section className="fx-talk" ref={box} tabIndex={0} aria-label={t("espace.flux.talk")}>
      <ol>
        {lines.map((l) => (
          <li key={l.seq} className={l.mine ? "mine" : undefined}>
            {l.mine ? <p>{l.text}</p> : <Markdown text={l.text} newTab={t("espace.a2.newtab")} />}
          </li>
        ))}
      </ol>
      {draft && <p className="fx-talk-draft">{draft}</p>}
    </section>
  );
}
