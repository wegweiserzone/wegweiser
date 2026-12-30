<script lang="ts">
  /**
   * The command bar of the two traffic pages: which of them, and how far back.
   * The range goes along from one to the other, and into the address, so that
   * a finding can lead to it.
   */
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { ranges } from "#lib/traffic.ts";
  import type { TrafficRange } from "#lib/traffic.ts";
  import Bar from "#lib/components/Bar.svelte";

  let { range = $bindable() }: { range: TrafficRange } = $props();

  const tabs = [
    { label: "DNS", path: "/traffic" },
    { label: "API", path: "/traffic/api" },
  ];

  function choose(r: TrafficRange) {
    range = r;
    const url = new URL(page.url.href);
    url.searchParams.set("range", r);
    void goto(url, { state: page.state, shallow: true, replace: true });
  }
</script>

<Bar title="Traffic">
  {#snippet actions()}
    <nav class="flex items-center gap-0.5" aria-label="Traffic">
      {#each tabs as tab (tab.path)}
        <a
          href="{tab.path}?range={range}"
          aria-current={page.url.pathname === tab.path ? "page" : undefined}
          class="flex h-8 items-center rounded-md px-3 text-base font-medium text-ink-mute
                 transition-colors hover:bg-raised hover:text-ink
                 aria-[current=page]:bg-signal-lo aria-[current=page]:text-signal"
        >
          {tab.label}
        </a>
      {/each}
    </nav>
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
