/**
 * The record editor, and the reverse automation it is there to make visible.
 */

import { request } from "@playwright/test";

import { assemble, disassemble, shapes } from "#lib/rdata.ts";

import { expect, hold, meanwhile, reset, seed, signIn, test } from "./fixtures";

test.describe.configure({ mode: "serial" });

/** at is the record page for a zone, by apex. */
const at = (base: string, apex: string) => `${base}/zones/${encodeURIComponent(apex)}`;

// The suite shares one server, so this file says what it starts from: a
// forward zone, and the reverse zone for one of the two networks used below —
// so both "the PTR was written" and "there is no zone for it" are reachable.
let example: string;

test.beforeAll(async ({ server }) => {
  await reset(server);
  example = String((await seed(server, "POST", "/zones", { name: "example.com", defaultTtl: 3600 })).id);
  await seed(server, "POST", "/zones", { name: "0.168.192.in-addr.arpa" });
});

test("the records are listed, and the apex is written once", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await expect(page.getByRole("columnheader", { name: "Data" })).toBeVisible();

  // A new zone has its name server. The start of authority is deliberately not
  // in here: it belongs to the zone rather than being a record in it, which is
  // why it is on the Settings tab and why the API's listing leaves it out.
  await expect(page.getByRole("cell", { name: "NS", exact: true })).toBeVisible();
  // The apex is written as @, the way a zonefile does.
  await expect(page.getByRole("cell", { name: "@", exact: true })).toBeVisible();
  await expect(page.getByRole("cell", { name: "SOA", exact: true })).toHaveCount(0);
});

test("an address writes its PTR, and the interface says so", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByRole("button", { name: "+ New record" }).click();
  await page.getByLabel("Name", { exact: true }).fill("printer");
  await page.getByLabel("Address", { exact: true }).fill("192.168.0.44");
  await page.getByRole("button", { name: "Add record" }).click();

  // Not a log line and not a toast that disappears: what the write caused is
  // on the screen, because automation nobody can see is automation being done
  // to you.
  await expect(page.getByText("44.0.168.192.in-addr.arpa.")).toBeVisible();
  await expect(page.getByText("printer.example.com.").first()).toBeVisible();
});

test("an address with no reverse zone says which one is missing", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByRole("button", { name: "+ New record" }).click();
  await page.getByLabel("Name", { exact: true }).fill("offsite");
  await page.getByLabel("Address", { exact: true }).fill("203.0.113.9");
  await page.getByRole("button", { name: "Add record" }).click();

  // D6: a reverse zone is offered, never conjured.
  await expect(page.getByText("113.0.203.in-addr.arpa")).toBeVisible();
  await expect(page.getByText("No zone")).toBeVisible();
});

test("an address whose reverse name is delegated says where its PTR belongs", async ({
  page,
  server,
}) => {
  const reverse = await seed(server, "POST", "/zones", { name: "77.10.in-addr.arpa" });
  await seed(server, "POST", `/zones/${reverse.id}/records`, {
    name: "1.77.10.in-addr.arpa.",
    type: "NS",
    data: "ns.branch.example.",
  });

  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));
  await page.getByRole("button", { name: "+ New record" }).click();
  await page.getByLabel("Name", { exact: true }).fill("branch");
  await page.getByLabel("Address", { exact: true }).fill("10.77.1.9");
  await page.getByRole("button", { name: "Add record" }).click();

  await expect(page.getByText("is delegated at 1.77.10.in-addr.arpa.")).toBeVisible();
});

test("a second name for one address is refused the PTR, not the record", async ({
  page,
  server,
}) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByRole("button", { name: "+ New record" }).click();
  await page.getByLabel("Name", { exact: true }).fill("scanner");
  await page.getByLabel("Address", { exact: true }).fill("192.168.0.44");
  await page.getByRole("button", { name: "Add record" }).click();

  // D3: first-wins, and never silent. The A record is still written.
  await expect(page.getByText("Kept")).toBeVisible();
  await expect(page.getByText("still points at")).toBeVisible();
  await expect(page.getByRole("cell", { name: "192.168.0.44" }).first()).toBeVisible();
});

test("a generated record is not edited in place, it is taken over", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "0.168.192.in-addr.arpa."));

  await page.getByRole("button", { name: /^Edit 44\./ }).click();

  // D4: the way out of the automation is to detach, and the dialog offers it
  // rather than refusing with an error after the fact.
  await expect(page.getByText("This server maintains this record")).toBeVisible();
  // Named, not identified: a ULID tells a person nothing about which record
  // they would have to change instead.
  await expect(page.getByText("printer.example.com. 3600 IN A 192.168.0.44")).toBeVisible();
  await expect(page.getByLabel("Points at", { exact: true })).toBeDisabled();

  await page.getByRole("button", { name: "Take it over" }).click();
  await expect(page.getByLabel("Points at", { exact: true })).toBeEnabled();

  await page.getByLabel("Points at", { exact: true }).fill("printer.internal.example.");
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByRole("cell", { name: "printer.internal.example." })).toBeVisible();
});

test("a record can be deleted", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByRole("button", { name: /^Delete offsite\.example\.com\. A$/ }).click();
  await page.getByRole("button", { name: "Delete record" }).click();

  await expect(page.getByRole("cell", { name: "203.0.113.9" })).toHaveCount(0);
});

// The search is the server's, so it reaches records this page never loaded.
// A filter over the loaded page would be a filter that lies as soon as a zone
// is bigger than one page.
test("the search narrows the whole zone, not the page", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  const search = page.getByLabel("Search records");
  await search.fill("192.168.0.44");
  await expect(page.getByRole("cell", { name: "192.168.0.44" }).first()).toBeVisible();
  await expect(page.getByRole("cell", { name: "NS", exact: true })).toHaveCount(0);

  await search.fill("nothing-like-this");
  await expect(page.getByRole("heading", { name: "Nothing matches" })).toBeVisible();
});

// Answers come back in the order the server has them, which need not be the
// order they were asked in.
test("an older search that answers late changes nothing", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));
  await expect(page.getByRole("cell", { name: "NS", exact: true })).toBeVisible();

  const late = await hold(page, /\/records\?.*search=scan(&|$)/);
  const search = page.getByLabel("Search records");
  await search.fill("scan");
  await late.asked;
  await search.fill("printer");
  const scanner = page.getByRole("cell", { name: "scanner", exact: true });
  await expect(scanner).toHaveCount(0);
  await late.release();
  await expect(scanner).toHaveCount(0);
  await expect(page.getByRole("cell", { name: "printer", exact: true })).toBeVisible();
});

test("a zone left behind does not show its records in the next", async ({ page, server }) => {
  await signIn(page, server);
  const late = await hold(page, new RegExp(`/zones/${example}/records\\?`));
  await page.goto(at(server.url, "example.com."));
  await late.asked;

  await page.keyboard.press("Control+k");
  await page.getByRole("textbox", { name: "Command" }).fill("0.168.192");
  await page.getByRole("dialog", { name: "Commands" }).getByRole("button", { name: /0\.168\.192/ }).first().click();
  await expect(page).toHaveURL(/0\.168\.192\.in-addr\.arpa\.$/);
  await expect(page.getByRole("cell", { name: "44", exact: true })).toBeVisible();
  await late.release();
  await expect(page.getByRole("cell", { name: "scanner", exact: true })).toHaveCount(0);
  await expect(page.getByRole("cell", { name: "44", exact: true })).toBeVisible();
});

test("the type filter is the server's too", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByLabel("Type").selectOption("A");
  await expect(page.getByRole("cell", { name: "A", exact: true }).first()).toBeVisible();
  await expect(page.getByRole("cell", { name: "NS", exact: true })).toHaveCount(0);
});

// A listing that fits on one page has no way through it to offer.
test("a short listing has no pager", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await expect(page.getByRole("columnheader", { name: "Data" })).toBeVisible();
  await expect(page.getByLabel("per page")).toHaveCount(0);
});

// A page is a page: the size is a real limit and Next is real navigation.
test("a long listing pages", async ({ page, server }) => {
  // More than the 250 a page holds unless asked otherwise, in one request.
  const zonefile = [
    "$ORIGIN many.example.",
    "$TTL 3600",
    "@ IN SOA ns1.elsewhere.example. hostmaster.many.example. 1 3600 600 604800 300",
    "@ IN NS ns1.elsewhere.example.",
    ...Array.from({ length: 300 }, (_, i) => `host${i} IN TXT "${i}"`),
  ].join("\n");
  const context = await request.newContext({
    baseURL: server.url,
    extraHTTPHeaders: { Authorization: `Bearer ${server.token}` },
  });
  const imported = await context.post("/api/v1/zones/import", {
    headers: { "Content-Type": "text/dns" },
    data: zonefile,
  });
  expect(imported.ok()).toBe(true);
  await context.dispose();

  await signIn(page, server);
  await page.goto(at(server.url, "many.example."));

  await page.getByLabel("per page").selectOption("100");
  await expect(page.getByText("page 1", { exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "Previous" })).toBeDisabled();

  await page.getByRole("button", { name: "Next" }).click();
  await expect(page.getByText("page 2", { exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "Previous" })).toBeEnabled();
});

// A change leaves the listing on the page it was made on, and reads it once.
test("a change stays on its page", async ({ page, server }) => {
  const zone = await seed(server, "POST", "/zones", { name: "brim.example" });
  await seed(server, "PUT", `/zones/${zone.id}/rrsets`, {
    rrsets: Array.from({ length: 251 }, (_, i) => ({
      name: `host${String(i).padStart(3, "0")}.brim.example.`,
      type: "TXT",
      ttl: 300,
      records: [{ data: `"${i}"` }],
    })),
  });
  await signIn(page, server);
  await page.goto(at(server.url, "brim.example."));
  await page.getByRole("button", { name: "Next" }).click();
  const rows = page.getByRole("button", { name: /^Delete / });
  await expect(rows).toHaveCount(2);

  const read: string[] = [];
  page.on("request", (r) => r.url().includes("/records?") && read.push(r.url()));
  /** settled is the zone read again after a change, which used to start the records over. */
  const settled = () => page.waitForResponse((r) => new URL(r.url()).pathname === "/api/v1/zones");

  await page.getByRole("button", { name: "Edit host250.brim.example. TXT" }).click();
  await page.getByRole("dialog").getByLabel("TTL").fill("600");
  let zoneRead = settled();
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await zoneRead;
  await page.waitForTimeout(300);
  await expect(page.getByText("page 2", { exact: true })).toBeVisible();
  expect(read).toHaveLength(1);

  zoneRead = settled();
  await rows.first().click();
  await page.getByRole("button", { name: "Delete record" }).click();
  await zoneRead;
  await page.waitForTimeout(300);
  await expect(page.getByText("page 2", { exact: true })).toBeVisible();
  await expect(rows).toHaveCount(1);
  expect(read).toHaveLength(2);

  // The last row of the last page takes the page with it.
  await rows.first().click();
  await page.getByRole("button", { name: "Delete record" }).click();
  await expect(rows).toHaveCount(250);
});

// A name server inside the zone it serves needs an address in that zone, or a
// resolver referred to it is told the name does not exist. Nothing else about
// the zone looks wrong, which is what makes it worth saying out loud.
test("a name server with no address is called out", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await expect(page.getByText("A name server here has no address")).toBeVisible();
  await expect(page.getByText("ns1.example.com.").first()).toBeVisible();

  // And it can be fixed from where it is said.
  await page.getByRole("button", { name: "Add its address" }).click();
  await expect(page.getByLabel("Name", { exact: true })).toHaveValue("ns1");
  await page.getByLabel("Address", { exact: true }).fill("192.168.0.2");
  await page.getByRole("button", { name: "Add record" }).click();

  await expect(page.getByText("A name server here has no address")).toHaveCount(0);
});

// "10 60 5060 pbx.example.com." is four things with names, and asking somebody
// to remember the order is asking them to learn zonefile syntax: the one
// thing this product promises they will not have to.
test("a record's data is the parts it is made of", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByRole("button", { name: "+ New record" }).click();
  await page.getByLabel("Name", { exact: true }).fill("_sip._tcp");
  await page.getByRole("combobox", { name: "Type", exact: true }).fill("SRV");

  // Four fields with names, not one box wanting an order.
  await page.getByLabel("Priority").fill("10");
  await page.getByLabel("Weight").fill("60");
  await page.getByLabel("Port").fill("5060");
  await page.getByLabel("Target").fill("pbx.example.com.");

  // And it shows what it is assembling, so the syntax is learnable rather
  // than hidden.
  await expect(page.getByText("10 60 5060 pbx.example.com.")).toBeVisible();

  await page.getByRole("button", { name: "Add record" }).click();
  await expect(page.getByRole("cell", { name: "10 60 5060 pbx.example.com." })).toBeVisible();
});

test("quoting is added rather than asked for", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByRole("button", { name: "+ New record" }).click();
  await page.getByLabel("Name", { exact: true }).fill("_dmarc");
  await page.getByRole("combobox", { name: "Type", exact: true }).fill("TXT");
  await page.getByLabel("Text").fill("v=DMARC1; p=none");

  await page.getByRole("button", { name: "Add record" }).click();
  // Stored as a character-string of RFC 1035 §3.3.14, which nobody had to type.
  await expect(page.getByRole("cell", { name: '"v=DMARC1; p=none"' })).toBeVisible();
});

test("editing an existing record opens it as its parts", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByRole("button", { name: /^Edit _sip\._tcp\.example\.com\. SRV$/ }).click();

  await expect(page.getByLabel("Priority")).toHaveValue("10");
  await expect(page.getByLabel("Port")).toHaveValue("5060");
  await expect(page.getByLabel("Target")).toHaveValue("pbx.example.com.");

  await page.getByLabel("Port").fill("5061");
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByRole("cell", { name: "10 60 5061 pbx.example.com." })).toBeVisible();
});

test("the parts give back the line they came from, or are not offered", () => {
  const long = `v=DKIM1; k=rsa; p=${"A".repeat(400)}`;
  for (const [type, line, parts] of [
    ["TXT", `"${long.slice(0, 255)}" "${long.slice(255)}"`, [long]],
    ["TXT", String.raw`"gr\195\188n \"and\" a \\"`, ['grün "and" a \\']],
    ["HINFO", '"Intel Xeon" "Debian GNU/Linux"', ["Intel Xeon", "Debian GNU/Linux"]],
    ["CAA", '0 issue "ca.example; account=1"', ["0", "issue", "ca.example; account=1"]],
    ["HTTPS", '1 . alpn="h2,h3" port="8443"', ["1", ".", 'alpn="h2,h3" port="8443"']],
    ["MX", "10 mail.example.com.", ["10", "mail.example.com."]],
  ] as const) {
    const shape = shapes[type]!;
    expect(disassemble(shape, line), line).toEqual(parts);
    expect(assemble(shape, [...parts]), line).toBe(line);
  }

  // Two strings that are not one cut at the limit, octets that are no text, a
  // line break, a space at the end, nothing at all, and quotes of the text's own.
  for (const line of ['"one" "two"', String.raw`"\255"`, String.raw`"a\010b"`, '"a "', '""', String.raw`"\"a\""`]) {
    expect(disassemble(shapes.TXT!, line), line).toBeUndefined();
  }
  // A line without quotes is one somebody typed, and the field adds them.
  expect(disassemble(shapes.TXT!, "v=spf1 mx -all")).toEqual(["v=spf1 mx -all"]);
});

test("a long text is edited without its seams", async ({ page, server }) => {
  const long = `v=DKIM1; k=rsa; p=${"A".repeat(400)}`;
  await seed(server, "POST", `/zones/${example}/records`, {
    name: "key._domainkey.example.com.",
    type: "TXT",
    data: `"${long}"`,
  });
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByRole("button", { name: /^Edit key\._domainkey/ }).click();
  await expect(page.getByLabel("Text")).toHaveValue(long);
  await page.getByLabel("Text").fill(`${long}B`);
  await page.getByRole("button", { name: "Save", exact: true }).click();
  const now = `${long}B`;
  await expect(
    page.getByRole("cell", { name: `"${now.slice(0, 255)}" "${now.slice(255)}"` }),
  ).toBeVisible();
});

test("a text the field cannot show whole is edited as its line", async ({ page, server }) => {
  await seed(server, "POST", `/zones/${example}/records`, {
    name: "parts.example.com.",
    type: "TXT",
    data: '"one" "two"',
  });
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByRole("button", { name: /^Edit parts\.example/ }).click();
  await expect(page.getByLabel("Data", { exact: true })).toHaveValue('"one" "two"');
  await expect(page.getByText("The fields cannot show all of this value")).toBeVisible();
  await expect(page.getByRole("button", { name: "Back to the fields" })).toHaveCount(0);

  await page.getByLabel("Data", { exact: true }).fill('"one" "three"');
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByRole("cell", { name: '"one" "three"' })).toBeVisible();
});

// A type this interface has never heard of still works, which is the case that
// must not break: the server stores anything, including TYPE<number>.
test("an unknown type falls back to one box", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByRole("button", { name: "+ New record" }).click();
  await page.getByLabel("Name", { exact: true }).fill("odd");
  await page.getByRole("combobox", { name: "Type", exact: true }).fill("TYPE65534");
  // Here, and only here, the form of RFC 3597 is worth a sentence.
  await expect(page.getByText("Not one this list knows")).toBeVisible();
  await page.getByLabel("Data", { exact: true }).fill("\\# 3 010203");

  await page.getByRole("button", { name: "Add record" }).click();
  await expect(page.getByRole("cell", { name: "\\# 3 010203" })).toBeVisible();
});

// Picking a type has to close the list. It did not: choose() closed it and then
// handed focus back to the input, and focus() dispatches synchronously, so the
// onfocus handler reopened it before the click had finished. The list stayed up
// until you clicked somewhere else.
test("the type list closes when a type is picked", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByRole("button", { name: "+ New record" }).click();
  const type = page.getByRole("combobox", { name: "Type", exact: true });
  const list = page.getByRole("listbox");

  await type.click();
  await expect(list).toBeVisible();

  // Scoped to the list: the page's own "filter by type" select has an option
  // of the same name.
  await list.getByRole("option", { name: "MX", exact: true }).click();

  await expect(list).toBeHidden();
  await expect(type).toHaveValue("MX");
  // Focus stays on the field, which is why it was handed back in the first
  // place: the next thing typed belongs there.
  await expect(type).toBeFocused();

  // And it opens again on the next click. Closing it broke this at first: the
  // field still had focus, so clicking it fired no focus event, and opening
  // hung on focus alone. The field looked dead until you clicked away and back.
  await type.click();
  await expect(list).toBeVisible();
});

test("Tab leaves the type for the next field", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByRole("button", { name: "+ New record" }).click();
  await page.getByLabel("Name", { exact: true }).focus();
  await page.keyboard.press("Tab");
  await expect(page.getByRole("combobox", { name: "Type", exact: true })).toBeFocused();
  await expect(page.getByRole("listbox")).toBeVisible();
  await page.keyboard.press("Tab");
  await expect(page.getByRole("listbox")).toBeHidden();
  await expect(page.getByRole("dialog").getByLabel("Address", { exact: true })).toBeFocused();
});

// An address that is not one is said so as the field is left, in the words
// the server would use, rather than after a round trip.
test("an address that is not one is said so before it is sent", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByRole("button", { name: "+ New record" }).click();
  await page.getByLabel("Name", { exact: true }).fill("broken");
  await page.getByRole("combobox", { name: "Type", exact: true }).fill("A");
  // A type everybody knows needs no word about RFC 3597.
  await expect(page.getByText("Not one this list knows")).toHaveCount(0);

  await page.getByLabel("Address").fill("1.2.3");
  await page.getByLabel("Name", { exact: true }).focus();
  await expect(page.getByText('"1.2.3" is not an IPv4 address')).toBeVisible();
  await expect(page.getByRole("button", { name: "Add record" })).toBeDisabled();

  await page.getByLabel("Address").fill("192.0.2.99");
  await expect(page.getByText('"1.2.3" is not an IPv4 address')).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Add record" })).toBeEnabled();
});

// D57: the page read the zone at one version, and somebody changed it before
// the new record was sent. The write is refused rather than made over that
// change, and what was typed is still there to send once the page has read
// the zone again.
test("a record added over a change made meanwhile is refused", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));
  await expect(page.getByRole("cell", { name: "NS", exact: true })).toBeVisible();

  await page.getByRole("button", { name: "+ New record" }).click();
  await page.getByLabel("Name", { exact: true }).fill("late");
  await page.getByLabel("Address", { exact: true }).fill("203.0.113.20");
  await meanwhile(server, "example.com.", "meanwhile");
  await page.getByRole("button", { name: "Add record" }).click();

  await expect(page.getByText("This zone was changed after this page read it")).toBeVisible();
  await expect(page.getByLabel("Address", { exact: true })).toHaveValue("203.0.113.20");

  await page.getByRole("button", { name: "Reload" }).click();
  await page.getByRole("button", { name: "Add record" }).click();
  await expect(page.getByRole("cell", { name: "203.0.113.20" })).toBeVisible();
  await expect(page.getByRole("cell", { name: '"written elsewhere"' })).toBeVisible();
});

test("a TTL that is not a number of seconds is said so before it is sent", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  const ttl = page.getByLabel("TTL", { exact: true });
  const said = page.getByText("This has to be a whole number of seconds");
  await page.getByRole("button", { name: /^Edit scanner\.example\.com\. A$/ }).click();
  for (const typed of ["", "1h"]) {
    await ttl.fill(typed);
    await expect(said).toBeVisible();
    await expect(page.getByRole("button", { name: "Save", exact: true })).toBeDisabled();
  }
  await page.getByRole("button", { name: "Cancel" }).click();

  // A new record may leave it out: that is the zone's default.
  await page.getByRole("button", { name: "+ New record" }).click();
  await page.getByLabel("Name", { exact: true }).fill("short");
  await page.getByLabel("Address", { exact: true }).fill("203.0.113.21");
  const add = page.getByRole("button", { name: "Add record" });
  await expect(add).toBeEnabled();
  await ttl.fill("5m");
  await expect(said).toBeVisible();
  await expect(add).toBeDisabled();
});

// Reloading after a refusal must not turn the next click into the overwrite the
// refusal was there to stop.
test("a field nobody touched takes what somebody else wrote", async ({ page, server }) => {
  const made = (await seed(server, "POST", `/zones/${example}/records`, {
    name: "both.example.com.",
    type: "A",
    data: "203.0.113.30",
  })) as { record: { id: string } };
  await signIn(page, server);
  await page.goto(at(server.url, "example.com."));

  await page.getByRole("button", { name: "Edit both.example.com. A" }).click();
  await page.getByLabel("TTL", { exact: true }).fill("77");
  await seed(server, "PATCH", `/records/${made.record.id}`, { data: "203.0.113.99" });
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await page.getByRole("button", { name: "Reload" }).click();

  await expect(page.getByText("both.example.com. 3600 IN A 203.0.113.99")).toBeVisible();
  await expect(page.getByLabel("Address", { exact: true })).toHaveValue("203.0.113.99");
  await expect(page.getByLabel("TTL", { exact: true })).toHaveValue("77");
  await page.getByRole("button", { name: "Save", exact: true }).click();
  const row = page.getByRole("row", { name: /both/ });
  await expect(row.getByRole("cell", { name: "77", exact: true })).toBeVisible();
  await expect(row.getByRole("cell", { name: "203.0.113.99" })).toBeVisible();
});
