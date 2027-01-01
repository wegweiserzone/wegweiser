/**
 * The live query tail.
 */

import { createSocket } from "node:dgram";

import { expect, reset, seed, signIn, test } from "./fixtures";
import { started } from "./server";

test.describe.configure({ mode: "serial" });

test.beforeAll(async ({ server }) => {
  await reset(server);
  await seed(server, "POST", "/zones", { name: "example.com" });
});

/**
 * ask sends one query for an address to the server's own DNS port and waits
 * for the answer. Written out here rather than handed to dig, so that the
 * stream is tested wherever the suite runs, not only where dig is installed.
 *
 * forClient, an IPv4 address, makes the query the one a resolver in front
 * sends on a client's behalf: an OPT record carrying the client subnet option
 * of RFC 7871 with the whole address in it.
 */
async function ask(name: string, forClient?: string): Promise<void> {
  const { dns } = started();
  const { host, port } = address(dns);
  const query = question(name, forClient);

  const socket = createSocket("udp4");
  try {
    await new Promise<void>((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error(`${dns} did not answer ${name}`)), 2000);
      socket.once("message", () => {
        clearTimeout(timer);
        resolve();
      });
      socket.send(query, port, host);
    });
  } finally {
    socket.close();
  }
}

/** flood sends count queries over about two seconds and waits for no answers. */
async function flood(name: string, count: number): Promise<void> {
  const { host, port } = address(started().dns);
  const query = question(name);
  const socket = createSocket("udp4");
  try {
    for (let i = 0; i < 20; i++) {
      for (let j = 0; j < count / 20; j++) socket.send(query, port, host);
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
  } finally {
    socket.close();
  }
}

/** address splits host:port, where the host may be an IPv6 one. */
function address(dns: string): { host: string; port: number } {
  const at = dns.lastIndexOf(":");
  return { host: dns.slice(0, at), port: Number(dns.slice(at + 1)) };
}

/** question is the message ask sends. */
function question(name: string, forClient?: string): Buffer {
  const labels = name
    .split(".")
    .filter(Boolean)
    .map((label) => Buffer.concat([Buffer.from([label.length]), Buffer.from(label)]));
  const additional = forClient
    ? Buffer.from([
        // The root, type OPT, a 1232-octet payload, no extended flags, and 12
        // octets of options: code 8, length 8, family 1, source /32, scope 0.
        0, 0, 41, 0x04, 0xd0, 0, 0, 0, 0, 0, 12, 0, 8, 0, 8, 0, 1, 32, 0,
        ...forClient.split(".").map(Number),
      ])
    : Buffer.alloc(0);
  return Buffer.concat([
    // An identifier, recursion desired, one question, and the OPT if there is one.
    Buffer.from([0x57, 0x47, 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, forClient ? 1 : 0]),
    ...labels,
    // The root, then type A in class IN.
    Buffer.from([0, 0, 1, 0, 1]),
    additional,
  ]);
}

test("the stream says it is live before anything is asked", async ({ page, server }) => {
  await signIn(page, server);
  await page.getByRole("link", { name: "Query stream" }).click();

  await expect(page.getByRole("heading", { name: "Query stream" })).toBeVisible();
  await expect(page.getByText("Live", { exact: true })).toBeVisible();

  // An idle server is not an error, and the empty state says what to do about
  // it rather than leaving a blank table.
  await expect(page.getByRole("heading", { name: "Nothing is being asked" })).toBeVisible();
});

test("a query appears as it is answered", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/stream`);
  await expect(page.getByText("Live", { exact: true })).toBeVisible();

  await ask("www.example.com");

  await expect(page.getByRole("cell", { name: "www.example.com." })).toBeVisible();
  // NOERROR is the zone's own name; the server answers it authoritatively.
  await expect(page.getByText("NOERROR").first()).toBeVisible();
});

test("the queries per second go back to none when nothing is asked any more", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/stream`);
  await expect(page.getByText("Live", { exact: true })).toBeVisible();

  await ask("www.example.com");
  await expect(page.getByText(/^0 \/s · peak [1-9]/)).toBeVisible();
});

test("a name this server does not hold is shown as refused", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/stream`);
  await expect(page.getByText("Live", { exact: true })).toBeVisible();

  await ask("somewhere.else.invalid");

  await expect(page.getByText("REFUSED").first()).toBeVisible();
});

test("the filter is the server's, so changing it reopens the stream", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/stream`);
  await expect(page.getByText("Live", { exact: true })).toBeVisible();

  await page.getByLabel("Watch a name and everything below it").fill("example.com");
  // The rows collected under the old filter are gone: this is a live view of
  // one thing, not a search over what was collected under another. And the
  // empty table blames the filter, not the server.
  await expect(page.getByRole("heading", { name: "Nothing matches yet" })).toBeVisible();

  await ask("filtered.example.com");
  await expect(page.getByRole("cell", { name: "filtered.example.com." })).toBeVisible();

  await ask("outside.invalid");
  await expect(page.getByRole("cell", { name: "outside.invalid." })).toHaveCount(0);
});

test("a stream tried again is the only one", async ({ page, server }) => {
  await signIn(page, server);
  await page.route(/\/queries\/stream/, (route) => route.abort(), { times: 1 });
  await page.getByRole("link", { name: "Query stream" }).click();
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(page.getByText("Live", { exact: true })).toBeVisible();

  // The filter ends the stream before it, so what it leaves out stays out.
  await page.getByLabel("Watch a name and everything below it").fill("only.example.com");
  await expect(page.getByText("Live", { exact: true })).toBeVisible();
  await ask("other.example.com");
  await ask("only.example.com");
  await expect(page.getByRole("link", { name: "only.example.com." })).toHaveCount(1);
  await expect(page.getByRole("link", { name: "other.example.com." })).toHaveCount(0);
});

test("pausing holds the table and says what was missed", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/stream`);
  await expect(page.getByText("Live", { exact: true })).toBeVisible();

  await ask("before.example.com");
  await expect(page.getByRole("cell", { name: "before.example.com." })).toBeVisible();

  await page.getByRole("button", { name: "Pause" }).click();
  await expect(page.getByText("Paused")).toBeVisible();

  await ask("during.example.com");
  await expect(page.getByText("arrived while paused")).toBeVisible();
  // The table did not move.
  await expect(page.getByRole("cell", { name: "during.example.com." })).toHaveCount(0);

  await page.getByRole("button", { name: "Resume" }).click();
  await expect(page.getByText("Live", { exact: true })).toBeVisible();
});

test("a filter that matches nothing can be cleared from the empty table", async ({
  page,
  server,
}) => {
  await signIn(page, server);
  await page.goto(`${server.url}/stream`);
  await page.getByRole("button", { name: "SERVFAIL" }).click();

  await expect(page.getByRole("heading", { name: "Nothing matches yet" })).toBeVisible();
  await page.getByRole("button", { name: "Clear the filter" }).click();
  await expect(page.getByRole("button", { name: "SERVFAIL" })).toHaveAttribute(
    "aria-pressed",
    "false",
  );
  await expect(page.getByRole("heading", { name: "Nothing is being asked" })).toBeVisible();
});

// D9: past the cap the stream samples, and the rate above it still has to be the
// rate the server is asked at rather than the rate of what it sends here.
test("the rate counts the queries sampling leaves out", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/stream`);
  await expect(page.getByText("Live", { exact: true })).toBeVisible();

  await flood("flood.example.com", 3000);

  await expect(page.getByText("Sampling", { exact: true })).toBeVisible();
  // The stream sends a few hundred of these a second at the very most, so a
  // peak near the fifteen hundred asked is one that counted the rest.
  await expect
    .poll(async () => {
      const text = await page.getByText(/peak [\d,]+/).textContent();
      return Number(/peak ([\d,]+)/.exec(text ?? "")?.[1]?.replaceAll(",", "") ?? 0);
    })
    .toBeGreaterThan(1000);
});

// D50, end to end: a resolver named in the settings asks on a client's behalf,
// and the stream shows the client, with the resolver beside it.
test("a query a believed resolver asks for a client shows the client", async ({
  page,
  server,
}) => {
  await seed(server, "PATCH", "/settings", { resolvers: ["127.0.0.1"] });
  try {
    await signIn(page, server);
    await page.goto(`${server.url}/stream`);
    await expect(page.getByText("Live", { exact: true })).toBeVisible();

    // The width of a small laptop, and a name as long as the column shows.
    await page.setViewportSize({ width: 1200, height: 660 });
    await ask("a-name-as-long-as-the-column-shows.example.com", "192.168.1.23");

    const from = page.getByRole("cell", { name: /192\.168\.1\.23\s+via 127\.0\.0\.1/ });
    await expect(from).toBeVisible();
    // Both addresses take room, and the row stays one line high all the same.
    expect((await from.boundingBox())?.height).toBeLessThan(40);
  } finally {
    await seed(server, "PATCH", "/settings", { resolvers: [] });
  }
});
