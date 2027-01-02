/**
 * The history, and putting a zone back.
 */

import { expect, hold, reset, seed, signIn, test } from "./fixtures";

test.describe.configure({ mode: "serial" });

let zone: { id: string };

test.beforeAll(async ({ server }) => {
  await reset(server);
  zone = (await seed(server, "POST", "/zones", { name: "example.com" })) as { id: string };
  await seed(server, "POST", `/zones/${zone.id}/records`, {
    name: "www.example.com.",
    type: "A",
    data: "192.0.2.10",
  });
  await seed(server, "POST", `/zones/${zone.id}/records`, {
    name: "mail.example.com.",
    type: "A",
    data: "192.0.2.25",
  });
});

test("every write is there, newest first", async ({ page, server }) => {
  await signIn(page, server);
  await page.getByLabel("Sections").getByRole("link", { name: "History" }).click();

  await expect(page.getByRole("heading", { name: "History" })).toBeVisible();

  // Creating the zone and the two records: three commits, and each advances
  // the serial by exactly one (D2). Newest first. Named by zone, because this
  // listing carries every zone the server has ever had: a commit outlives the
  // zone it describes, so that "who deleted example.com" survives the delete.
  // Each row says which record changed, not only that one did.
  await expect(
    page.getByRole("button", { name: /^Edit example\.com\..*add mail A 192\.0\.2\.25.*2→3/ }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: /^Edit example\.com\..*add www A 192\.0\.2\.10.*1→2/ }),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: /^Created example\.com\..*0→1/ })).toBeVisible();
});

test("choosing a commit shows what it changed", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/history`);

  // The newest is chosen on arrival, which is almost always the one wanted.
  await expect(page.getByText(/mail\.example\.com\..*IN A\s+192\.0\.2\.25/)).toBeVisible();

  // A commit records the record changes and nothing else: the serial it
  // advanced is on the commit itself, not written out as an SOA event.
  await expect(page.getByText(/SOA/)).toHaveCount(0);
});

test("the zone's own tab arrives already narrowed", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/zones/example.com.`);
  // The zone's own tab, not the rail's section: both are called History and
  // they go to different places on purpose.
  await page.getByLabel("Zone").getByRole("link", { name: "History" }).click();

  await expect(page).toHaveURL(/\/history\?zone=example\.com\.$/);
  // The filter arrived with the link, which needs the zone list to have been
  // resolved first: the URL carries a name and the API takes an identifier.
  await expect(page.getByLabel("Zone")).toHaveValue("example.com.");
  await expect(page.getByRole("button", { name: /^Created.*0→1/ })).toBeVisible();
});

test("reverting writes forward rather than rewinding", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/history`);

  // Serial 2 is the state after www was added and before mail existed. Named
  // by zone: this listing carries every zone the server has ever had, because
  // a commit outlives the zone it describes.
  await page.getByRole("button", { name: /^Edit example\.com\..*1→2/ }).click();

  // Named by the serial it restores, which is the state right after the change.
  await page.getByRole("button", { name: "Restore serial 2" }).click();
  await page.getByRole("button", { name: "Restore it" }).click();

  await expect(page.getByText("The zone is back at that state")).toBeVisible();
  // Forward, not back: the new serial is higher than the one restored, because
  // a secondary that has seen a higher serial would never accept a lower one
  // (RFC 1982).
  await expect(page.getByText("not rewound")).toBeVisible();

  // And the zone really moved: mail is gone.
  await page.goto(`${server.url}/zones/example.com.`);
  await expect(page.getByRole("cell", { name: "192.0.2.10" })).toBeVisible();
  await expect(page.getByRole("cell", { name: "192.0.2.25" })).toHaveCount(0);
});

// Both addresses would need the same reverse zone, so it is named twice.
test("restoring several addresses says what each of them lacks", async ({ page, server }) => {
  await seed(server, "POST", `/zones/${zone.id}/rollback`, { serial: 1 });

  await signIn(page, server);
  await page.goto(`${server.url}/history`);
  await page.getByRole("button", { name: /^Edit example\.com\..*2→3/ }).click();
  await page.getByRole("button", { name: "Restore serial 3" }).click();
  await page.getByRole("button", { name: "Restore it" }).click();

  await expect(page.getByText("The zone is back at that state")).toBeVisible();
  await expect(page.getByText("192.0.2.10 has no reverse here")).toBeVisible();
  await expect(page.getByText("192.0.2.25 has no reverse here")).toBeVisible();
});

// On the wire both halves are the same record, so the line has to say it.
test("disabling a record reads as that", async ({ page, server }) => {
  const zone = (await seed(server, "POST", "/zones", { name: "paused.example" })) as { id: string };
  const { record } = (await seed(server, "POST", `/zones/${zone.id}/records`, {
    name: "www.paused.example.",
    type: "TXT",
    data: '"x"',
  })) as { record: { id: string } };
  await seed(server, "PATCH", `/records/${record.id}`, { disabled: true });

  await signIn(page, server);
  await page.goto(`${server.url}/history`);
  await expect(page.getByText(/www\.paused\.example\..*IN TXT\s+"x"$/)).toBeVisible();
  await expect(page.getByText(/www\.paused\.example\..*IN TXT\s+"x" +; disabled$/)).toBeVisible();
});

// One change to an address record writes the reverse entry too, in a zone the
// person never named. Both are history and only one is something somebody did,
// so the list opens on that one and the rest read as what followed.
test("the history opens on what people did, and says what followed", async ({ page, server }) => {
  const reverse = (await seed(server, "POST", "/zones", { name: "192.0.2.0/24" })) as {
    id: string;
  };
  const zone = (await seed(server, "POST", "/zones", { name: "caused.example" })) as {
    id: string;
  };
  await seed(server, "POST", `/zones/${zone.id}/records`, {
    name: "www.caused.example.",
    type: "A",
    data: "192.0.2.77",
  });
  expect(reverse.id).toBeTruthy();

  await signIn(page, server);
  await page.goto(`${server.url}/history`);

  // The reverse zone's commit is the server's own doing and is not listed here.
  await expect(page.getByRole("button", { name: "What people did" })).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  // Scoped to the commit rows: the zone dropdown names every zone too, and
  // matching one of its options would prove nothing about the list. Creating
  // the reverse zone was something a person did, so what is absent here is not
  // the zone but the entries the server wrote into it by itself.
  const rows = page.locator("button").filter({ hasText: /→/ });
  await expect(rows.filter({ hasText: "Followed" })).toHaveCount(0);
  await expect(rows.filter({ hasText: "caused.example." }).first()).toBeVisible();

  // Asking for everything brings it back, marked as the consequence it is.
  await page.getByRole("button", { name: "Everything" }).click();
  const followed = rows
    .filter({ hasText: "2.0.192.in-addr.arpa." })
    .filter({ hasText: "Followed" });
  await expect(followed.first()).toBeVisible();
  await expect(page.getByText(/reverse entries kept in step with/).first()).toBeVisible();
});

// One name's history, as a record's row and the Ask page link to it, and a
// way back to everything.
test("the history narrows to one name, and widens again", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/zones/example.com.`);
  await page.getByRole("link", { name: "History of www.example.com." }).first().click();

  await expect(page).toHaveURL(/\/history\?name=www\.example\.com\.$/);
  const rows = page.locator("button").filter({ hasText: /→/ });
  await expect(rows.filter({ hasText: "add www A 192.0.2.10" }).first()).toBeVisible();
  await expect(rows.filter({ hasText: "add mail A" })).toHaveCount(0);

  await page.getByRole("button", { name: "Show every name again" }).click();
  await expect(rows.filter({ hasText: "add mail A" }).first()).toBeVisible();
});

test("an address is followed while the page is open", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/history?name=www.example.com.`);
  const rows = page.locator("button").filter({ hasText: /→/ });
  await expect(rows.filter({ hasText: "add www A 192.0.2.10" }).first()).toBeVisible();
  await expect(rows.filter({ hasText: "add mail A" })).toHaveCount(0);

  await page.getByLabel("Sections").getByRole("link", { name: "History" }).click();
  await expect(page).toHaveURL(/\/history$/);
  await expect(page.getByRole("button", { name: "Show every name again" })).toHaveCount(0);
  await expect(rows.filter({ hasText: "add mail A" }).first()).toBeVisible();

  await page.goBack();
  await expect(page.getByRole("button", { name: "Show every name again" })).toBeVisible();
  await expect(rows.filter({ hasText: "add mail A" })).toHaveCount(0);
});

test("the changes shown are those of the commit chosen last", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/history?zone=example.com.`);
  await expect(page.getByText("192.0.2.25").first()).toBeVisible();

  const www = page.getByRole("button", { name: /add www A 192\.0\.2\.10/ });
  const mail = page.getByRole("button", { name: /add mail A 192\.0\.2\.25/ });
  const late = await hold(page, /\/commits\/[^/?]+$/);
  await www.click();
  await late.asked;
  await mail.click();
  const changes = page.getByText(/^mail\.example\.com\..*IN A\s+192\.0\.2\.25/);
  await expect(changes).toBeVisible();
  await late.release();
  await expect(changes).toBeVisible();
  await expect(page.getByText(/^www\.example\.com\..*IN A\s+192\.0\.2\.10/)).toHaveCount(0);
});
