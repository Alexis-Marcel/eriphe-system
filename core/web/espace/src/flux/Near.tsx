import { useMemo } from "react";
import type { GraphNode } from "../data/api";
import { useGraph } from "../data/store";
import { titleOf } from "../graph/model";
import { useWords } from "../i18n";
import { around } from "./model";

// Near is where the subject in front sits, beside it: the one above it,
// those under it, those it is linked to. It answers « where am I », and
// stays still; a click opens one in front, and closing it comes back.
export function Near({ id, onOpen }: { id: string; onOpen: (id: string) => void }) {
  const { t } = useWords();
  const nodes = useGraph((s) => s.nodes);
  const a = useMemo(() => around(nodes, id), [nodes, id]);
  if (!a.up && !a.under.length && !a.linked.length) return null;
  const external = t("espace.external");
  const dot = (n: GraphNode, kind: string) => (
    <button type="button" className={`fx-near-n ${kind}${n.attention ? " yours" : n.status === "running" ? " run" : ""}`} title={titleOf(n, external)} onClick={() => onOpen(n.id)}>
      <i aria-hidden="true" />
      <span>{titleOf(n, external)}</span>
    </button>
  );
  const row = (kind: string) => (n: GraphNode) => (
    <li key={n.id} className={kind}>
      {dot(n, kind)}
    </li>
  );
  const more = (n: number, kind: string) => n > 0 && <li className={`${kind} more`}>{t("espace.flux.near.more", n)}</li>;
  return (
    <nav className="fx-near" aria-label={t("espace.flux.near")}>
      {a.up && dot(a.up, "up")}
      <div className={a.up ? "fx-near-me has-up" : "fx-near-me"}>
        <b title={titleOf(nodes[id], external)}>
          <i aria-hidden="true" />
          <span>{titleOf(nodes[id], external)}</span>
        </b>
        <ul>
          {a.under.map(row("under"))}
          {more(a.moreUnder, "under")}
          {a.linked.map(row("linked"))}
          {more(a.moreLinked, "linked")}
        </ul>
      </div>
    </nav>
  );
}
