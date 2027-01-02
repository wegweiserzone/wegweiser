/**
 * The zone list and the zone.
 */

import { expect, meanwhile, reset, seed, signIn, test } from "./fixtures";

test.describe.configure({ mode: "serial" });

// This file walks a zone from nothing to gone, so it starts from nothing.
test.beforeAll(async ({ server }) => {
  await reset(server);
});

/** Where the zone's serial was once it had been created. */
let serial: number;

test("a zone can be created, and the interface lands on it", async ({ page, server }) => {
  await signIn(page, server);
  await page.getByRole("link", { name: "Zones" }).click();

  await page.getByRole("button", { name: "+ New zone" }).first().click();
  await page.getByLabel("Name", { exact: true }).fill("example.com");
  await page.getByLabel("Default TTL").fill("300");
  // Nothing is invented for this, so a zone created without it is lame and
  // says so, giving it here is what makes the zone answerable.
  await page.getByLabel("Address of the name server").fill("192.0.2.10");
  await page.getByRole("button", { name: "Create zone" }).click();

  // The apex is absolute whether or not the trailing dot was typed.
  await expect(page).toHaveURL(/\/zones\/example\.com\.$/);
  await expect(page.getByText("example.com.").first()).toBeVisible();
  await expect(page.getByRole("cell", { name: "192.0.2.10" })).toBeVisible();
  serial = Number(await page.locator('dt:text-is("Serial") + dd').textContent());
  // And nothing is complaining about a name server with no address.
  // Who changed it last, and what they did.
  await expect(page.locator('dt:text-is("Last change") + dd')).toContainText("by bootstrap");
  await expect(page.getByText("A name server here has no address")).toHaveCount(0);
});

test("the list shows it, and the filter narrows without a request", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/zones`);

  await expect(page.getByRole("button", { name: "example.com.", exact: true })).toBeVisible();
  await expect(page.getByText("Forward", { exact: true })).toBeVisible();
  // The name server inside its own zone is written as the zonefile would.
  await expect(page.getByRole("cell", { name: "ns1", exact: true })).toBeVisible();
  // And how much it holds: the SOA, the name server and its address.
  await expect(
    page.getByRole("row", { name: /example\.com\./ }).getByRole("cell").nth(2),
  ).toHaveText("3");

  const filter = page.getByLabel("Search zones");
  await filter.fill("nothing-like-this");
  await expect(page.getByRole("heading", { name: "Nothing matches" })).toBeVisible();

  await filter.fill("example");
  await expect(page.getByRole("button", { name: "example.com.", exact: true })).toBeVisible();
});

test("the zone's settings save and come back", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/zones/example.com./settings`);

  await page.getByLabel("Mailbox").fill("dns.example.com.");
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect(page.getByText("Saved")).toBeVisible();

  await page.reload();
  await expect(page.getByLabel("Mailbox")).toHaveValue("dns.example.com.");
  // One commit, one step (D2).
  await expect(page.locator('dt:text-is("Serial") + dd')).toHaveText(String(serial + 1));
});

test("automatic reverse has three states, and the middle one is not off", async ({
  page,
  server,
}) => {
  await signIn(page, server);
  await page.goto(`${server.url}/zones/example.com./settings`);

  const off = page.getByRole("button", { name: "Off", exact: true });
  await off.click();
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect(page.getByText("Saved")).toBeVisible();
  await page.reload();
  await expect(off).toHaveAttribute("aria-pressed", "true");

  // Back to following the server, which is a third state and has to survive a
  // round trip as one: sending false instead would silently change meaning.
  const follow = page.getByRole("button", { name: "Server default" });
  await follow.click();
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect(page.getByText("Saved")).toBeVisible();
  await page.reload();
  await expect(follow).toHaveAttribute("aria-pressed", "true");
  await expect(off).toHaveAttribute("aria-pressed", "false");
});

test("a zone is not deleted until its name is typed", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/zones`);

  await page.getByRole("button", { name: "Delete example.com." }).click();

  const confirm = page.getByRole("button", { name: "Delete zone" });
  await expect(confirm).toBeDisabled();

  await page.getByLabel("Type the name to confirm", { exact: true }).fill("example.com");
  await expect(confirm).toBeDisabled(); // the apex is absolute; this is not it

  await page.getByLabel("Type the name to confirm", { exact: true }).fill("example.com.");
  await expect(confirm).toBeEnabled();
  await confirm.click();

  await expect(page.getByRole("heading", { name: "No zones yet" })).toBeVisible();
});

test("a zone that is not here says so, without losing the shell", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/zones/nowhere.example.`);

  await expect(page.getByRole("heading", { name: "Not here" })).toBeVisible();
  await expect(page.getByText("There is no zone nowhere.example. on this server.")).toBeVisible();
  await expect(page.getByText("Did you mean")).toHaveCount(0);
  // Still inside the interface: losing your way around is not part of the
  // answer to "that zone is gone".
  await expect(page.getByRole("link", { name: "Zones" })).toBeVisible();
});

test("a zone name with a slip in it offers the one it meant", async ({ page, server }) => {
  await seed(server, "POST", "/zones", { name: "typo.example" });
  await signIn(page, server);
  // Two swapped pairs: two slips, though four letters are out of place.
  await page.goto(`${server.url}/zones/tpyo.exmaple.`);

  await page.getByRole("link", { name: "typo.example." }).click();
  await expect(page).toHaveURL(/\/zones\/typo\.example\.$/);
});

test("the one it meant may have a slash in its name", async ({ page, server }) => {
  await seed(server, "POST", "/zones", { name: "0/26.2.0.192.in-addr.arpa" });
  await signIn(page, server);
  await page.goto(`${server.url}/zones/${encodeURIComponent("0/27.2.0.192.in-addr.arpa.")}`);

  await page.getByRole("link", { name: "0/26.2.0.192.in-addr.arpa." }).click();
  await expect(page.getByRole("button", { name: "+ New record" })).toBeVisible();
});

// Working out that 192.168.0.0/16 is 168.192.in-addr.arpa. by hand is the
// first thing that sends somebody to a manual.
test("a network becomes the reverse zone that answers for it", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/zones`);

  await page.getByRole("button", { name: "+ New zone" }).first().click();
  await page.getByLabel("Name", { exact: true }).fill("192.168.0.0/16");
  await page.getByRole("button", { name: "Create zone" }).click();

  await expect(page).toHaveURL(/\/zones\/168\.192\.in-addr\.arpa\.$/);
  await expect(page.getByText("168.192.in-addr.arpa.").first()).toBeVisible();
  await expect(page.getByText("192.168.0.0/16")).toBeVisible();
});

// D57: the page read the zone at one version, and somebody changed it before
// the settings were saved. The save is refused rather than made over that
// change, and reloading shows the zone as it is now.
test("settings saved over a change made meanwhile are refused", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/zones/168.192.in-addr.arpa./settings`);

  await page.getByLabel("Comment").fill("mine");
  await meanwhile(server, "168.192.in-addr.arpa.", "meanwhile");
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect(page.getByText("This zone was changed after this page read it")).toBeVisible();
  await expect(page.getByText("Saved", { exact: true })).toHaveCount(0);

  await page.getByRole("button", { name: "Reload" }).click();
  await expect(page.getByLabel("Comment")).toHaveValue("");
  await page.getByLabel("Comment").fill("mine");
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect(page.getByText("Saved", { exact: true })).toBeVisible();
});

test("a zone's timers are not saved empty", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/zones/168.192.in-addr.arpa./settings`);

  await page.getByLabel("Minimum").fill("");
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect(page.getByText("Minimum has to be a whole number of seconds")).toBeVisible();
});

test("a link to a zone leads there once signed in", async ({ page, server }) => {
  await page.goto(`${server.url}/zones/168.192.in-addr.arpa.`);
  await page.getByLabel("API token").fill(server.token);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByRole("button", { name: "+ New record" })).toBeVisible();
});

test("a zone is there even if its name server's address could not be added", async ({
  page,
  server,
}) => {
  await signIn(page, server);
  await page.goto(`${server.url}/zones?new`);
  await page.getByLabel("Name", { exact: true }).fill("half.example");
  const create = page.getByRole("button", { name: "Create zone" });
  await page.getByLabel("Address of the name server").fill("192.0.2.300");
  await expect(page.getByText('"192.0.2.300" is not an IP address')).toBeVisible();
  await expect(create).toBeDisabled();

  await page.getByLabel("Address of the name server").fill("192.0.2.30");
  await page.route(/\/records$/, (route) => route.abort(), { times: 1 });
  await create.click();
  await expect(page).toHaveURL(/\/zones\/half\.example\.$/);
  await expect(page.getByText("A name server here has no address")).toBeVisible();
});
