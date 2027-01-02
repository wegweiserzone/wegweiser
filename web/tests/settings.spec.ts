/**
 * The server-wide settings, and that changing one reaches the write path.
 */

import { expect, reset, seed, signIn, test } from "./fixtures";

test.describe.configure({ mode: "serial" });

test.beforeAll(async ({ server }) => {
  await reset(server);
});

test("the rail leads there, and it opens on the default", async ({ page, server }) => {
  await signIn(page, server);
  await page.getByRole("link", { name: "Settings" }).click();

  await expect(page).toHaveURL(/\/settings$/);
  await expect(
    page.getByRole("heading", { name: "When an address already answers" }),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: /Keep the first/ })).toHaveAttribute(
    "aria-pressed",
    "true",
  );
});

// The screen is worth nothing unless what it stores is what a write runs under.
// Under "Take it over" the second name takes the address, which under the
// default it would not (docs/decisions/ D3).
test("choosing a policy changes what a later write does", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/settings`);

  await page.getByRole("button", { name: /Take it over/ }).click();
  await expect(page.getByRole("button", { name: /Take it over/ })).toHaveAttribute(
    "aria-pressed",
    "true",
  );

  // Stored, not merely shown: a reload asks the server again.
  await page.reload();
  await expect(page.getByRole("button", { name: /Take it over/ })).toHaveAttribute(
    "aria-pressed",
    "true",
  );

  const zone = (await seed(server, "POST", "/zones", { name: "example.com" })) as {
    id: string;
  };
  await seed(server, "POST", "/zones", { name: "192.0.2.0/24" });

  await seed(server, "POST", `/zones/${zone.id}/records`, {
    name: "www.example.com.",
    type: "A",
    data: "192.0.2.10",
  });
  const second = (await seed(server, "POST", `/zones/${zone.id}/records`, {
    name: "mail.example.com.",
    type: "A",
    data: "192.0.2.10",
  })) as {
    conflicts?: { policy: string }[];
    generated?: { data: string }[];
  };

  expect(second.conflicts?.[0]?.policy).toBe("last-wins");
  expect(second.generated?.[0]?.data).toBe("mail.example.com.");
});

test("a name that takes an address over is not called refused", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/zones/example.com.`);

  await page.getByRole("button", { name: "+ New record" }).click();
  await page.getByLabel("Name", { exact: true }).fill("shop");
  await page.getByLabel("Address", { exact: true }).fill("192.0.2.10");
  await page.getByRole("button", { name: "Add record" }).click();

  await expect(page.getByText("Taken over")).toBeVisible();
  await expect(
    page.getByText("192.0.2.10 pointed at mail.example.com. and now points at shop.example.com."),
  ).toBeVisible();
  await expect(page.getByText("Kept")).toHaveCount(0);
});

// A zone transfer hands over the whole zone, so the list of who may is the one
// setting where the default has to be visible as well as correct (D26).
test("the transfer list starts at nobody and can be filled in", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/settings`);

  const section = page.locator("section").filter({
    has: page.getByRole("heading", { name: "Who may pull a whole zone" }),
  });
  await expect(section.getByText("nobody", { exact: true })).toBeVisible();

  // One of them twice, which has to leave the page as readable as once.
  await section.getByLabel("Allowed clients").fill("192.0.2.0/24, 2001:db8::1, 2001:db8::1/128");
  await section.getByRole("button", { name: "Save" }).click();

  // A bare address comes back as the host prefix it means, which is the
  // server's reading of it rather than the browser's.
  await expect(section.getByText("192.0.2.0/24")).toBeVisible();
  await expect(section.getByText("2001:db8::1/128")).toBeVisible();
  await expect(section.getByText("nobody", { exact: true })).toBeHidden();

  // It survives a reload, so it was stored rather than held on the screen.
  await page.reload();
  await expect(section.getByText("192.0.2.0/24")).toBeVisible();

  // And it can be taken away again, or a list could never be undone.
  await section.getByLabel("Allowed clients").fill("");
  await section.getByRole("button", { name: "Save" }).click();
  await expect(section.getByText("nobody", { exact: true })).toBeVisible();
});

// A secondary that is not told waits out its refresh timer, and the list of who
// is told is deliberately not the list of who may transfer (D27).
test("the notify list is its own, and starts at nobody", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/settings`);

  const section = page.locator("section").filter({
    has: page.getByRole("heading", { name: "Who is told when a zone changes" }),
  });
  await expect(section.getByText("nobody", { exact: true })).toBeVisible();

  await section
    .getByLabel("Secondaries")
    .fill("192.0.2.53, [2001:db8::53]:5353 key:secondary.example.com.");
  await section.getByRole("button", { name: "Save" }).click();

  // The port the server assumes is left off again, and the one that was named
  // is kept. A key after the address is what signs the notification.
  await expect(section.getByText("192.0.2.53", { exact: true })).toBeVisible();
  await expect(
    section.getByText("[2001:db8::53]:5353 key:secondary.example.com.", { exact: true }),
  ).toBeVisible();

  // Filling this in does not fill in the other one: they are two lists.
  const transfers = page.locator("section").filter({
    has: page.getByRole("heading", { name: "Who may pull a whole zone" }),
  });
  await expect(transfers.getByText("nobody", { exact: true })).toBeVisible();

  await page.reload();
  await expect(section.getByText("192.0.2.53", { exact: true })).toBeVisible();
});

// A key grants a transfer from any address, which an address list cannot do.
// Creating one grants nothing on its own: it has to reach the transfer list
// (D28).
test("a transfer key is created, revealed and withdrawn", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/keys`);

  // Through the bar rather than the empty state's button: a revoked key is
  // still listed (D28), so no reset makes this page empty again, and a test
  // that needs it to be is one that breaks whenever another file makes a key.
  await page.getByRole("button", { name: "+ New key" }).click();
  await page.getByLabel("Name").fill("secondary.example.com.");
  await page.getByRole("button", { name: "Create key" }).click();

  // The secret is shown, and it is base64 of a 32 byte hmac-sha256 key.
  const banner = page.getByRole("alert").filter({ hasText: "The secret for" });
  const secret = await banner.locator("code").innerText();
  expect(secret).toMatch(/^[A-Za-z0-9+/]{42}[A-Za-z0-9+/=]{2}$/);

  // Scoped to its own row: this is one key's life, and the page may hold keys
  // another file made.
  const row = page.getByRole("row").filter({ hasText: "secondary.example.com." });
  await expect(row).toBeVisible();
  await expect(row.getByRole("cell", { name: "hmac-sha256", exact: true })).toBeVisible();

  // Unlike a token it can be read again: the server has to keep it to verify
  // a signature, so hiding it here would be theatre.
  await page.getByRole("button", { name: "Hide" }).click();
  await row.getByRole("button", { name: "Show secret" }).click();
  await expect(banner.locator("code")).toHaveText(secret);

  // Withdrawing clears it, so it cannot be read back afterwards.
  await page.getByRole("button", { name: "Withdraw secondary.example.com." }).click();
  await page.getByRole("button", { name: "Withdraw it" }).click();
  await expect(row.getByText("Withdrawn")).toBeVisible();
  await expect(row.getByRole("button", { name: "Show secret" })).toBeHidden();
});

// D68: a proxy in front says who it asks for, and counts once it is trusted. The
// headers are what one on this machine would send.
test("a proxy in front is pointed out, and trusted with one click", async ({ page, server }) => {
  const passed = { "X-Forwarded-For": "192.0.2.31", "X-Forwarded-Proto": "https" };
  await page.setExtraHTTPHeaders(passed);
  await signIn(page, server);

  await page.getByRole("link", { name: "The proxy in front is not trusted yet" }).click();
  const section = page.getByRole("region", { name: "A proxy in front" });
  await expect(section).toBeInViewport();
  const notice = section.getByRole("alert");
  await expect(notice).toContainText("through 127.0.0.1, which says you are 192.0.2.31");

  await section.getByRole("button", { name: "Trust 127.0.0.1" }).click();
  await expect(section.getByText("127.0.0.1/32")).toBeVisible();
  await expect(notice).toBeHidden();
  await expect(section.getByText("count as 192.0.2.31")).toBeVisible();

  await page.goto(`${server.url}/certificate`);
  await expect(page.getByText("your browser shows the proxy's certificate")).toBeVisible();

  // Trusted, and leaving one of the two out.
  await page.setExtraHTTPHeaders({ "X-Forwarded-For": "192.0.2.31" });
  await page.goto(server.url);
  await expect(
    page.getByRole("link", { name: "The proxy in front does not say how it was reached" }),
  ).toBeVisible();

  await page.setExtraHTTPHeaders(passed);
  await page.goto(`${server.url}/settings`);
  await section.getByLabel("Proxies").fill("");
  await section.getByRole("button", { name: "Save" }).click();
  await expect(section.getByText("nobody", { exact: true })).toBeVisible();
  await expect(notice).toBeVisible();
});

// Whoever is trusted there can claim to be anybody, so writing is not enough.
test("the trusted proxies are an administrator's to change", async ({ page, server }) => {
  const writer = await seed(server, "POST", "/tokens", { name: "writer", scopes: ["write"] });
  await page.setExtraHTTPHeaders({ "X-Forwarded-For": "192.0.2.31", "X-Forwarded-Proto": "https" });
  await signIn(page, server, writer.secret as string);
  await expect(page.getByRole("link", { name: /^The proxy in front/ })).toHaveCount(0);

  await page.goto(`${server.url}/settings`);
  const section = page.getByRole("region", { name: "A proxy in front" });
  await expect(section.getByText("Changing it needs the admin scope")).toBeVisible();
  await expect(section.getByLabel("Proxies")).toBeDisabled();
  await expect(section.getByRole("button", { name: "Trust 127.0.0.1" })).toBeDisabled();
  await expect(page.getByLabel("Resolvers")).toBeEnabled();
});

// Whoever is named there reads every zone from then on, with no token to revoke.
test("who may transfer is an administrator's to change", async ({ page, server }) => {
  const writer = await seed(server, "POST", "/tokens", { name: "another writer", scopes: ["write"] });
  await signIn(page, server, writer.secret as string);
  await page.goto(`${server.url}/settings`);
  await expect(page.getByLabel("Allowed clients")).toBeDisabled();
  const section = page.getByRole("region", { name: "Zone transfer" });
  await expect(section.getByText("Changing it needs the admin scope")).toBeVisible();
  await expect(page.getByLabel("Resolvers")).toBeEnabled();
});

// D50: behind a resolver every query comes from the resolver, and only one
// listed here is trusted about the client it asks for.
test("the trusted resolvers start at nobody and can be listed", async ({
  page,
  server,
}) => {
  await signIn(page, server);
  await page.goto(`${server.url}/settings`);

  const section = page.locator("section").filter({
    has: page.getByRole("heading", { name: "Trusted resolvers" }),
  });
  await expect(section.getByText("nobody", { exact: true })).toBeVisible();

  await section.getByLabel("Resolvers").fill("127.0.0.1, ::1");
  await section.getByRole("button", { name: "Save" }).click();
  await expect(section.getByText("127.0.0.1/32")).toBeVisible();
  await expect(section.getByText("::1/128")).toBeVisible();

  await page.reload();
  await expect(section.getByText("127.0.0.1/32")).toBeVisible();

  await section.getByLabel("Resolvers").fill("");
  await section.getByRole("button", { name: "Save" }).click();
  await expect(section.getByText("nobody", { exact: true })).toBeVisible();
});
