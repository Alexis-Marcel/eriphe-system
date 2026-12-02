import type { Page } from "@playwright/test";
import { expect, test } from "./fixtures";
import { rest } from "./rest";

// A call to approve, asked in conversation, against the test core of
// TestEspaceScenario: a page of the mailbox (its mails as references,
// /e2e/courrier) is open, alone; the user talks to it (a click in it)
// and says « supprime ces 2 » in the bar; the scripted brain calls
// mail/trash on two of its mails. The card says what it does to which
// items in plain words, once, at the page's foot: never on the rows it
// acts on (a button on a row acts on that row alone); its exact call is
// behind one « détails ». Oui: the call runs once, and Eriphe says so.

test("a call to approve says what it does to which items, once at the page's foot", async ({ page, request }) => {
  const problems: string[] = [];
  page.on("console", (m) => m.type() === "error" && problems.push(`console: ${m.text()}`));
  page.on("pageerror", (e) => problems.push(`page: ${e.message}`));

  await page.goto("/espace");
  const input = page.locator(".cs-bar input");
  await expect(input).toBeVisible();

  const seeded = await request.post("/e2e/courrier");
  expect(seeded.ok(), await seeded.text()).toBe(true);
  const id = (await seeded.json()).id as string;
  const pg = page.locator('article.pg[aria-label="Courrier"]');
  await expect(pg).toBeVisible();
  const rows = pg.locator(".md-item");
  await expect(rows).toHaveCount(4);

  // Said in the bar to the page: the brain calls trash on two of its mails.
  await pg.locator(".md-p").first().click();
  await input.fill("supprime ces 2");
  await input.press("Enter");
  const card = pg.locator(".pg-foot .a2-proposal");
  await expect(card).toHaveCount(1);
  await shots(page, "1-card-at-foot");

  // One card, in plain words, at the foot; none on the rows.
  await expect(card.locator(".a2-proposal-text")).toHaveText("Mettre 2 mails à la corbeille · compte perso");
  await expect(card.locator(".a2-proposal-actions .a2-button-primary")).toHaveText("Mettre les 2");
  await expect(rows.locator(".a2-inline, .a2-proposal")).toHaveCount(0);
  // On a narrow screen, the orb's words stay whole on it: beside the page
  // where there is room for them, else as the bar's line (no free spot
  // left by where the graph put the page).
  const wide = page.viewportSize()!;
  await page.setViewportSize({ width: 1000, height: wide.height });
  await rest(page);
  const words = page.locator(".orb-say.on, .orb-line");
  await expect(words).toContainText("Je les mets à la corbeille dès que tu dis oui.");
  await expect
    .poll(async () => {
      const b = await words.boundingBox();
      return !!b && b.x >= 0 && b.x + b.width <= 1000 && b.y >= 0 && b.y + b.height <= wide.height;
    })
    .toBe(true);
  await shots(page, "4-narrow");
  await page.setViewportSize(wide);

  // The card as eriphe-core reads it: what it does, to which mails by
  // their titles, the account apart; its exact call under its one
  // « détails »; no line of what Oui does.
  const ref = ((await (await page.request.get(`/api/nodes/${id}`)).json()).cards as { ref: string }[])[0]?.ref;
  expect(ref).toMatch(/^calls:\d+$/);
  const view = await (await page.request.get(`/api/proposals/${ref}`)).json();
  expect(view.text).toBe("Mettre 2 mails à la corbeille");
  expect(view.context).toBe("compte perso");
  expect(view.summary).toEqual(["« Votre colis est arrivé » · Relais <relais@example.org> ⚠", "« Colis en point relais » · Relais <relais@example.org> ⚠"]);
  // Its Détails say no id nor account (its words and the quiet account
  // say them): only its exact call, one click further.
  expect(view.fields).toEqual([{ name: "mail/trash", value: 'account : perso\nids : ["c2","c4"]', detail: true, raw: true }]);
  expect(view.yes ?? "").toBe("");

  // Oui: the call runs once.
  await card.locator(".a2-proposal-actions .a2-button-primary").click();
  await expect.poll(async () => (await (await request.get("/e2e/tools")).json()).trashed).toContain("perso:c2,c4");
  await expect(pg.locator(".pg-foot")).toHaveCount(0);
  // The yes is the user talking to Eriphe: what Eriphe says of it then
  // answers them, and the orb says it, beside the page.
  await expect(page.locator(".orb-say.on, .orb-line")).toContainText("C'est fait : les 2 mails sont à la corbeille.");
  await shots(page, "3-done");
  expect(problems).toEqual([]);
});

// shots saves the screen in both themes when SHOTS names a folder.
async function shots(page: Page, name: string) {
  const dir = process.env.SHOTS;
  if (!dir) return;
  await rest(page);
  for (const theme of ["light", "dark"]) {
    await page.evaluate((th) => (document.documentElement.dataset.theme = th), theme);
    await page.waitForTimeout(400); // its colours settled
    await page.screenshot({ path: `${dir}/${name}-${theme}.png` });
  }
  await page.evaluate(() => delete document.documentElement.dataset.theme);
}
