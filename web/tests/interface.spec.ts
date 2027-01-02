/**
 * That the interface is there, and reaches the server.
 */

import { expect, seed, signIn, test } from "./fixtures";

test("the session screen says which server this is", async ({ page, server }) => {
  await page.goto(server.url);

  await expect(page.getByText("Wegweiser").first()).toBeVisible();
  // Read from /healthz, which needs no credential: "which server am I typing
  // my token into" is answerable before anybody authenticates.
  await expect(page.getByText("Serving")).toBeVisible();
  await expect(page.getByLabel("API token")).toBeVisible();
});

test("a token that is not one is refused with something to do about it", async ({
  page,
  server,
}) => {
  await page.goto(server.url);
  await page.getByLabel("API token").fill("weg_not-a-real-token");
  await page.getByRole("button", { name: "Sign in" }).click();

  const refusal = page.getByRole("alert");
  await expect(refusal).toBeVisible();
  await expect(refusal).toContainText("weg_");
  // Still on the screen that can fix it.
  await expect(page.getByLabel("API token")).toBeVisible();
});

test("signing in shows the shell reading a live server", async ({ page, server }) => {
  await signIn(page, server);

  // Numbers from /healthz, not from the interface's imagination. Another file
  // may have left the server empty, which the overview says in other words.
  await expect(
    page.getByText(/^(Answering for \d+ zones?|Serving, and holding no zones yet)$/),
  ).toBeVisible();
  // The session is the one the token opened, and the rail says when it ends:
  // year first, whatever the browser's language, because 10/8 is two different days.
  const who = page.getByText("bootstrap");
  await expect(who).toHaveCount(1);
  await expect(page.getByText("admin").first()).toBeVisible();
  await expect(who.locator("..")).toHaveAttribute("title", /^Ends \d{4}-\d\d-\d\d \d\d:\d\d:\d\d$/);
});

// The counters come from the server's own metrics, which is the only place
// they exist: the API reports what is there, not what has been asked.
test("the overview reads what the server has answered", async ({ page, server }) => {
  await signIn(page, server);

  await expect(page.getByRole("heading", { name: "Recent changes", exact: true })).toBeVisible();

  // Uptime is derived from weg_process_start_timestamp_seconds, so a duration here
  // means the exposition format was parsed rather than skipped. Read off the
  // metric itself: a page-wide match also finds the build's commit, which is
  // seven hex digits and often starts with a number followed by a letter.
  await expect(page.locator('dt:text-is("Uptime") + dd')).toHaveText(/^\d+[dhm]/);
});

// Every section in the rail leads somewhere. There is no "soon" any more:
// the last of them was built, and a navigation item that goes nowhere would be
// the interface promising something it cannot do.
test("every section in the rail leads somewhere", async ({ page, server }) => {
  await signIn(page, server);

  const sections = page.getByLabel("Sections").getByRole("link");
  await expect(sections).toHaveCount(15);
  for (const name of [
    "Overview",
    "Trends",
    "Traffic",
    "Report",
    "Zones",
    "Query stream",
    "Ask",
    "History",
    "Secondaries",
    "Cluster",
    "Tokens",
    "Keys",
    "Providers",
    "Certificate",
    "Settings",
  ]) {
    await expect(page.getByLabel("Sections").getByRole("link", { name })).toBeVisible();
  }
  // The badge, not the word: an empty server's overview says "as soon as".
  await expect(page.getByText("soon", { exact: true })).toHaveCount(0);
});

test("the theme survives a reload", async ({ page, server }) => {
  await signIn(page, server);

  const root = page.locator("html");
  await expect(root).not.toHaveAttribute("data-theme", "light");

  await page.getByRole("button", { name: "Switch theme" }).click();
  await expect(root).toHaveAttribute("data-theme", "light");

  // The choice is applied by a blocking script before the first paint. If that
  // ever stops working, every load flashes the wrong colours, which is
  // invisible in a screenshot taken afterwards and visible here.
  await page.reload();
  await expect(root).toHaveAttribute("data-theme", "light");
});

test("signing out ends the session", async ({ page, server }) => {
  await signIn(page, server);

  await page.getByRole("button", { name: "Sign out" }).click();
  await expect(page.getByLabel("API token")).toBeVisible();

  // And it is really gone, not merely hidden: a reload does not walk back in.
  await page.reload();
  await expect(page.getByLabel("API token")).toBeVisible();
});

// A session ends after hours or with the server, and never at a good moment.
test("what was typed outlives the session", async ({ page, server, context }) => {
  await seed(server, "POST", "/zones", { name: "kept.example", comment: "before" });
  await signIn(page, server);
  await page.goto(`${server.url}/zones/kept.example.`);
  await page.getByRole("button", { name: "+ New record" }).click();
  const dialog = page.getByRole("dialog", { name: "New record" });
  await dialog.getByLabel("Name", { exact: true }).fill("typed");
  await dialog.getByLabel("Address", { exact: true }).fill("192.0.2.7");

  await context.clearCookies();
  await page.getByRole("button", { name: "Add record" }).click();
  const again = page.getByRole("dialog", { name: "Sign in again" });
  await expect(again.getByText("Your session has ended.")).toBeVisible();
  // Nothing leads around it.
  await page.keyboard.press("Escape");
  await page.keyboard.press("Escape");
  await expect(again).toBeVisible();

  await again.getByLabel("API token").fill(server.token);
  await again.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(again).toHaveCount(0);
  await expect(dialog.getByLabel("Name", { exact: true })).toHaveValue("typed");
  await expect(dialog.getByText("Your session had ended. Try again.")).toBeVisible();
  await page.getByRole("button", { name: "Add record" }).click();
  await expect(page.getByRole("cell", { name: "192.0.2.7" })).toBeVisible();

  // A page of settings as well, which is no dialog. Another tab signs in.
  await page.goto(`${server.url}/zones/kept.example./settings`);
  await page.getByLabel("Comment").fill("typed too");
  await context.clearCookies();
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect(again).toBeVisible();
  const other = await context.newPage();
  await signIn(other, server);
  await other.close();
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(again).toHaveCount(0);
  await expect(page.getByLabel("Comment")).toHaveValue("typed too");
});

test("what somebody typed is not there for the next one", async ({ page, server, context }) => {
  const reader = await seed(server, "POST", "/tokens", { name: "next", scopes: ["read"] });
  await signIn(page, server);
  await page.goto(`${server.url}/zones`);
  await page.getByRole("button", { name: "+ New zone" }).first().click();
  await page.getByLabel("Name", { exact: true }).fill("typed.example");
  await context.clearCookies();
  await page.getByRole("button", { name: "Create zone" }).click();

  const again = page.getByRole("dialog", { name: "Sign in again" });
  await again.getByLabel("API token").fill(reader.secret as string);
  await again.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByText("Read only")).toBeVisible();
  await expect(page.locator("dialog[open]")).toHaveCount(0);
});

// An upgrade takes the files away that a tab left open would load next. The
// build names itself after its sources, which is how the tab finds out.
test("a tab left open over an upgrade loads the new pages", async ({ page, server }) => {
  await signIn(page, server);
  const version = await page.request.get(`${server.url}/_app/version.json`);
  expect(((await version.json()) as { version: string }).version).toMatch(/^[0-9a-f]{16}$/);

  let upgraded = true;
  await page.route("**/_app/version.json", (route) => route.fulfill({ json: { version: "another" } }));
  await page.route("**/_app/immutable/nodes/*", (route) =>
    upgraded ? route.fulfill({ status: 404, contentType: "text/plain", body: "404 page not found\n" }) : route.continue(),
  );
  page.on("request", (request) => {
    if (request.isNavigationRequest()) upgraded = false;
  });
  await page.getByLabel("Sections").getByRole("link", { name: "Trends" }).click();
  await expect(page).toHaveURL(/\/trends$/);
  await expect(page.getByRole("heading", { name: "Trends" })).toBeVisible();
  expect(upgraded, "the page was loaded afresh").toBe(false);
});

// Credentials need the admin scope even to be listed. A session without it is
// told so once, not again as a failure and a third time as an empty list.
test("a session that may only read is told once why it sees no credentials", async ({
  page,
  server,
}) => {
  const reader = await seed(server, "POST", "/tokens", { name: "reader", scopes: ["read"] });
  await signIn(page, server, reader.secret as string);

  await page.goto(`${server.url}/tokens`);
  await expect(page.getByText("This session may not manage tokens")).toBeVisible();
  await expect(page.getByText("could not be listed")).toHaveCount(0);
  await expect(page.getByText("No tokens yet")).toHaveCount(0);

  await page.goto(`${server.url}/keys`);
  await expect(page.getByText("This session may not manage keys")).toBeVisible();
  await expect(page.getByText("could not be listed")).toHaveCount(0);
  await expect(page.getByText("No keys yet")).toHaveCount(0);

  await page.goto(`${server.url}/providers`);
  await expect(page.getByText("This session may not manage providers")).toBeVisible();
  await expect(page.getByText("could not be listed")).toHaveCount(0);
  await expect(page.getByText("No providers yet")).toHaveCount(0);
});

// Where a change would be, a session that may only read is told so rather than
// shown a gap.
test("a session that may only read sees where it could not change anything", async ({
  page,
  server,
}) => {
  await seed(server, "POST", "/zones", { name: "readonly.example" });
  const reader = await seed(server, "POST", "/tokens", { name: "looker", scopes: ["read"] });
  await signIn(page, server, reader.secret as string);

  await page.goto(`${server.url}/zones`);
  await expect(page.getByText("Read only")).toBeVisible();
  await expect(page.getByRole("button", { name: "+ New zone" })).toHaveCount(0);

  await page.goto(`${server.url}/zones/readonly.example.`);
  await expect(page.getByText("Read only")).toBeVisible();
  await expect(page.getByRole("button", { name: "+ New record" })).toHaveCount(0);

  await page.goto(`${server.url}/zones/readonly.example./settings`);
  await expect(page.getByText("Changing this needs a token with the write scope")).toBeVisible();
});

test("a page that does not exist is designed, not SvelteKit's", async ({ page, server }) => {
  await signIn(page, server);
  // Typed into the address bar, not navigated to from inside: the fallback
  // document is served (internal/api/ui.go) and the client-side router then
  // finds it has no such page.
  const response = await page.goto(`${server.url}/somewhere/deep`);
  expect(response?.status()).toBe(200);

  await expect(page.getByRole("heading", { name: "No such page" })).toBeVisible();
  // It names the path, because a typed or stale address is the usual cause and
  // seeing it is half the answer.
  await expect(page.getByText("/somewhere/deep")).toBeVisible();
  // And it is not the framework's bare <h1>404</h1>.
  await expect(page.getByRole("heading", { name: "404", exact: true })).toHaveCount(0);
  // The rail stays, so where they meant to go is one click away.
  await expect(page.getByRole("navigation", { name: "Sections" })).toBeVisible();
});

test("the design system renders", async ({ page, server }) => {
  // Outside the session gate on purpose: it is a reference for whoever is
  // building the interface, not part of the product.
  await page.goto(`${server.url}/design`);

  await expect(page.getByRole("heading", { name: "Colour" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Type" })).toBeVisible();
});

// On a phone the rail would take half the screen, so it waits behind a button,
// and going somewhere puts it away again.
// The rail is as tall as the window. Its sections used to push the foot out of
// it, and the way to sign out with it.
test("in a low window the rail's sections scroll, and its foot stays", async ({ page, server }) => {
  await page.setViewportSize({ width: 1280, height: 480 });
  await signIn(page, server);

  await expect(page.getByRole("button", { name: "Sign out" })).toBeInViewport({ ratio: 1 });
  const last = page.getByRole("navigation", { name: "Sections" }).getByRole("link", { name: "Settings" });
  await last.click();
  await expect(page.getByRole("heading", { name: "Reverse entries" })).toBeVisible();
  await expect(last).toBeInViewport({ ratio: 1 });
});

test("on a narrow screen the sections open from a button", async ({ page, server }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await signIn(page, server);

  const sections = page.getByRole("navigation", { name: "Sections" });
  await expect(sections).toBeHidden();
  await page.getByRole("button", { name: "Open the sections" }).click();
  await sections.getByRole("link", { name: "History" }).click();

  await expect(page).toHaveURL(/\/history$/);
  await expect(sections).toBeHidden();
  // Nothing on the page runs off its side.
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

// The overview's five numbers stand in full on a phone, rather than in a strip
// that hides the last of them past its edge.
test("on a narrow screen the overview shows all five numbers", async ({ page, server }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await signIn(page, server);

  for (const label of ["Uptime", "Zones", "Records", "Answered", "Right now"]) {
    const box = await page.locator("dt", { hasText: label }).locator("..").boundingBox();
    expect(box, label).not.toBeNull();
    expect(box!.x, label).toBeGreaterThanOrEqual(0);
    expect(box!.x + box!.width, label).toBeLessThanOrEqual(390);
  }
});
