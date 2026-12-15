import type { NodePage, PageProp } from "../data/api";
import { useWords } from "../i18n";

// Aim is where a subject goes, under its title in Flux: when it is
// finished, what comes next, who or what is awaited. They are properties
// Eriphe keeps on the node (flux-prompt.md); a subject without any shows
// nothing.
export const AIMS = ["until", "next", "waiting"] as const;

const said = (p?: PageProp) => (typeof p?.value === "string" ? p.value.trim() : "");

export function Aim({ page }: { page: NodePage }) {
  const { t } = useWords();
  const aims = AIMS.map((k) => ({ k, text: said(page.props?.find((p) => p.key === k)) })).filter((a) => a.text);
  if (!aims.length) return null;
  return (
    <dl className="fx-aim">
      {aims.map((a) => (
        <div key={a.k} className={a.k}>
          <dt>{t(`espace.flux.aim.${a.k}`)}</dt>
          <dd>{a.text}</dd>
        </div>
      ))}
    </dl>
  );
}

// withoutAims is the page for its body, its aims said in its head.
export const withoutAims = (page: NodePage): NodePage => ({ ...page, props: page.props?.filter((p) => !(AIMS as readonly string[]).includes(p.key) || !said(p)) });
