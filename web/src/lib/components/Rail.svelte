<script lang="ts">
  /**
   * The left rail: where you are, where you can go, and who you are.
   */
  import { page } from "$app/state";
  import { exact } from "#lib/format.ts";
  import { session } from "#lib/session.svelte.ts";
  import { theme } from "#lib/theme.svelte.ts";
  import Brand from "./Brand.svelte";

  type Item = { href: string; label: string; icon: string };

  // Paths, not components: the icons are one line each and a file per icon
  // would be five files that say less than this does.
  const items: Item[] = [
    {
      href: "/",
      label: "Overview",
      icon: "M4 13h6V4H4v9Zm10 7h6v-9h-6v9ZM4 20h6v-4H4v4ZM14 8h6V4h-6v4Z",
    },
    {
      href: "/trends",
      label: "Trends",
      icon: "M4 4v16h16M7 15l4-5 3 3 5-6",
    },
    {
      href: "/traffic",
      label: "Traffic",
      icon: "M4 6h16M4 12h10M4 18h5",
    },
    {
      href: "/report",
      label: "Report",
      icon: "M5 3h14v18H5zM9 17v-4M12 17V8M15 17v-6",
    },
    {
      href: "/zones",
      label: "Zones",
      icon: "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18M3 12h18M12 3a15 15 0 0 1 0 18 15 15 0 0 1 0-18",
    },
    {
      href: "/stream",
      label: "Query stream",
      icon: "M2 12h4l3-7 4 15 3-8h6",
    },
    {
      href: "/ask",
      label: "Ask",
      icon: "M11 4a7 7 0 1 0 0 14 7 7 0 0 0 0-14M20 20l-4-4M9 9.2a2 2 0 1 1 2.6 1.9c-.4.2-.6.5-.6.9M11 14h.01",
    },
    {
      href: "/history",
      label: "History",
      icon: "M3 12a9 9 0 1 0 3-6.7M3 4v5h5M12 8v4l3 2",
    },
    {
      href: "/secondaries",
      label: "Secondaries",
      icon: "M4 5h7v5H4zM13 14h7v5h-7M11 7.5h6a2 2 0 0 1 2 2v2M8 10v2a2 2 0 0 0 2 2h3",
    },
    {
      href: "/cluster",
      label: "Cluster",
      icon: "M12 3.5a2 2 0 1 0 0 4 2 2 0 0 0 0-4M5 16.5a2 2 0 1 0 0 4 2 2 0 0 0 0-4M19 16.5a2 2 0 1 0 0 4 2 2 0 0 0 0-4M12 7.5v4M12 11.5l-5.5 5M12 11.5l5.5 5",
    },
    {
      href: "/tokens",
      label: "Tokens",
      icon: "M8 8a4 4 0 1 0 0 8 4 4 0 0 0 0-8M12 12h9M18 12v4M15.5 12v3",
    },
    {
      href: "/keys",
      label: "Keys",
      icon: "M15.5 8.5a3.5 3.5 0 1 0-3.2 3.5L4 20v0h3v-2h2v-2h2l1.3-1.3a3.5 3.5 0 0 0 3.2-6.2M16 7.5h.01",
    },
    {
      href: "/providers",
      label: "Providers",
      icon: "M12 4a4 4 0 1 0 0 8 4 4 0 0 0 0-8M4.5 20a7.5 7.5 0 0 1 15 0",
    },
    {
      href: "/certificate",
      label: "Certificate",
      icon: "M6 3h9l4 4v14H6zM14 3v5h5M9 13h7M9 17h4",
    },
    {
      href: "/settings",
      label: "Settings",
      icon: "M12 9a3 3 0 1 0 0 6 3 3 0 0 0 0-6M12 2v3M12 19v3M4.2 4.2l2.2 2.2M17.6 17.6l2.2 2.2M2 12h3M19 12h3M4.2 19.8l2.2-2.2M17.6 6.4l2.2-2.2",
    },
  ];

  const current = $derived(page.url.pathname);

  /**
   * A section stays marked while you are inside it: /zones/example.com. is
   * still Zones, and a rail that forgets where you are on the second click is
   * a rail that tells you nothing.
   */
  function inside(href: string): boolean {
    if (href === "/") return current === "/";
    return current === href || current.startsWith(href + "/");
  }
</script>

<aside
  class="sticky top-0 flex h-dvh w-[min(16rem,85vw)] flex-col border-r border-line-soft bg-sunken md:w-auto"
>
  <div class="px-4 pt-4.5 pb-4">
    <Brand />
  </div>

  <nav class="flex min-h-0 flex-col gap-px overflow-y-auto px-2" aria-label="Sections">
    {#each items as item (item.href)}
      <a
        href={item.href}
        aria-current={inside(item.href) ? "page" : undefined}
        class="group relative flex items-center gap-2.5 rounded-md px-2.5 py-1.5 text-base text-ink-mute
               transition-colors hover:bg-surface hover:text-ink
               aria-[current=page]:bg-surface aria-[current=page]:font-medium aria-[current=page]:text-ink"
      >
        <span
          class="absolute -left-2 h-[18px] w-[3px] rounded-r-sm bg-signal opacity-0
                 transition-opacity group-aria-[current=page]:opacity-100"
        ></span>
        <svg
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          stroke-width="1.8"
          class="size-4 shrink-0 opacity-75 group-aria-[current=page]:opacity-100"
          aria-hidden="true"
        >
          <path d={item.icon} />
        </svg>
        {item.label}
      </a>
    {/each}
  </nav>

  <div class="mt-auto flex flex-col gap-3 border-t border-line p-3">
    <div class="flex items-center gap-2">
      <span
        class="grid size-6 shrink-0 place-items-center rounded-md bg-signal-lo font-cond
               text-sm font-bold tracking-[0.06em] text-signal uppercase"
      >
        {(session.who?.name ?? "?").slice(0, 2)}
      </span>
      <!-- When the session ends is worth finding, not worth a line of its own. -->
      <div
        class="min-w-0"
        title={session.who?.expiresAt ? `Ends ${exact(session.who.expiresAt)}` : "Ends when the server restarts"}
      >
        <p class="truncate text-sm leading-tight">{session.who?.name ?? "unknown"}</p>
        <p class="sign text-2xs text-ink-faint">
          {session.who?.scopes?.at(-1) ?? "—"}
        </p>
      </div>

      <button
        type="button"
        onclick={() => theme.toggle()}
        title="Switch to the {theme.resolved === 'dark' ? 'light' : 'dark'} theme"
        aria-label="Switch theme"
        class="ml-auto grid size-7 cursor-pointer place-items-center rounded-md text-ink-faint
               transition-colors hover:bg-surface hover:text-ink"
      >
        {#if theme.resolved === "dark"}
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" class="size-4">
            <circle cx="12" cy="12" r="4.5" />
            <path
              d="M12 2v2.5M12 19.5V22M2 12h2.5M19.5 12H22M4.9 4.9l1.8 1.8M17.3 17.3l1.8 1.8M19.1 4.9l-1.8 1.8M6.7 17.3l-1.8 1.8"
              stroke-linecap="round"
            />
          </svg>
        {:else}
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" class="size-4">
            <path d="M20 14.5A8.5 8.5 0 0 1 9.5 4a8.5 8.5 0 1 0 10.5 10.5Z" stroke-linejoin="round" />
          </svg>
        {/if}
      </button>

      <button
        type="button"
        onclick={() => session.close()}
        title="Sign out"
        aria-label="Sign out"
        class="grid size-7 cursor-pointer place-items-center rounded-md text-ink-faint
               transition-colors hover:bg-crit-lo hover:text-crit"
      >
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" class="size-4">
          <path d="M15 4h3a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-3M10 16l-4-4 4-4M6 12h11" stroke-linecap="round" stroke-linejoin="round" />
        </svg>
      </button>
    </div>
  </div>
</aside>
