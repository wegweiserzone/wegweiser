<script lang="ts">
  /**
   * Who asks, and for what: the lists every member keeps for a day, added up
   * (D62). The page an unusual number of queries leads to, and each row leads
   * on to the same queries as they arrive.
   */
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { ApiError } from "#lib/api/index.ts";
  import { exact } from "#lib/format.ts";
  import { late, live, liveFlow, loadTraffic, ranges, share } from "#lib/traffic.ts";
  import type { TopQueries, TrafficRange } from "#lib/traffic.ts";
  import Bar from "#lib/components/Bar.svelte";
  import Chip from "#lib/components/Chip.svelte";
  import Empty from "#lib/components/Empty.svelte";
  import Notice from "#lib/components/Notice.svelte";
  import TopList from "#lib/components/TopList.svelte";

  const asked = page.url.searchParams.get("range") as TrafficRange | null;

  let range = $state<TrafficRange>(asked && ranges.includes(asked) ? asked : "1h");
  let top = $state<TopQueries | null>(null);
  let trouble = $state<string | null>(null);

  async function load() {
    const wanted = range;
    try {
      const got = await loadTraffic(wanted);
      // An answer for a range somebody has since moved away from is not shown.
      if (wanted !== range) return;
      top = got;
      trouble = null;
    } catch (err) {
      trouble = err instanceof ApiError ? (err.detail ?? err.title) : "The lists could not be read.";
    }
  }

  function choose(r: TrafficRange) {
    range = r;
    const url = new URL(page.url.href);
    url.searchParams.set("range", r);
    void goto(url, { state: page.state, shallow: true, replace: true });
  }

  $effect(() => {
    void range;
    load();
    const ticking = setInterval(() => {
      if (!document.hidden) load();
    }, 10_000);
    return () => clearInterval(ticking);
  });

  const total = $derived(top?.total ?? 0);
  /** rate is the mean over the time the lists cover, which a server just started has little of. */
  const rate = $derived.by(() => {
    if (!top) return "";
    const seconds = (new Date(top.to).getTime() - new Date(top.from).getTime()) / 1000;
    const r = total / Math.max(seconds, 1);
    return r < 10 ? r.toFixed(1) : Math.round(r).toLocaleString("en");
  });

  /** loudest is how much of everything the clients listed sent. */
  const loudest = $derived((top?.clients ?? []).reduce((sum, c) => sum + c.count, 0));
  const aboutClients = $derived(
    loudest / total >= 0.2
      ? `Together they sent ${share(loudest, total)} of every query.`
      : `Nobody stands out: together they sent ${share(loudest, total)}. The rest came from many addresses, as happens through public resolvers or with forged senders.`,
  );

  const missing = $derived((top?.members ?? []).filter((m) => m.trouble));
  const since = $derived(top ? late(top) : []);

  const tone: Record<string, "warn" | "crit" | "neutral"> = {
    NXDOMAIN: "warn",
    SERVFAIL: "crit",
    dropped: "crit",
  };
</script>

<svelte:head><title>Traffic — Wegweiser</title></svelte:head>

<Bar title="Traffic">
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
  {/snippet}
</Bar>

<div class="flex flex-1 flex-col gap-8 overflow-auto px-5 py-5">
  {#if trouble}
    <Notice tone="warn" title="The lists could not be read">{trouble}</Notice>
  {/if}
  {#if missing.length > 0}
    <Notice tone="warn" title="Not every server is in these lists">
      {#each missing as m (m.member)}
        <span class="block"><span class="num">{m.member}</span>: {m.trouble}</span>
      {/each}
    </Notice>
  {/if}

  {#if top && total === 0}
    <div class="py-12">
      <Empty title="Nobody has asked anything">
        No query has arrived in this range. The lists are kept for a day and in memory alone, so a
        restart empties them.
      </Empty>
    </div>
  {:else if top}
    <div class="flex flex-col gap-1 {top.range === range ? '' : 'opacity-60'}">
      <p class="text-md text-ink">
        <span class="num">{total.toLocaleString("en")}</span> queries,
        <span class="num">{rate}</span> a second on average{top.members.length > 1
          ? ", over every server together"
          : ""}.
      </p>
      {#if top.estimated}
        <p class="text-sm text-ink-mute">
          More arrived than is counted one by one, so the lists are estimated from a share of the
          queries. The total is exact.
        </p>
      {/if}
      {#if since.length > 0}
        <p class="text-sm text-ink-mute">
          A start empties the lists, so they begin at
          {#each since as s, i (s.member)}{i > 0 ? ", " : ""}<span class="num"
              >{exact(s.from)}{s.member ? ` on ${s.member}` : ""}</span
            >{/each}.
        </p>
      {/if}
    </div>

    <div
      class="grid gap-x-8 gap-y-8 transition-opacity md:grid-cols-2 xl:grid-cols-4
             {top.range === range ? '' : 'opacity-60'}"
    >
      <TopList
        title="Clients"
        {total}
        entries={top.clients.map((c) => ({
          label: c.value,
          count: c.count,
          href: live({ client: c.value }),
        }))}
        about={aboutClients}
      />
      <TopList
        title="Zones"
        {total}
        entries={top.zones.map((z) =>
          z.zone
            ? { label: z.zone, count: z.count, href: live({ name: z.zone }) }
            : { label: "No zone here", count: z.count, prose: true },
        )}
        about="Names made up at random count towards their zone, so an attack with them shows here."
      />
      <TopList
        title="Names"
        {total}
        entries={top.names.map((n) => ({
          label: n.value,
          count: n.count,
          href: live({ name: n.value }),
        }))}
        about="The names asked for most, whatever the type."
      />
      <TopList
        title="Results"
        {total}
        entries={top.outcomes.map((o) => ({ label: o.value, count: o.count }))}
        about="How the queries ended. REFUSED is a name no zone here holds, or a client without a cookie under load."
      />
    </div>

    {#if top.flows.length > 0}
      <section
        class="flex flex-col gap-2.5 {top.range === range ? '' : 'opacity-60'}"
        aria-labelledby="flows-heading"
      >
        <div class="flex flex-wrap items-baseline gap-x-3">
          <h2 id="flows-heading" class="sign text-xs text-ink-mute">Who asks what</h2>
          <p class="text-sm text-ink-mute">A client opens these queries in the stream, as they arrive.</p>
        </div>
        <div class="-mx-5 overflow-x-auto">
          <table class="w-full border-collapse text-base">
            <thead>
              <tr>
                {#each ["Client", "Zone", "Type", "Result", "Queries", "Share"] as head, i (head)}
                  <th
                    scope="col"
                    class="sign border-b border-line px-3 py-2 text-xs whitespace-nowrap text-ink-faint
                           first:pl-5 last:pr-5 {i > 3 ? 'text-right' : 'text-left'}"
                  >
                    {head}
                  </th>
                {/each}
              </tr>
            </thead>
            <tbody>
              {#each top.flows as flow (`${flow.client} ${flow.zone} ${flow.type} ${flow.outcome}`)}
                <tr class="border-b border-line-soft">
                  <td class="num py-1.5 pr-3 pl-5 text-sm whitespace-nowrap">
                    <a href={liveFlow(flow)} class="underline-offset-2 hover:underline">{flow.client}</a>
                  </td>
                  <td class="num max-w-[28ch] truncate px-3 py-1.5 text-sm" title={flow.zone}>
                    {#if flow.zone}{flow.zone}{:else}<span class="font-sans text-ink-mute">No zone here</span>{/if}
                  </td>
                  <td class="num px-3 py-1.5 text-sm">{flow.type}</td>
                  <td class="px-3 py-1.5"><Chip tone={tone[flow.outcome] ?? "neutral"}>{flow.outcome}</Chip></td>
                  <td class="num px-3 py-1.5 text-right text-sm text-ink-mute">{flow.count.toLocaleString("en")}</td>
                  <td class="num py-1.5 pr-5 pl-3 text-right text-sm">{share(flow.count, total)}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </section>
    {/if}
  {/if}
</div>
