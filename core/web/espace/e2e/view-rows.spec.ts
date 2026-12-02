import { expect, test } from "./fixtures";

// Each call its one card, against the test core of TestEspaceScenario: a
// node whose page references four faked mails ([subject][b1], with
// [b1]: mail:b1), one row each; the brain's three calls, each on one item
// and each a card of its own (each moves to another folder). Code places
// none on a row: the three wait once at the page's foot, and nothing else
// says yes (no box, no bar). A click on a row opens the mail below it,
// read by eriphe-core with the server's read tool (item_open.go). Seeded
// at /e2e/rows, on its own node.

test("three calls, three cards at the foot, none on a row; a row opens its mail", async ({ page, request }) => {
  const problems: string[] = [];
  page.on("console", (m) => m.type() === "error" && problems.push(`console: ${m.text()}`));
  page.on("pageerror", (e) => problems.push(`page: ${e.message}`));

  await page.goto("/espace");
  await expect(page.locator(".cs-bar input")).toBeVisible();

  const seeded = await request.post("/e2e/rows");
  expect(seeded.ok(), await seeded.text()).toBe(true);
  const pg = page.locator('article.pg[aria-label="Tri de la boîte"]');
  await expect(pg).toBeVisible();
  const rows = pg.locator(".md-item");
  await expect(rows).toHaveCount(4);
  const row = (title: string) => rows.filter({ hasText: title });

  // Three cards at the foot, one Oui each; no row says yes.
  const cards = pg.locator(".pg-foot .a2-proposal");
  await expect(cards).toHaveCount(3);
  await expect(rows.locator(".a2-inline, .a2-proposal")).toHaveCount(0);
  const card = (title: string) => cards.filter({ hasText: title });
  for (const title of ["Facture d'octobre", "Lettre d'information", "Réunion de lundi"]) {
    await expect(card(title)).toHaveCount(1);
  }
  // Nothing else on the page says yes: no box, no bar of actions.
  await expect(pg.locator("input[type=checkbox], [role=toolbar]")).toHaveCount(0);

  // A click on a row opens its mail below it, as the server reads it; no
  // card comes with it.
  await row("Promotion de la semaine").locator(".md-row").click();
  await expect(row("Promotion de la semaine").locator(".md-opened .a2-read-title")).toHaveText("Promotion de la semaine");
  await expect.poll(async () => (await (await request.get("/e2e/tools")).json()).read).toContain("b4");
  await row("Promotion de la semaine").locator(".md-row").click();
  await expect(row("Promotion de la semaine").locator(".md-opened")).toHaveCount(0);

  // Each Oui runs its own call only; its card leaves.
  const mine = async () => ((await (await request.get("/e2e/tools")).json()).moved as string[][]).filter((ids) => ids.some((id) => /^b\d$/.test(id)));
  const yes = (title: string) => card(title).locator(".a2-proposal-actions .a2-button-primary");
  await yes("Lettre d'information").click();
  await expect.poll(mine).toEqual([["b2"]]);
  await expect(cards).toHaveCount(2);
  await yes("Facture d'octobre").click();
  await expect.poll(mine).toEqual([["b2"], ["b1"]]);
  await yes("Réunion de lundi").click();
  await expect.poll(mine).toEqual([["b2"], ["b1"], ["b3"]]);
  await expect(pg.locator(".pg-foot")).toHaveCount(0);
  expect(problems).toEqual([]);
});
