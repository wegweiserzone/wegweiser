<script lang="ts">
  /**
   * One number, with what it counts above it.
   */
  import type { Snippet } from "svelte";

  let {
    label,
    unit,
    tone,
    children,
  }: { label: string; unit?: string; tone?: "signal" | "ok" | "warn"; children: Snippet } =
    $props();

  const inks = { signal: "text-signal", ok: "text-ok", warn: "text-warn" };
</script>

<div
  class="flex min-w-0 shrink-0 flex-col gap-1 border-line-soft bg-surface px-4 py-3 sm:min-w-[132px]
         sm:flex-1 sm:border-r sm:px-5 sm:py-4 sm:last:border-r-0"
>
  <dt class="text-xs font-medium text-ink-mute">{label}</dt>
  <dd class="num text-2xl leading-tight font-medium tracking-tight {tone ? inks[tone] : ''}">
    {@render children()}{#if unit}<small class="ml-1 text-xs font-normal text-ink-faint"
        >{unit}</small
      >{/if}
  </dd>
</div>
