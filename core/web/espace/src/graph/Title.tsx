import { useWords } from "../i18n";

// MaintainedMark is the sign of a node a skill maintains, the same words
// everywhere: ∞ beside its title (its page, its row on a phone); on its
// bubble, the satellite that orbits it, whose words are its core's
// tooltip. by: the skills that maintain it.
export function MaintainedMark({ by }: { by: string[] }) {
  const { t } = useWords();
  const why = t("espace.maintained", by.join(", "));
  return (
    <span className="pg-maintained" role="img" aria-label={why} title={why}>
      ∞
    </span>
  );
}

// UnaskedMark is the sign of a node the user did not ask for: a skill or
// an event opened it. Their own nodes have none. A small ↯ after its
// title, on its bubble and in its page's header; its words say why (a tooltip, and a screen reader's), its
// page's ⋯ menu who opened it.
export function UnaskedMark() {
  const { t } = useWords();
  const why = t("espace.unasked.why");
  return (
    <span className="unasked-mark" role="img" aria-label={why} title={why}>
      ↯
    </span>
  );
}
