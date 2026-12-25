<script lang="ts">
  /**
   * What this member measured over a range it keeps (D59), and what it has
   * answered since it started. The range is in the address, and so is the
   * moment the cursor starts on, so a finding can point into it.
   */
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { ApiError } from "#lib/api/index.ts";
  import { read } from "#lib/metrics.ts";
  import type { Readings } from "#lib/metrics.ts";
  import Bar from "#lib/components/Bar.svelte";
  import Notice from "#lib/components/Notice.svelte";
  import SinceStart from "#lib/components/SinceStart.svelte";
  import TrendChart from "#lib/components/TrendChart.svelte";
  import { at, charts, holds, latest, loadTrends, moment, ranges, reading, signalsOf, spacing, stepAt, value } from "#lib/trends.ts";
  import type { TrendRange, Trends } from "#lib/trends.ts";

  const groups = ["DNS", "API", "Resources", "Cluster"] as const;
  /** shown are the groups to draw: the cluster only where this server records it (D61). */
  const shown = $derived(
    groups.filter((g) => g !== "Cluster" || holds(trends, charts.filter((c) => c.group === g))),
  );
  const signals = [...signalsOf(charts), "storage.free"];

  const askedRange = page.url.searchParams.get("range") as TrendRange | null;
  const askedAt = Date.parse(page.url.searchParams.get("at") ?? "");

  let range = $state<TrendRange>(askedRange && ranges.includes(askedRange) ? askedRange : "1h");
  let trends = $state<Trends | null>(null);
  let trouble = $state<string | null>(null);
  let cursor = $state<number | null>(null);
  /** aim is a moment the cursor goes to once its range has been read. */
  let aim: Date | null = Number.isNaN(askedAt) ? null : new Date(askedAt);

  async function loadTrendsNow() {
    const asked = range;
    try {
      const got = await loadTrends(asked, signals);
      // An answer for a range somebody has since moved away from is not shown.
      if (asked !== range) return;
      trends = got;
      trouble = null;
      if (aim) {
        cursor = stepAt(got, aim);
        aim = null;
      }
    } catch (err) {
      trouble = err instanceof ApiError ? (err.detail ?? err.title) : "The trends could not be read.";
    }
  }

  /** choose moves to another range, and the address with it; a moment in the old one goes. */
  function choose(r: TrendRange) {
    aim = null;
    range = r;
    const url = new URL(page.url.href);
    url.searchParams.set("range", r);
    url.searchParams.delete("at");
    void goto(url, { state: page.state, shallow: true, replace: true });
  }

  $effect(() => {
    // A range changes what a step is, so the cursor and the cadence go with it:
    // the hour moves every ten seconds, the rest at most once a minute.
    void range;
    cursor = null;
    loadTrendsNow();
    const ticking = setInterval(loadTrendsNow, range === "1h" ? 10_000 : 60_000);
    return () => clearInterval(ticking);
  });

  let readings = $state<Readings | null>(null);

  async function loadReadings() {
    try {
      readings = await read();
    } catch {
      // The overview says when the counters are refused; here the bars say nothing was asked.
      readings = null;
    }
  }

  $effect(() => {
    loadReadings();
    const ticking = setInterval(loadReadings, 10_000);
    return () => clearInterval(ticking);
  });

  const free = $derived.by(() => {
    const s = trends?.series.find((x) => x.name === "storage.free");
    const i = s ? latest(s) : -1;
    return s && i >= 0 ? `${value(reading(s, i), s.unit)} free` : undefined;
  });
</script>

<svelte:head><title>Trends — Wegweiser</title></svelte:head>

<!-- The range stays in sight while the charts scroll under it. -->
<Bar title="Trends">
  {#snippet actions()}
    <p class="num text-[12px] text-ink-mute">
      {#if trends && cursor !== null}
        {moment(at(trends, cursor), trends.range, true)}
      {:else if trends}
        one value {spacing(trends.step)}, kept by this server
      {/if}
    </p>
    <div class="flex rounded-md border border-line" role="group" aria-label="Range">
      {#each ranges as r (r)}
        <button
          type="button"
          aria-pressed={range === r}
          onclick={() => choose(r)}
          class="num px-2.5 py-1 text-[12px] first:rounded-l-md last:rounded-r-md
                 {range === r ? 'bg-raised text-ink' : 'text-ink-mute hover:text-ink'}"
        >
          {r}
        </button>
      {/each}
    </div>
  {/snippet}
</Bar>

<div class="flex flex-1 flex-col gap-8 overflow-auto px-5 py-5">
  {#if trouble}
    <Notice tone="warn" title="The trends could not be read">{trouble}</Notice>
  {/if}

  {#each shown as group (group)}
    <section class="flex flex-col gap-4" aria-labelledby="group-{group}">
      <h2 id="group-{group}" class="sign text-[11px] text-ink-faint">{group}</h2>
      <div
        class="grid gap-x-8 gap-y-6 transition-opacity md:grid-cols-2 xl:grid-cols-3
               {trends && trends.range !== range ? 'opacity-60' : ''}"
      >
        {#each charts.filter((c) => c.group === group) as chart (chart.title)}
          <TrendChart
            title={chart.title}
            lines={chart.lines}
            quiet={chart.quiet}
            share={chart.share}
            leads={chart.leads}
            {trends}
            bind:cursor
            note={chart.title === "Storage" ? free : undefined}
          />
        {/each}
      </div>
    </section>
  {/each}

  <div class="grid gap-6 border-t border-line pt-5 xl:grid-cols-3">
    <SinceStart {readings} />
  </div>
</div>
