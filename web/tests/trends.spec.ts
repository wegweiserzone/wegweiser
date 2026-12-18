import { value } from "#lib/trends.ts";

import { expect, signIn, test } from "./fixtures";

test("a small value keeps its digits rather than reading as none", () => {
  // A rare drop or an idle CPU rounded to "0" reads as nothing having happened.
  for (const [v, want] of [
    [0, "0"],
    [0.0012, "0.0012"],
    [0.000012, "0.000012"],
    [0.04, "0.04"],
    [0.456, "0.46"],
    [2.346, "2.35"],
    [250.4, "250"],
  ] as const) {
    expect(value(v, "/s"), `value(${v})`).toBe(want);
  }
});

const charts = [
  "DNS queries",
  "DNS answers that failed",
  "DNS latency",
  "API requests",
  "API latency",
  "CPU",
  "Memory",
  "Storage",
];

test("the overview draws what the server did, over the range asked", async ({ page, server }) => {
  await signIn(page, server);

  const trends = page.getByRole("region", { name: "Trends" });
  for (const title of charts) {
    await expect(trends.getByRole("slider", { name: `${title} over the last 1h` })).toBeVisible();
  }
  await expect(trends.getByText("one value every 10 s, kept by this server")).toBeVisible();

  await trends.getByRole("button", { name: "1d" }).click();
  await expect(trends.getByRole("button", { name: "1d" })).toHaveAttribute("aria-pressed", "true");
  await expect(trends.getByRole("slider", { name: "DNS queries over the last 1d" })).toBeVisible();
  await expect(trends.getByText("one value every minute, kept by this server")).toBeVisible();
});

// The server reads its counters every ten seconds and a value is the
// difference of two readings, so the first one is there within twenty.
test("what the server measured turns up, and reads as a table too", async ({ page, server }) => {
  await signIn(page, server);

  const memory = page.getByRole("region", { name: "Memory" });
  await expect(memory.getByText(/MiB resident/)).toBeVisible({ timeout: 40_000 });

  await memory.getByText("As a table").click();
  const row = memory.getByRole("row", { name: /resident/ });
  await expect(row).toContainText("MiB");
});

test("one cursor reads the same moment in every chart", async ({ page, server }) => {
  await signIn(page, server);

  const trends = page.getByRole("region", { name: "Trends" });
  const queries = trends.getByRole("slider", { name: "DNS queries over the last 1h" });
  const memory = trends.getByRole("slider", { name: "Memory over the last 1h" });

  await queries.focus();
  await page.keyboard.press("ArrowLeft");
  await expect(queries).toHaveAttribute("aria-valuenow", "358");
  await expect(memory).toHaveAttribute("aria-valuenow", "358");
  await expect(trends.getByText("one value every 10 s")).toBeHidden();

  await page.keyboard.press("Escape");
  await expect(trends.getByText("one value every 10 s, kept by this server")).toBeVisible();
});
