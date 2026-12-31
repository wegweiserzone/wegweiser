<script lang="ts">
  /**
   * The last whole days beside as many before them (D66), to read here or on
   * paper. The range is in the address, so a link leads to the same report.
   */
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { ApiError } from "#lib/api/index.ts";
  import { exact } from "#lib/format.ts";
  import { changed, lasted, loadReport, long, queriesADay, ranges } from "#lib/report.ts";
  import type { Report, ReportPeriod, ReportRange } from "#lib/report.ts";
  import { share } from "#lib/traffic.ts";
  import { millis, value } from "#lib/trends.ts";
  import type { Chart } from "#lib/trends.ts";
  import Bar from "#lib/components/Bar.svelte";
  import Button from "#lib/components/Button.svelte";
  import Chip from "#lib/components/Chip.svelte";
  import Empty from "#lib/components/Empty.svelte";
  import Metric from "#lib/components/Metric.svelte";
  import Notice from "#lib/components/Notice.svelte";
  import Table from "#lib/components/Table.svelte";
  import TopList from "#lib/components/TopList.svelte";
  import TrendChart from "#lib/components/TrendChart.svelte";

  let range = $state<ReportRange>(ranges.find((r) => r === page.url.searchParams.get("range")) ?? "7d");
  let report = $state<Report | null>(null);
  let trouble = $state<string | null>(null);
  let cursor = $state<number | null>(null);
  let every = $state(false);

  $effect(() => {
    const wanted = range;
    cursor = null;
    loadReport(wanted)
      .then((got) => {
        // An answer for a range somebody has since moved away from is not shown.
        if (wanted !== range) return;
        report = got;
        trouble = null;
      })
      .catch((err: unknown) => {
        trouble = err instanceof ApiError ? (err.detail ?? err.title) : "The report could not be read.";
      });
  });

  function choose(r: ReportRange) {
    range = r;
    const url = new URL(page.url.href);
    url.searchParams.set("range", r);
    void goto(url, { state: page.state, shallow: true, replace: true });
  }

  const number = (n: number) => n.toLocaleString("en");
  const day = (d: string) =>
    new Date(d).toLocaleDateString(undefined, { month: "short", day: "numeric", timeZone: "UTC" });

  const now = $derived(report?.period);
  const before = $derived(report?.before);
  /** dates are the first day of the report and the last. */
  const dates = $derived(
    now &&
      new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeZone: "UTC" }).formatRange(
        new Date(now.days[0]!.day),
        new Date(now.days.at(-1)!.day),
      ),
  );
  const missing = $derived((report?.members ?? []).filter((m) => m.trouble));
  const there = $derived((report?.members ?? []).filter((m) => !m.trouble));
  const recorded = $derived((now?.days ?? []).filter((d) => d.recorded > 0).length);
  /** first is when the first day this server was there for is over. */
  const first = $derived(report && exact(new Date(new Date(report.to).getTime() + 86_400e3).toISOString()));

  /** grew is a change worth saying beside a number, and nothing where there is none. */
  function grew(n: number, was: number | undefined): string | undefined {
    const by = was === undefined ? "same" : changed(n, was);
    return by === "same" || by === "—" ? undefined : by;
  }

  /** shown is the range the report on the page is of, which is the old one until a new one is read. */
  const shown = $derived(report?.range ?? range);
  const chart = $derived<Chart>({
    title: shown === "1y" ? "Queries a day, by week" : "Queries a day",
    group: "DNS",
    columns: true,
    mean: true,
    none: "No queries in these days.",
    lines: [
      { name: "now", label: `in these ${long[shown]}`, tone: "mute" },
      { name: "before", label: `in the ${long[shown]} before`, tone: "ink", across: true },
    ],
  });

  interface Figure {
    label: string;
    say: (p: ReportPeriod) => string;
    /** count is what the change is read from, where it says something. */
    count?: (p: ReportPeriod) => number;
  }
  const counted = (label: string, count: (p: ReportPeriod) => number): Figure => ({
    label,
    say: (p) => number(count(p)),
    count,
  });
  const answered = (label: string, count: (p: ReportPeriod) => number): Figure => ({
    label,
    say: (p) => (count(p) === 0 ? "none" : share(count(p), p.queries)),
  });
  type Timed = "dnsLatency" | "apiLatency" | "writeLatency";
  const timed = (label: string, of: Timed, q: "p50" | "p99"): Figure => ({
    label,
    say: (p) => (p[of] ? took(p[of][q]) : "—"),
  });
  /** took is a duration, with its digits below a millisecond too, where most answers are. */
  const took = (ms: number) => (ms < 1 ? `${value(ms, "ms")} ms` : millis(ms));

  const dns = [
    counted("Answered", (p) => p.queries),
    answered("NXDOMAIN", (p) => p.nxdomain),
    answered("REFUSED", (p) => p.refused),
    answered("SERVFAIL", (p) => p.servfail),
    counted("Dropped", (p) => p.dropped),
    timed("Median latency", "dnsLatency", "p50"),
    timed("p99 latency", "dnsLatency", "p99"),
  ];
  const calls = [
    counted("Requests", (p) => p.requests),
    counted("Failed", (p) => p.failed),
    counted("Sign-ins refused", (p) => p.signInsRefused),
    timed("Median latency", "apiLatency", "p50"),
    timed("p99 latency", "apiLatency", "p99"),
    counted("Writes", (p) => p.writes),
    timed("Median write", "writeLatency", "p50"),
    timed("p99 write", "writeLatency", "p99"),
  ];

  /** few is how many zones are listed until all of them are asked for. */
  const few = 10;
  const zones = $derived.by(() => {
    if (!now) return [];
    const was = new Map(before?.zones.map((z) => [z.zone, z.count]));
    return now.zones.slice(0, every ? undefined : few).map((z) => {
      const had = was.get(z.zone);
      return {
        label: z.zone ?? "No zone here",
        prose: z.zone === null,
        count: z.count,
        href: z.zone ? `/zones/${encodeURIComponent(z.zone)}` : undefined,
        change: before && (had === undefined ? "—" : changed(z.count, had)),
      };
    });
  });

  /** whole keeps a value in one piece where a cell wraps, as it does on paper. */
  const whole = (s: string) => s.replaceAll(" ", "\u00a0");
  const span = (s: { first: number; last: number } | undefined) =>
    s ? `${whole(value(s.first, "B"))} ${whole(`→ ${value(s.last, "B")}`)}` : "—";
  const busiest = (m: Report["members"][number]) =>
    m.peak !== undefined && m.peakDay ? `${value(m.peak, "/s")}/s ${whole(`on ${day(m.peakDay)}`)}` : "—";
</script>

<svelte:head><title>Report{dates ? ` ${dates}` : ""} — Wegweiser</title></svelte:head>

<Bar title="Report" subject={dates}>
  {#snippet actions()}
    <div class="flex rounded-md border border-line" role="group" aria-label="Range">
      {#each ranges as r (r)}
        <button
          type="button"
          aria-pressed={range === r}
          onclick={() => choose(r)}
          class="num px-2.5 py-1 text-sm first:rounded-l-md last:rounded-r-md
                 {range === r ? 'bg-raised text-ink' : 'text-ink-mute hover:text-ink'}"
        >
          {r}
        </button>
      {/each}
    </div>
    <Button onclick={() => window.print()} disabled={recorded === 0}>Print</Button>
  {/snippet}
</Bar>

{#snippet figures(title: string, rows: Figure[])}
  <section class="flex min-w-0 break-inside-avoid flex-col gap-2.5">
    <h2 class="sign text-xs text-ink-mute">{title}</h2>
    <table class="w-full border-collapse text-sm">
      <thead>
        <tr class="border-b border-line text-right text-ink-faint">
          <td></td>
          <th scope="col" class="py-1 pl-3 font-normal">last {long[report!.range]}</th>
          {#if before}
            <th scope="col" class="py-1 pl-3 font-normal">before</th>
            <th scope="col" class="py-1 pl-3 font-normal">change</th>
          {/if}
        </tr>
      </thead>
      <tbody>
        {#each rows as row (row.label)}
          <tr class="border-b border-line-soft text-right">
            <th scope="row" class="py-1 text-left font-normal text-ink-mute">{row.label}</th>
            <td class="num py-1 pl-3 whitespace-nowrap text-ink">{row.say(now!)}</td>
            {#if before}
              <td class="num py-1 pl-3 whitespace-nowrap text-ink-mute">{row.say(before)}</td>
              <td class="num py-1 pl-3 whitespace-nowrap text-ink-mute">
                {row.count ? changed(row.count(now!), row.count(before)) : ""}
              </td>
            {/if}
          </tr>
        {/each}
      </tbody>
    </table>
  </section>
{/snippet}

{#if report && now && recorded > 0}
  <dl
    class="flex shrink-0 items-stretch border-b border-line bg-surface max-sm:grid max-sm:grid-cols-2
           max-sm:gap-px max-sm:bg-line-soft max-sm:*:first:col-span-2"
  >
    <Metric label="Queries" unit={grew(now.queries, before?.queries)}>{number(now.queries)}</Metric>
    <Metric label="Findings" unit={now.findings > 0 ? `${lasted(now.findingSeconds)} in all` : undefined}>
      {number(now.findings)}
    </Metric>
    <Metric label="Changes" unit={before && grew(report.changes.made, report.changes.before)}>
      {number(report.changes.made)}
    </Metric>
  </dl>
{/if}

<div
  class="flex flex-1 flex-col gap-8 overflow-auto px-5 py-5 transition-opacity
         print:overflow-visible print:[print-color-adjust:exact]
         {report && report.range !== range ? 'opacity-60' : ''}"
>
  {#if trouble}
    <Notice tone="warn" title="The report could not be read">{trouble}</Notice>
  {/if}
  {#if missing.length > 0}
    <Notice tone="warn" title="Not every server is in this report">
      {#each missing as m (m.member)}
        <span class="block"><span class="num">{m.member}</span>: {m.trouble}</span>
      {/each}
    </Notice>
  {/if}

  {#if report && now && recorded === 0}
    <div class="py-12">
      <Empty title="No whole day yet">
        A report is made of finished days, and none of these was recorded. The first one is there at
        <span class="num">{first}</span>.
      </Empty>
    </div>
  {:else if report && now}
    <p class="text-sm text-ink-mute">
      Whole days of UTC, without today{there.length > 1 ? ", added up over every server" : ""}.
      {#if recorded < now.days.length}
        Recorded on {recorded} of the {now.days.length}.
      {/if}
      {#if report.range === "1y"}
        A year has nothing beside it, because days are kept for 400.
      {:else if !before}
        There is no comparison, because the {long[report.range]} before were not recorded throughout.
      {/if}
    </p>

    <div class="grid gap-x-8 gap-y-8 xl:grid-cols-3">
      <div class="grid break-inside-avoid gap-y-2 xl:col-span-2">
        <TrendChart {chart} trends={queriesADay(report)} bind:cursor />
      </div>
      {@render figures("DNS", dns)}
    </div>

    <section class="flex flex-col gap-2.5" aria-labelledby="findings-heading">
      <h2 id="findings-heading" class="sign text-xs text-ink-mute">Findings</h2>
      {#if report.findings.length === 0}
        <p class="text-base text-ink-mute">Nothing unusual was found in these days.</p>
      {:else}
        <div class="-mx-5 overflow-x-auto print:overflow-visible">
          <Table
            columns={[
              { label: "Severity", width: "7rem" },
              ...(there.length > 1 ? [{ label: "Server" }] : []),
              { label: "The longest one" },
              { label: "Times", align: "right", narrow: false },
              { label: "Lasted", align: "right" },
              { label: "Last started", align: "right", narrow: false },
            ]}
            items={report.findings}
            key={(f) => `${f.member} ${f.rule}`}
          >
            {#snippet row(f)}
              <td class="py-1.5 pr-3 pl-5">
                <Chip tone={f.severity}>{f.severity === "crit" ? "Critical" : "Warning"}</Chip>
              </td>
              {#if there.length > 1}<td class="num px-3 py-1.5 text-sm">{f.member}</td>{/if}
              <td class="min-w-[16ch] px-3 py-1.5">{f.summary}</td>
              <td class="num px-3 py-1.5 text-right text-sm">{number(f.times)}</td>
              <td class="num px-3 py-1.5 text-right text-sm whitespace-nowrap">{lasted(f.seconds)}</td>
              <td class="num py-1.5 pr-5 pl-3 text-right text-sm whitespace-nowrap text-ink-mute">
                {exact(f.last).slice(0, 16)}
              </td>
            {/snippet}
          </Table>
        </div>
      {/if}
    </section>

    <div class="grid gap-x-8 gap-y-8 md:grid-cols-2 xl:grid-cols-3 print:grid-cols-2">
      {#if zones.length > 0}
        <div class="flex min-w-0 flex-col gap-2.5">
          <TopList
            title="Zones"
            total={now.queries + now.dropped}
            entries={zones}
            about={now.estimated
              ? "Estimated from a share of the queries, because more arrived than is counted one by one."
              : ""}
          />
          {#if now.zones.length > few}
            <Button class="self-start print:hidden" onclick={() => (every = !every)}>
              {every ? `Show the first ${few}` : `Show all ${now.zones.length}`}
            </Button>
          {/if}
        </div>
      {/if}
      {@render figures("API and writes", calls)}
      {#if report.changes.made > 0}
        <div
          class="flex min-w-0 flex-col gap-6 print:col-span-2 print:grid print:grid-cols-2 print:items-start
                 print:gap-x-8"
        >
          <TopList
            title="Changes by"
            total={report.changes.made}
            entries={report.changes.actors.map((a) => ({ label: a.value, count: a.count }))}
            about={report.changes.automatic > 0
              ? `The server wrote ${number(report.changes.automatic)} more on its own, such as reverse entries.`
              : ""}
          />
          <TopList
            title="Changes in"
            total={report.changes.made}
            entries={report.changes.zones.map((z) => ({ label: z.value, count: z.count }))}
          />
        </div>
      {/if}
    </div>

    <section class="flex flex-col gap-2.5" aria-labelledby="members-heading">
      <h2 id="members-heading" class="sign text-xs text-ink-mute">{there.length > 1 ? "Servers" : "Server"}</h2>
      <div class="-mx-5 overflow-x-auto print:overflow-visible">
        <Table
          columns={[
            ...(there.length > 1 ? [{ label: "Server" }] : []),
            { label: "Recorded", align: "right" },
            { label: "Queries", align: "right" },
            { label: "Busiest", align: "right" },
            { label: "CPU at most", align: "right" },
            { label: "Memory at most", align: "right" },
            { label: "Database", align: "right" },
            { label: "Disk free", align: "right" },
          ]}
          items={there}
          key={(m) => m.member ?? ""}
        >
          {#snippet row(m)}
            {#if there.length > 1}<td class="num py-1.5 pr-3 pl-5 text-sm">{m.member}</td>{/if}
            {#each [`${value(m.recorded, "%")}%`, number(m.queries), busiest(m), m.cpu === undefined ? "—" : `${value(m.cpu, "%")}%`, value(m.memory ?? null, "B"), span(m.database), span(m.free)] as cell, i (i)}
              <td class="num px-3 py-1.5 text-right text-sm whitespace-nowrap last:pr-5
                         print:text-xs print:whitespace-normal">{cell}</td>
            {/each}
          {/snippet}
        </Table>
      </div>
    </section>
  {/if}
</div>
