<script lang="ts">
  /**
   * What this server is and what it has been doing, on one screen: whether
   * anything is wrong, the numbers that say how it stands, how DNS went over
   * the day, and what was changed. The rest of the trends have a page.
   */
  import { goto } from "$app/navigation";
  import { api, ApiError, NetworkError } from "#lib/api/index.ts";
  import type { Commit, Health } from "#lib/api/index.ts";
  import { ago, exact } from "#lib/format.ts";
  import { read } from "#lib/metrics.ts";
  import type { Readings } from "#lib/metrics.ts";
  import { standing } from "#lib/standing.svelte.ts";
  import ReadOnly from "#lib/components/ReadOnly.svelte";
  import Bar from "#lib/components/Bar.svelte";
  import Button from "#lib/components/Button.svelte";
  import Chip from "#lib/components/Chip.svelte";
  import Metric from "#lib/components/Metric.svelte";
  import Notice from "#lib/components/Notice.svelte";
  import TrendChart from "#lib/components/TrendChart.svelte";
  import { at, charts, loadTrends, moment, rangeFor, signalsOf } from "#lib/trends.ts";
  import type { Trends } from "#lib/trends.ts";
  import { loadFindings, open, said } from "#lib/findings.ts";
  import { missing } from "#lib/proxy.ts";
  import { session } from "#lib/session.svelte.ts";
  import { whoAround } from "#lib/traffic.ts";
  import type { ServerFinding, ServerFindings } from "#lib/findings.ts";

  /** How often the counters are read again. The rate is the difference. */
  const every = 2000;

  let health = $state<Health | null>(null);
  let readings = $state<Readings | null>(null);
  let commits = $state<Commit[]>([]);
  let trouble = $state<string | null>(null);
  let refusedMetrics = $state<string | null>(null);

  let rate = $state(0);
  let previous: { answered: number; at: number } | null = null;

  async function loadHealth() {
    try {
      health = await api.get("/healthz");
      trouble = null;
    } catch (err) {
      health = null;
      trouble =
        err instanceof NetworkError
          ? "The server did not answer."
          : "The server is up but not serving yet: no snapshot has been published, so there is nothing to answer queries from.";
    }
  }

  /** copies is where the secondaries stand: how many zone copies, and how many in step. */
  let copies = $state<{ all: number; inStep: number } | null>(null);

  async function loadCopies() {
    try {
      const pairs = await api.get("/secondary-status");
      copies = { all: pairs.length, inStep: pairs.filter((s) => s.state === "inStep").length };
    } catch {
      copies = null;
    }
  }

  async function loadCommits() {
    try {
      commits = (await api.get("/commits", { query: { limit: 6 } })).items;
    } catch {
      commits = [];
    }
  }

  async function loadMetrics() {
    try {
      const now = await read();
      const at = Date.now();

      // A rate is a difference. The first reading has nothing to differ from,
      // so it establishes the baseline and reports nothing.
      if (previous) {
        const seconds = (at - previous.at) / 1000;
        rate = seconds > 0 ? Math.max(0, (now.answered - previous.answered) / seconds) : 0;
      }
      previous = { answered: now.answered, at };

      readings = now;
      refusedMetrics = null;
    } catch (err) {
      // The metrics need a credential like everything else, and a read-only
      // token has one. If this is refused it is worth saying once, quietly:
      // the rest of the screen still works.
      refusedMetrics =
        err instanceof ApiError
          ? (err.detail ?? err.title)
          : "The counters could not be read.";
    }
  }

  /** The charts the overview draws: DNS, over the day, the range a finding is listed for. */
  const drawn = charts.filter((c) => c.group === "DNS");

  let trends = $state<Trends | null>(null);
  let trendsTrouble = $state<string | null>(null);
  let cursor = $state<number | null>(null);

  async function loadTrendsNow() {
    try {
      trends = await loadTrends("1d", signalsOf(drawn));
      trendsTrouble = null;
    } catch (err) {
      trendsTrouble = err instanceof ApiError ? (err.detail ?? err.title) : "The trends could not be read.";
    }
  }

  /**
   * findings are what every member found wrong in its own trends over the
   * last day (D60); null where the server keeps none.
   */
  let findings = $state<ServerFindings | null>(null);

  async function loadFindingsNow() {
    try {
      findings = await loadFindings();
    } catch {
      findings = null;
    }
  }

  /** inTrends is the trends page at the moment a finding started, in the shortest range that reaches it. */
  function inTrends(f: ServerFinding): string {
    return `/trends?${new URLSearchParams({ range: rangeFor(new Date(f.started)), at: f.started })}`;
  }

  $effect(() => {
    loadHealth();
    loadCommits();
    loadCopies();
    loadMetrics();
    loadFindingsNow();
    loadTrendsNow();

    const ticking = setInterval(loadMetrics, every);
    // A finding is judged every ten seconds; a page out of view need not ask.
    const watching = setInterval(() => {
      if (!document.hidden) loadFindingsNow();
    }, 10_000);
    // A step of the day is a minute long.
    const drawing = setInterval(loadTrendsNow, 60_000);
    return () => {
      clearInterval(ticking);
      clearInterval(watching);
      clearInterval(drawing);
    };
  });

  const uptime = $derived.by(() => {
    if (!readings?.startedAt) return "—";
    const seconds = Math.max(0, (Date.now() - readings.startedAt.getTime()) / 1000);
    const days = Math.floor(seconds / 86400);
    const hours = Math.floor((seconds % 86400) / 3600);
    const minutes = Math.floor((seconds % 3600) / 60);
    if (days > 0) return `${days}d ${String(hours).padStart(2, "0")}h`;
    if (hours > 0) return `${hours}h ${String(minutes).padStart(2, "0")}m`;
    return `${minutes}m`;
  });

  type Fact = { tone: "ok" | "warn" | "crit"; text: string; href?: string; title?: string };

  /**
   * facts answer "is everything all right" before any number below does:
   * whether this server answers, whether its cluster takes writes, whether the
   * secondaries have what it has, and what a proxy in front leaves out. A fact
   * with nothing to say is left out.
   */
  const facts = $derived.by(() => {
    const out: Fact[] = [];
    if (health) {
      const zones = `${health.zones} zone${health.zones === 1 ? "" : "s"}`;
      out.push(
        standing.out
          ? { tone: "crit", text: "Left its cluster, answering with what it held", href: "/cluster" }
          : health.zones === 0
            ? { tone: "warn", text: "Serving, and holding no zones yet" }
            : { tone: "ok", text: `Answering for ${zones}` },
      );
    } else if (trouble) {
      out.push({ tone: "crit", text: "Not answering queries" });
    }
    const v = standing.verdict;
    if (v) out.push({ tone: v.tone, text: `Cluster: ${v.headline.toLowerCase()}`, href: "/cluster", title: v.detail });
    if (copies && copies.all > 0) {
      const off = copies.all - copies.inStep;
      out.push(
        off === 0
          ? { tone: "ok", text: `Secondaries: all ${copies.all} copies in step`, href: "/secondaries" }
          : {
              tone: "warn",
              text: `Secondaries: ${off} of ${copies.all} copies not known to be in step`,
              href: "/secondaries",
            },
      );
    }
    // Only for somebody who can do something about it.
    const proxy = session.can("admin") ? missing(session.who?.via) : null;
    if (proxy) out.push({ tone: "warn", text: proxy.title, href: "/settings#proxies", title: proxy.detail });
    if (findings) {
      const now = open(findings.findings);
      if (now.length === 0) out.push({ tone: "ok", text: "Nothing unusual" });
      for (const f of now) out.push({ tone: f.severity, text: said(f), href: "#findings" });
    }
    return out;
  });

  const dot = { ok: "bg-ok", warn: "bg-warn", crit: "bg-crit" } as const;

  const kindLabel: Record<string, string> = {
    edit: "Edit",
    zone_create: "Created",
    zone_update: "Settings",
    zone_delete: "Deleted",
    import: "Import",
    rollback: "Rollback",
  };
</script>

<svelte:head><title>Overview — Wegweiser</title></svelte:head>

<Bar title="Overview">
  {#snippet actions()}
    <Button
      onclick={() => {
        loadHealth();
        loadCommits();
        loadCopies();
        loadMetrics();
        loadTrendsNow();
        loadFindingsNow();
        standing.refresh();
      }}
    >
      Refresh
    </Button>
  {/snippet}
</Bar>

<!--
  The answer first: one line per thing that can be wrong, each leading to the
  page that explains it. Everything below is the detail.
-->
{#if facts.length > 0}
  <ul
    class="flex shrink-0 flex-wrap items-center gap-x-8 gap-y-2 border-b border-line px-5 py-3
           text-base"
    aria-label="How this server stands"
  >
    {#each facts as fact (fact.text)}
      <li class="flex items-center gap-2">
        <span class="size-2 shrink-0 rounded-full {dot[fact.tone]}" aria-hidden="true"></span>
        {#if fact.href}
          <a
            href={fact.href}
            title={fact.title}
            class="{fact.tone === 'ok' ? 'text-ink' : fact.tone === 'warn' ? 'text-warn' : 'text-crit'}
                   underline-offset-2 hover:underline"
          >
            {fact.text}
          </a>
        {:else}
          <span class={fact.tone === "ok" ? "text-ink" : fact.tone === "warn" ? "text-warn" : "text-crit"}>
            {fact.text}
          </span>
        {/if}
      </li>
    {/each}
  </ul>
{/if}

<!--
  On a phone the five numbers stand in two rows rather than run off the side:
  the three short ones above, and below them the two that grow.
-->
<dl
  class="flex shrink-0 items-stretch overflow-x-auto border-b border-line bg-surface
         max-sm:grid max-sm:grid-cols-6 max-sm:gap-px max-sm:bg-line-soft
         max-sm:*:col-span-2 max-sm:*:nth-[n+4]:col-span-3"
>
  <Metric label="Uptime">{uptime}</Metric>
  <Metric label="Zones">{health?.zones ?? "—"}</Metric>
  <Metric label="Records">{health?.records?.toLocaleString("en") ?? "—"}</Metric>
  <Metric label="Answered">
    {readings ? readings.answered.toLocaleString("en") : "—"}
  </Metric>
  <Metric label="Right now" unit="/s" tone={rate > 0 ? "signal" : undefined}>
    {rate.toFixed(rate > 0 && rate < 10 ? 1 : 0)}
  </Metric>
</dl>

<div class="flex flex-1 flex-col gap-6 overflow-auto px-5 py-5">
  {#if health && health.zones === 0}
    <!-- A server holding nothing has one next step, and it is not reading charts. -->
    <Notice tone="signal" title="No zones yet">
      A zone is a name this server answers for. Create one, or bring one over from another
      server as a zonefile, and it is answered as soon as it is written.
      {#snippet actions()}
        {#if standing.writes.allowed}
          <Button onclick={() => goto("/zones?import")}>Import a zonefile</Button>
          <Button weight="primary" onclick={() => goto("/zones?new")}>Create a zone</Button>
        {:else}
          <ReadOnly />
        {/if}
      {/snippet}
    </Notice>
  {/if}

  {#if trouble}
    <Notice tone="warn" title="Not answering queries">
      {trouble}
      {#snippet actions()}
        <Button onclick={loadHealth}>Check again</Button>
      {/snippet}
    </Notice>
  {/if}

  {#if refusedMetrics}
    <Notice tone="warn" title="The counters could not be read">
      {refusedMetrics} Everything else on this screen comes from elsewhere and still works.
    </Notice>
  {/if}

  <!-- What is wrong, or was, and where in the trends it shows (D60). A day with
       nothing found needs no section: the first line already says so. -->
  {#if findings && findings.findings.length > 0}
    <section id="findings" class="flex scroll-mt-5 flex-col gap-2.5" aria-labelledby="findings-heading">
      <div class="flex items-baseline gap-3">
        <h2 id="findings-heading" class="sign text-xs text-ink-mute">Findings</h2>
        <p class="hidden text-xs text-ink-faint sm:block">
          what each server found unusual in its own trends, over the last day
        </p>
      </div>
      <ul class="flex flex-col divide-y divide-line-soft border-y border-line-soft">
        {#each findings.findings as f (`${f.member}/${f.rule}/${f.started}`)}
          <!-- The last column is as wide on every row, so the times line up. -->
          <li
            class="grid grid-cols-[auto_minmax(0,1fr)] items-center gap-x-3 gap-y-0.5 py-1.5
                   sm:grid-cols-[auto_minmax(0,1fr)_auto_11.5rem]"
          >
            <span class="size-2 rounded-full {f.ended ? 'bg-line' : dot[f.severity]}" aria-hidden="true"></span>
            <span
              class="min-w-0 text-base {f.ended
                ? 'text-ink-mute'
                : f.severity === 'crit'
                  ? 'text-crit'
                  : 'text-warn'}"
            >
              <span class="sr-only">{f.severity === "crit" ? "Critical" : "Warning"}:</span>
              {said(f)}
            </span>
            <!-- Below the summary on a narrow screen, columns of their own on a wide one. -->
            <span class="col-start-2 flex flex-wrap items-baseline gap-x-3 sm:contents">
              <span class="num text-xs whitespace-nowrap text-ink-faint" title={exact(f.started)}>
                {ago(f.started)}, {f.ended ? `ended ${ago(f.ended)}` : "still open"}
              </span>
              {#if f.signal}
                {const who = $derived(whoAround(f.signal, new Date(f.started)))}
                <span class="flex gap-4 text-sm text-ink-mute sm:justify-self-end">
                  {#if who}
                    <a href={who.href} class="underline-offset-2 hover:text-ink hover:underline">{who.label}</a>
                  {/if}
                  <a href={inTrends(f)} class="underline-offset-2 hover:text-ink hover:underline">
                    Show in trends
                  </a>
                </span>
              {:else}
                <span class="hidden sm:block"></span>
              {/if}
            </span>
          </li>
        {/each}
      </ul>
    </section>
  {/if}

  <!-- How DNS went over the day; the rest of the trends, and other ranges, have a page (D59) -->
  <section class="flex flex-col gap-4" aria-labelledby="trends-heading">
    <div class="flex flex-wrap items-baseline gap-x-3 gap-y-2">
      <h2 id="trends-heading" class="sign text-xs text-ink-mute">Trends</h2>
      <p class="hidden text-xs text-ink-faint sm:block">DNS over the last day</p>
      <span class="num ml-auto text-sm text-ink-mute">
        {#if trends && cursor !== null}{moment(at(trends, cursor), trends.range)}{/if}
      </span>
      <a
        href="/trends?range=1d"
        class="text-sm text-ink-mute underline-offset-2 hover:text-ink hover:underline"
      >
        All trends
      </a>
    </div>

    {#if trendsTrouble}
      <Notice tone="warn" title="The trends could not be read">{trendsTrouble}</Notice>
    {/if}

    <div class="grid gap-x-8 gap-y-6 md:grid-cols-2 xl:grid-cols-3">
      {#each drawn as chart (chart.title)}
        <TrendChart {chart} {trends} bind:cursor />
      {/each}
    </div>
  </section>

  <!-- What changed -->
  <section class="flex flex-col gap-3">
    <div class="flex items-baseline gap-3">
      <h2 class="sign text-xs text-ink-mute">Recent changes</h2>
      <a
        href="/history"
        class="ml-auto text-sm text-ink-mute underline-offset-2 hover:text-ink hover:underline"
      >
        All of it
      </a>
    </div>

    {#if commits.length === 0}
      <p class="text-base text-ink-faint">Nothing has been written yet.</p>
    {:else}
      <ul class="flex flex-col divide-y divide-line-soft border-y border-line-soft">
        {#each commits as commit (commit.id)}
          <li class="grid grid-cols-[5rem_minmax(0,1fr)_auto] items-center gap-3 py-1.5">
            <span class="num text-xs text-ink-faint">
              {commit.serialFrom}<span class="px-0.5">→</span><span class="text-ink"
                >{commit.serialTo}</span
              >
            </span>
            <span class="flex min-w-0 items-center gap-2">
              <Chip>{kindLabel[commit.kind] ?? commit.kind}</Chip>
              <span class="num truncate text-sm">{commit.zoneName}</span>
            </span>
            <span
              class="num text-xs whitespace-nowrap text-ink-faint"
              title={exact(commit.createdAt)}
            >
              {ago(commit.createdAt)}
            </span>
          </li>
        {/each}
      </ul>
    {/if}
  </section>
</div>
