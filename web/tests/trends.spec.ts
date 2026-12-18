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

test("the trends draw what the server did, over the range asked", async ({ page, server }) => {
  await signIn(page, server);
  await page.getByLabel("Sections").getByRole("link", { name: "Trends" }).click();

  for (const title of charts) {
    await expect(page.getByRole("slider", { name: `${title} over the last 1h` })).toBeVisible();
  }
  for (const name of ["DNS", "API", "Resources"]) {
    await expect(page.getByRole("heading", { name, exact: true })).toBeVisible();
  }
  await expect(page.getByText("one value every 10 s, kept by this server")).toBeVisible();

  const range = page.getByRole("group", { name: "Range" });
  await range.getByRole("button", { name: "1d" }).click();
  await expect(range.getByRole("button", { name: "1d" })).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByRole("slider", { name: "DNS queries over the last 1d" })).toBeVisible();
  await expect(page.getByText("one value every minute, kept by this server")).toBeVisible();

  // The range is in the address, so a reload or a link keeps it.
  await expect(page).toHaveURL(/\/trends\?range=1d$/);
  await page.reload();
  await expect(range.getByRole("button", { name: "1d" })).toHaveAttribute("aria-pressed", "true");
});

test("a moment in the address is where the cursor starts", async ({ page, server }) => {
  await signIn(page, server);
  const twentyMinutesAgo = new Date(Date.now() - 20 * 60e3).toISOString();
  await page.goto(`${server.url}/trends?range=1h&at=${encodeURIComponent(twentyMinutesAgo)}`);

  await expect(page.getByRole("slider", { name: "API latency over the last 1h" })).toHaveAttribute(
    "aria-valuenow",
    /^23[7-9]$/,
  );
  await expect(page.getByText(/one value every/)).toBeHidden();

  // Another range has no such moment, so the address forgets it.
  await page.getByRole("group", { name: "Range" }).getByRole("button", { name: "7d" }).click();
  await expect(page).toHaveURL(/\/trends\?range=7d$/);
  await expect(page.getByText("one value every 15 min, kept by this server")).toBeVisible();
});

// The server reads its counters every ten seconds and a value is the
// difference of two readings, so the first one is there within twenty.
test("what the server measured turns up, and reads as a table too", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/trends`);

  const memory = page.getByRole("region", { name: "Memory" });
  await expect(memory.getByText(/MiB resident/)).toBeVisible({ timeout: 40_000 });

  await memory.getByText("As a table").click();
  const row = memory.getByRole("row", { name: /resident/ });
  await expect(row).toContainText("MiB");
});

test("one cursor reads the same moment in every chart", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/trends`);

  const queries = page.getByRole("slider", { name: "DNS queries over the last 1h" });
  const memory = page.getByRole("slider", { name: "Memory over the last 1h" });

  await queries.focus();
  await page.keyboard.press("ArrowLeft");
  await expect(queries).toHaveAttribute("aria-valuenow", "358");
  await expect(memory).toHaveAttribute("aria-valuenow", "358");
  await expect(page.getByText("one value every 10 s")).toBeHidden();

  await page.keyboard.press("Escape");
  await expect(page.getByText("one value every 10 s, kept by this server")).toBeVisible();
});

test("the trends say what this process has answered since it started", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/trends`);

  // Exact, because the charts have headings of their own, such as "DNS latency".
  for (const name of ["Answers", "Questions", "Latency"]) {
    await expect(page.getByRole("heading", { name, exact: true })).toBeVisible();
  }
});

test("the overview draws DNS over the day, and leads to the rest", async ({ page, server }) => {
  await signIn(page, server);

  const trends = page.getByRole("region", { name: "Trends" });
  await expect(trends.getByRole("slider")).toHaveCount(3);
  for (const title of ["DNS queries", "DNS answers that failed", "DNS latency"]) {
    await expect(trends.getByRole("slider", { name: `${title} over the last 1d` })).toBeVisible();
  }
  // No range to choose here: that is what the trends page is for.
  await expect(page.getByRole("group", { name: "Range" })).toHaveCount(0);

  await trends.getByRole("link", { name: "All trends" }).click();
  await expect(page).toHaveURL(/\/trends\?range=1d$/);
  await expect(page.getByRole("slider", { name: "API latency over the last 1d" })).toBeVisible();
});
