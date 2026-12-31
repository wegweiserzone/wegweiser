<script lang="ts">
  /**
   * The command bar: what you are looking at, and what you can do to it.
   */
  import type { Snippet } from "svelte";

  let {
    title,
    subject,
    actions,
  }: { title: string; subject?: string; actions?: Snippet } = $props();
</script>

<!-- On a narrow screen the actions wrap below the title rather than run off its edge. -->
<header
  class="flex min-h-[54px] shrink-0 flex-wrap items-center gap-x-3 gap-y-2 border-b border-line
         bg-ground px-4 py-2 sm:px-5"
>
  <div class="flex min-w-0 items-baseline gap-2">
    <h1 class="font-cond text-[15px] font-bold tracking-[0.11em] uppercase">{title}</h1>
    {#if subject}
      <span class="text-ink-faint">/</span>
      <span class="num truncate text-base text-ink-mute">{subject}</span>
    {/if}
  </div>

  {#if actions}
    <div class="ml-auto flex flex-wrap items-center justify-end gap-2 print:hidden">{@render actions()}</div>
  {/if}

  <!-- Discoverable without being told: a shortcut nobody knows about is a
       shortcut nobody uses. -->
  <kbd
    class="num hidden shrink-0 rounded-md border border-line border-b-2 bg-raised px-1.5 py-0.5
           text-2xs text-ink-faint sm:not-print:block {actions ? 'ml-2' : 'ml-auto'}"
    title="Open the commands"
  >
    Ctrl K
  </kbd>
</header>
