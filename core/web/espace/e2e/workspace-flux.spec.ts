import type { Page } from "@playwright/test";
import { expect, test } from "./fixtures";

// Flux, the workspace's other display (src/flux/), against the test core of
// TestEspaceScenario: three subjects wait (/e2e/flux). It is chosen in the
// settings and left there; meanwhile the subjects come one at a time. Its
// nodes stay on the test core's graph: named to play last, after the specs
// that measure where the bubbles are.

const front = (page: Page) => page.locator(".fx-card article.pg");
const line = (page: Page) => page.locator(".fx-line");
const say = async (page: Page, text: string) => {
  const input = page.locator(".cs-bar input:not([type=file])");
  await input.fill(text);
  await input.press("Enter");
};
const errors = (page: Page) => {
  const out: string[] = [];
  page.on("console", (m) => m.type() === "error" && out.push(`console: ${m.text()}`));
  page.on("pageerror", (e) => out.push(`page: ${e.message}`));
  return out;
};
const choose = async (page: Page, name: "Graphe" | "Flux") => {
  await page.getByRole("button", { name: "Réglages" }).click();
  const kept = page.waitForResponse((r) => r.url().endsWith("/api/espace/mode"));
  await page.getByRole("radio", { name: new RegExp(`^${name}`) }).check();
  expect((await kept).status()).toBe(204);
  await page.getByRole("button", { name: "Réglages" }).click();
};

test.afterEach(async ({ request }) => {
  expect((await request.post("/e2e/flux/end")).ok()).toBe(true);
});

test("flux: subjects come one at a time, each until it is answered, and the graph is a click away", async ({ page, request }) => {
  const problems = errors(page);
  expect((await request.post("/e2e/flux")).ok()).toBe(true);
  await page.goto("/espace");
  await expect(page.locator(".gr-viewport")).toBeVisible(); // the graph, until the user chooses
  await choose(page, "Flux");
  await expect(page.locator(".gr-viewport")).toHaveCount(0);

  // The overview, then the heaviest comes by itself, with why.
  await expect(front(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  await expect(line(page)).toContainText("Sam attend le devis avant ce soir.");
  await expect(page.locator(".fx-count")).toHaveText("3 t'attendent");

  // Where it goes, in its head and only there.
  await expect(front(page).locator(".fx-aim")).toContainText("Fini quand");
  await expect(front(page).locator(".fx-aim")).toContainText("la réponse de Sam");
  await expect(front(page).locator(".pg-props")).toHaveText("clientNova");

  // Reading it is no answer: it waits still, kept or reloaded.
  await page.waitForTimeout(1200);
  await page.reload();
  await expect(front(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  await expect(page.locator(".fx-count")).toHaveText("3 t'attendent");

  // No button to move on: a question keeps it, Eriphe answers on it.
  await expect(line(page).getByRole("button")).toHaveCount(0);
  await say(page, "Pourquoi ce prix ?");
  // Its answer is whole over the bar, and the page gives it the room.
  const answer = line(page).locator(".orb-answer"), orb = line(page).getByRole("button", { name: "Revoir la dernière réponse" });
  await expect(answer).toContainText("une dernière phrase, tout au bout.");
  await expect(line(page).getByRole("button", { name: "Voir plus" })).toHaveCount(0);
  const [a, b] = [(await front(page).boundingBox())!, (await line(page).boundingBox())!];
  expect(a.y + a.height).toBeLessThanOrEqual(b.y);
  if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/line1440.png` });
  // A click on the page puts it away, the orb brings it back.
  await front(page).getByText("Le devis fait 2 400 €.").click();
  await expect(answer).toHaveCount(0);
  await expect(line(page)).toContainText("Sam attend le devis avant ce soir.");
  await orb.click();
  await expect(answer).toContainText("une dernière phrase, tout au bout.");
  await page.waitForTimeout(2000);
  await expect(front(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  await expect(page.locator(".fx-count")).toHaveText("3 t'attendent");

  // Answered, it goes, and the next comes: who waited the longest.
  await front(page).getByRole("button", { name: "Envoie-le" }).click();
  // Eriphe's answer first, on the quote, with what comes next.
  await expect(line(page)).toContainText("C'est parti : j'envoie le devis à Sam.");
  await expect(page.locator(".fx-then")).toHaveText("Ensuite : « Article sur les agents »");
  await expect(front(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/then.png` });
  await expect(front(page)).toHaveAttribute("aria-label", "Article sur les agents");
  await expect(page.locator(".fx-other")).toHaveCount(0);
  await expect(line(page)).toContainText("L'article attend ton choix de version.");
  await expect(page.locator(".fx-count")).toHaveText("2 t'attendent");

  // What is around it; one of them opens over it, and closing it comes back.
  const near = page.locator(".fx-near");
  await expect(near).toContainText("Écriture");
  await near.getByRole("button", { name: "Sources de l'article" }).click();
  await expect(front(page)).toHaveAttribute("aria-label", "Sources de l'article");
  await front(page).getByRole("button", { name: "Fermer cette page" }).click();
  await expect(front(page)).toHaveAttribute("aria-label", "Article sur les agents");

  // Put off, it comes after the rest; seen, the other leaves the queue.
  await say(page, "Plus tard.");
  await expect(front(page)).toHaveAttribute("aria-label", "Voyage à Lisbonne");
  // It comes with what Eriphe wants of them, whole.
  await expect(line(page).locator(".orb-answer strong")).toHaveText("Lisbonne");
  await expect(line(page)).toContainText("Dis-moi lequel je prends.");
  if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/says.png` });
  // A long page: its question and its answers are in sight without a scroll.
  await expect(front(page).getByText("Je prends celui du matin ?")).toBeInViewport({ ratio: 1 });
  await expect(front(page).getByRole("button", { name: "Oui, celui-là" })).toBeInViewport({ ratio: 1 });
  await say(page, "C'est bon pour moi.");
  await expect(front(page)).toHaveAttribute("aria-label", "Article sur les agents");
  await expect(page.locator(".fx-count")).toHaveText("1 t'attend");

  // The overview on request, and back.
  await page.locator(".fx-count").click();
  await expect(page.locator(".fx-point")).toContainText("Un sujet t'attend.");
  await page.locator(".fx-count").click();
  await expect(front(page)).toHaveAttribute("aria-label", "Article sur les agents");

  // Alone and put off, it does not come back by itself.
  await say(page, "Plus tard.");
  await expect(page.locator(".fx-point")).toBeVisible();
  await page.waitForTimeout(2600);
  await expect(front(page)).toHaveCount(0);

  await choose(page, "Graphe");
  await expect(page.locator(".gr-viewport")).toBeVisible();
  expect(problems).toEqual([]);
});

test("flux: what is urgent speaks, and never takes the place of what is read", async ({ page, request }) => {
  const problems = errors(page);
  await request.post("/e2e/flux");
  await page.goto("/espace");
  await choose(page, "Flux");
  await expect(front(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  expect((await request.post("/e2e/flux/urgent")).ok()).toBe(true);
  await expect(line(page)).toContainText("Site de Nova : Le site ne répond plus.");
  await page.waitForTimeout(2600);
  await expect(front(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  await say(page, "Montre.");
  await expect(front(page)).toHaveAttribute("aria-label", "Site de Nova");
  await say(page, "C'est bon pour moi.");
  await expect(front(page)).toHaveAttribute("aria-label", "Devis pour Nova"); // where they were
  expect(problems).toEqual([]);
});

test("flux: nothing comes while the user writes", async ({ page, request }) => {
  await page.goto("/espace");
  await request.post("/e2e/flux");
  await choose(page, "Flux");
  const input = page.locator(".cs-bar input:not([type=file])");
  await input.fill("Je pensais à");
  await page.waitForTimeout(3000);
  await expect(front(page)).toHaveCount(0);
  await input.fill("");
  await expect(front(page)).toHaveAttribute("aria-label", "Devis pour Nova");
});

test("flux: what Eriphe says of the subject before never takes the line of the one in front", async ({ page, request }) => {
  const problems = errors(page);
  await request.post("/e2e/flux");
  await page.goto("/espace");
  await choose(page, "Flux");
  await expect(front(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  // Eriphe is held at work on the quote; meanwhile the user goes on.
  const input = page.locator(".cs-bar input:not([type=file])");
  await input.fill("Prends ton temps.");
  await input.press("Enter");
  await expect(page.locator(".fx-orb")).toHaveClass(/working/);
  await page.locator(".fx-count").click();
  await page.locator(".fx-point").getByRole("button", { name: "Article sur les agents" }).click();
  await expect(front(page)).toHaveAttribute("aria-label", "Article sur les agents");
  await expect(page.locator(".fx-orb")).toHaveClass(/working/);
  await expect(line(page).locator(".fx-said")).toHaveText("L'article attend ton choix de version.");
  // Its answer comes: said apart, under the quote's name.
  expect((await request.post("/e2e/finish/hold")).ok()).toBe(true);
  await expect(page.locator(".fx-other")).toContainText("Devis pour Nova");
  await expect(line(page).locator(".fx-said")).toHaveText("L'article attend ton choix de version.");

  // Closed while it waits, a subject is put off: it does not come back alone.
  // The quote comes first: they went on, but nothing settled it.
  await front(page).getByRole("button", { name: "Fermer cette page" }).click();
  await expect(front(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  await say(page, "C'est bon pour moi.");
  await expect(front(page)).toHaveAttribute("aria-label", "Voyage à Lisbonne");
  await say(page, "C'est bon pour moi.");
  await expect(front(page)).toHaveAttribute("aria-label", "Article sur les agents");
  await front(page).getByRole("button", { name: "Fermer cette page" }).click();
  await page.waitForTimeout(2600);
  await expect(front(page)).toHaveCount(0);
  expect(problems).toEqual([]);
});

test("flux: back from an absence, what moved first, and nothing comes before the user says so", async ({ page, request }) => {
  const problems = errors(page);
  await request.post("/e2e/flux");
  await page.goto("/espace");
  await choose(page, "Flux");
  await expect(front(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  // The core says they left two hours ago, until they saw it.
  let left = new Date(Date.now() - 2 * 3600_000).toISOString();
  await page.route("**/api/espace/back", async (route) => {
    if (route.request().method() === "PUT") {
      left = "";
      return route.fulfill({ status: 204 });
    }
    return route.fulfill({ json: left ? { left } : {} });
  });
  await page.reload();
  const point = page.locator(".fx-point");
  await expect(point).toContainText("Depuis ton départ");
  await expect(point).toContainText("Sources de l'article"); // written meanwhile, and waits for no one
  await expect(line(page)).toContainText("Te revoilà.");
  await page.waitForTimeout(2600);
  await expect(front(page)).toHaveCount(0);
  await say(page, "On y va.");
  await expect(front(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  await expect.poll(() => left).toBe("");
  expect(problems).toEqual([]);
});
