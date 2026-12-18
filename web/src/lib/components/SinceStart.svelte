<script lang="ts">
  /**
   * What this process has answered since it started: the answers by code, the
   * questions by type, and how fast. Three sections, laid out by the page's grid.
   */
  import type { Readings } from "#lib/metrics.ts";
  import Bars from "#lib/components/Bars.svelte";

  let { readings }: { readings: Readings | null } = $props();

  /**
   * The latency buckets worth drawing.
   */
  const latencyBars = $derived.by(() => {
    const buckets = readings?.latency ?? [];
    // Seven empty rows say less than one line saying nothing was answered.
    if (buckets.every((b) => b.count === 0)) return [];

    const finite = buckets.filter((b) => Number.isFinite(b.bound));
    const overflow = buckets.find((b) => !Number.isFinite(b.bound));

    let last = finite.findLastIndex((b) => b.count > 0);
    const target = finite.findIndex((b) => b.bound >= 0.001);
    last = Math.max(last, target, 2);

    const shown = finite.slice(0, last + 1).map((b) => ({
      label: b.bound < 0.001 ? `${(b.bound * 1e6).toFixed(0)} µs` : `${b.bound * 1000} ms`,
      count: b.count,
    }));

    // Anything past the last bucket has nowhere else to be said, and it is
    // exactly the thing somebody would want to know about.
    if (overflow && overflow.count > 0) {
      shown.push({ label: "slower", count: overflow.count });
    }
    return shown;
  });

  const rcodeTone = (label: string) =>
    label === "NOERROR"
      ? ("ok" as const)
      : label === "NXDOMAIN"
        ? ("warn" as const)
        : label === "SERVFAIL"
          ? ("crit" as const)
          : ("neutral" as const);
</script>

<!-- What it answers -->
<section class="flex flex-col gap-3">
  <div class="flex items-baseline gap-3">
    <h2 class="sign text-[11px] text-ink-faint">Answers</h2>
    <p class="text-[12px] text-ink-mute">Since this process started.</p>
  </div>
  <Bars
    readings={readings?.byRcode ?? []}
    total={readings?.answered ?? 0}
    tone={rcodeTone}
    empty="Nothing has been asked yet."
  />

  {#if readings && (readings.dropped > 0 || readings.truncated > 0)}
    <p class="num flex flex-wrap gap-4 border-t border-line-soft pt-2.5 text-[11px] text-ink-faint">
      {#if readings.truncated > 0}
        <span>
          {readings.truncated.toLocaleString("en")} truncated
          <span class="text-ink-mute">— cut to fit UDP and marked TC</span>
        </span>
      {/if}
      {#if readings.dropped > 0}
        <span>
          {readings.dropped.toLocaleString("en")} dropped
          <span class="text-ink-mute">— no safe reply existed</span>
        </span>
      {/if}
    </p>
  {/if}
</section>

<!-- What it is asked -->
<section class="flex flex-col gap-3">
  <div class="flex items-baseline gap-3">
    <h2 class="sign text-[11px] text-ink-faint">Questions</h2>
    <p class="text-[12px] text-ink-mute">
      By type. Anything without a mnemonic is folded together.
    </p>
  </div>
  <Bars
    readings={(readings?.byType ?? []).slice(0, 7)}
    total={readings?.answered ?? 0}
    empty="Nothing has been asked yet."
  />
</section>

<!-- How fast -->
<section class="flex flex-col gap-3">
  <div class="flex items-baseline gap-3">
    <h2 class="sign text-[11px] text-ink-faint">Latency</h2>
    <span class="num ml-auto text-[12px] text-ink-mute">
      {readings?.withinTarget != null
        ? `${(readings.withinTarget * 100).toFixed(2)}% under 1 ms`
        : "—"}
    </span>
  </div>
  <Bars
    readings={latencyBars}
    total={readings?.answered ?? 0}
    empty="Nothing has been answered yet."
  />
  <p class="text-[12px] text-ink-mute">
    Time from reading a query to having written its response. The target is a 99th
    percentile inside a millisecond.
  </p>
</section>
