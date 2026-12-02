import { expect, test } from "./fixtures";

// Changed tools wait in « Outils à revoir » like any other item
// (tool_review.go), against the test core of TestEspaceScenario: the news
// watch's server (veille) rewords its tool after it was added and adds
// a new one that changes things and one that only reads; all are held,
// and the node made by code lists them and waits for the user (its
// bubble says « t'attend »).
// Opened: one row per change under its server's heading, the one that
// gives more power first and marked; the detail, only what changed, when
// a row is opened. One card for them all, under the page's lead, never
// on a change's row: each change a line with its box; unticked, a change
// is refused when the card's Oui accepts the others. Nothing runs past
// the page. Seeded at /e2e/review, on its own node.

test("changed tools wait in a page: one row each, one card under the lead, unticked is refused", async ({ page, request }) => {
  const problems: string[] = [];
  page.on("console", (m) => m.type() === "error" && problems.push(`console: ${m.text()}`));
  page.on("pageerror", (e) => problems.push(`page: ${e.message}`));

  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/espace");
  await expect(page.locator(".cs-bar input")).toBeVisible();

  const res = await request.post("/e2e/review");
  expect(res.ok()).toBe(true);
  const id = (await res.json()).id as string;

  // The bubble waits for the user; no message was said about it.
  const bubble = page.locator(`.gr-node[data-node="${id}"]`);
  await expect(bubble).toHaveClass(/\byours\b/);
  await expect(bubble.locator(".gr-halo")).toHaveCount(1);
  await expect(bubble.locator(".gr-label em")).toHaveCount(0);

  const pages = page.locator("article.pg");
  for (let n = await pages.count(); n > 0; n = await pages.count()) {
    await pages.first().locator(".pg-x").dispatchEvent("click");
    await expect(pages).toHaveCount(n - 1);
  }
  await bubble.locator(".gr-core").dispatchEvent("click");
  const pg = page.locator('article.pg[aria-label="Outils à revoir"]');
  await expect(pg).toBeVisible();

  // A row each, under its server: the new tool that changes things first,
  // marked; the others quiet. No text whole, no Avant.
  const rows = pg.locator(".md-item");
  await expect(rows).toHaveCount(3);
  await expect(pg.locator(".md-h")).toHaveText(["veille"]);
  await expect(rows.nth(0).locator(".md-title")).toHaveText("classer — nouvel outil · modification · plus de pouvoir");
  await expect(rows.nth(0).locator(".md-title b, .md-title strong")).toHaveText("plus de pouvoir");
  await expect(rows.nth(1).locator(".md-title")).toHaveText("guetter — description modifiée · envoi");
  await expect(rows.nth(2).locator(".md-title")).toHaveText("resumer — nouvel outil · lecture");
  await expect(pg).not.toContainText("Avant");
  await expect(pg).not.toContainText("Guette les nouvelles du métier.");

  // Opened, a row says only what changed.
  await rows.nth(1).locator(".md-title").click();
  await expect(rows.nth(1).locator(".md-detail")).toHaveText("Ajouté : « Nouveau : en envoie aussi un résumé chaque matin. »");
  await rows.nth(0).locator(".md-title").click();
  await expect(rows.nth(0).locator(".md-detail")).toContainText("Dit : « Classe chaque nouvelle");
  await rows.nth(2).locator(".md-title").click();
  await expect(rows.nth(2).locator(".md-detail")).toContainText("Dit : « Résume une nouvelle. »");
  await expect(rows.nth(2).locator(".md-detail")).toContainText("Paramètres : longueur, sujet");

  // One card, under the lead, before the changes; none on their rows.
  const card = pg.locator(".md-card .a2-proposal");
  await expect(card).toHaveCount(1);
  expect(await pg.locator(".md-card").evaluate((c) => !!(c.compareDocumentPosition(c.closest(".pg-doc")!.querySelector(".md-h")!) & Node.DOCUMENT_POSITION_FOLLOWING))).toBe(true);
  await expect(rows.locator(".a2-inline, .a2-proposal")).toHaveCount(0);
  await expect(pg.locator(".pg-foot")).toHaveCount(0);
  const boxes = card.locator(".a2-proposal-choices input[type=checkbox]");
  await expect(boxes).toHaveCount(3);
  const yes = card.locator(".a2-proposal-actions .a2-button-primary");
  await expect(yes).toHaveText("Accepter les 3");

  // Nothing runs past the page, a long word in a line opened included.
  const fits = () =>
    pg.evaluate((el) => {
      const box = el.getBoundingClientRect();
      const out = [...el.querySelectorAll<HTMLElement>(".pg-doc *")].filter((x) => x.getBoundingClientRect().right > box.right + 1);
      return { scroll: el.scrollWidth <= el.clientWidth, out: out.map((x) => x.className).slice(0, 3) };
    });
  expect(await fits()).toEqual({ scroll: true, out: [] });

  // The new reader unticked (still held: the brain's tools stay as the
  // other tests know them); a Oui accepts the two others, refuses it:
  // nothing left, the node rests.
  await card.locator(".a2-proposal-choices li").filter({ hasText: "resumer" }).locator("input").uncheck();
  await expect(yes).toHaveText("Accepter les 2");
  await yes.click();
  await expect(rows).toHaveCount(0);
  await expect(pg).toContainText("Rien à revoir.");
  await expect(pg.locator(".md-card")).toHaveCount(0);
  await expect(bubble).not.toHaveClass(/\byours\b/);
  expect(problems).toEqual([]);
});
