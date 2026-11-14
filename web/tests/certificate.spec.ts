/**
 * The certificate page: what the server answers under, and that a refused
 * replacement is said where it can be read.
 */

import { createServer, type AddressInfo } from "node:net";

import { expect, seed, signIn, test } from "./fixtures";

test("it shows the fingerprint and refuses a certificate that is not one", async ({
  page,
  server,
}) => {
  await signIn(page, server);
  await page.getByRole("link", { name: "Certificate" }).click();

  await expect(page).toHaveURL(/\/certificate$/);
  await expect(page.getByText(/sha256:[0-9a-f]{64}/)).toBeVisible();

  await page.getByLabel("Certificate chain").fill("not a certificate");
  await page.getByLabel("Private key").fill("not a key");
  await page.getByRole("button", { name: "Upload", exact: true }).click();

  await expect(page.getByRole("alert").filter({ hasText: "was not replaced" })).toBeVisible();
});

// Nothing answers at this directory, so an order fails at once. The names
// have to lie in a zone the server holds, or ACME is refused.
const nowhere = "https://127.0.0.1:1/directory";

test("what is typed for ACME is kept while a request is written and cancelled", async ({
  page,
  server,
}) => {
  const zone = await seed(server, "POST", "/zones", { name: "acme.example" });
  await seed(server, "PUT", "/certificate/acme", { directory: nowhere, names: ["old.acme.example"] });
  try {
    await signIn(page, server);
    await page.getByRole("link", { name: "Certificate" }).click();
    const acmeNames = page.getByLabel("ACME names");
    await expect(acmeNames).toHaveValue("old.acme.example");

    await acmeNames.fill("new.acme.example");
    await page.getByLabel("Names", { exact: true }).fill("ns1.acme.example");
    await page.getByRole("button", { name: "Write request and download it" }).click();
    await page.getByRole("button", { name: "Cancel the request" }).click();
    await expect(page.getByRole("button", { name: "Cancel the request" })).toBeHidden();

    await expect(acmeNames).toHaveValue("new.acme.example");
  } finally {
    await seed(server, "DELETE", "/certificate");
    await seed(server, "DELETE", `/zones/${zone.id as string}`);
  }
});

test("the outcome of an order shows without a reload", async ({ page, server }) => {
  // A directory that holds the connection a moment before it drops it, so the
  // order is still under way when the page first reads the state again.
  const slow = createServer((socket) => setTimeout(() => socket.destroy(), 2000));
  await new Promise<void>((done) => slow.listen(0, "127.0.0.1", done));
  const { port } = slow.address() as AddressInfo;
  const zone = await seed(server, "POST", "/zones", { name: "acme.example" });
  try {
    await signIn(page, server);
    await page.getByRole("link", { name: "Certificate" }).click();
    await page.getByRole("combobox").selectOption("url");
    await page.getByLabel("Directory URL").fill(`https://127.0.0.1:${port}/directory`);
    await page.getByLabel("ACME names").fill("ns1.acme.example");
    await page.getByRole("button", { name: "Order through ACME" }).click();

    await expect(page.getByText("The last order failed")).toBeVisible({ timeout: 15_000 });
  } finally {
    slow.close();
    await seed(server, "DELETE", "/certificate");
    await seed(server, "DELETE", `/zones/${zone.id as string}`);
  }
});
