/**
 * The certificate page: what the server answers under, and that a refused
 * replacement is said where it can be read.
 */

import { expect, signIn, test } from "./fixtures";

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
