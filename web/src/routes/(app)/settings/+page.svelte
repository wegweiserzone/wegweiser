<script lang="ts">
  /**
   * The server's own settings: what a zone that says nothing about itself
   * inherits. They live in the database rather than in the configuration file,
   * so this screen and `weg settings` reach the same thing and a change takes
   * effect on the next write (docs/decisions/ D11).
   *
   * Writing the file the other end of a transfer needs is not one of these. It
   * is a tool rather than a setting, and it lives under Secondaries, where
   * `weg secondary config` puts it too.
   */
  import { tick } from "svelte";
  import { api, ApiError } from "#lib/api/index.ts";
  import type { ReverseConflictPolicy, Settings } from "#lib/api/index.ts";
  import { missing } from "#lib/proxy.ts";
  import { session } from "#lib/session.svelte.ts";
  import { standing } from "#lib/standing.svelte.ts";
  import Bar from "#lib/components/Bar.svelte";
  import Button from "#lib/components/Button.svelte";
  import ListSetting from "#lib/components/ListSetting.svelte";
  import Notice from "#lib/components/Notice.svelte";
  import Row from "#lib/components/Row.svelte";
  import Section from "#lib/components/Section.svelte";
  import SettingsLayout from "#lib/components/SettingsLayout.svelte";

  let settings = $state<Settings | null>(null);
  let failed = $state<string | null>(null);
  let refused = $state<string | null>(null);
  let saving = $state<ReverseConflictPolicy | null>(null);
  let allow = $state("");
  let savingAllow = $state(false);
  let notify = $state("");
  let savingNotify = $state(false);
  let resolvers = $state("");
  let savingResolvers = $state(false);
  let proxies = $state("");
  let savingProxies = $state(false);

  const via = $derived(session.who?.via);
  const amiss = $derived(missing(via));

  const writable = $derived(standing.writes.allowed);
  /**
   * Who is trusted as a proxy can claim to be anybody, and who may transfer goes
   * on reading without a token (docs/decisions/ D68, D26).
   */
  const administers = $derived(writable && session.can("admin"));

  $effect(() => {
    void load().then(async () => {
      // A link to one section was followed while they all still stood empty.
      await tick();
      if (location.hash) document.getElementById(location.hash.slice(1))?.scrollIntoView();
    });
  });

  async function load() {
    try {
      settings = await api.get("/settings");
      allow = settings.transferAllow.join(", ");
      notify = settings.notifyTargets.join(", ");
      resolvers = settings.resolvers.join(", ");
      proxies = settings.proxies.join(", ");
      failed = null;
    } catch (err) {
      failed = err instanceof ApiError ? (err.detail ?? err.title) : "The settings could not be read.";
    }
  }

  /**
   * Choosing saves at once. There is one setting and no draft to lose, so a
   * Save button would be a second click that only delays the same outcome.
   */
  async function choose(policy: ReverseConflictPolicy) {
    if (!writable || policy === settings?.reverseConflictPolicy) return;
    saving = policy;
    refused = null;
    try {
      settings = await api.patch("/settings", { body: { reverseConflictPolicy: policy } });
    } catch (err) {
      refused = err instanceof ApiError ? (err.detail ?? err.title) : "The change was not saved.";
    } finally {
      saving = null;
    }
  }

  /**
   * Unlike the policy above these have a draft to lose, so they save on a
   * button rather than on every keystroke.
   */
  async function saveAllow() {
    if (!administers) return;
    savingAllow = true;
    refused = null;
    try {
      settings = await api.patch("/settings", { body: { transferAllow: split(allow) } });
      allow = settings.transferAllow.join(", ");
    } catch (err) {
      refused = err instanceof ApiError ? (err.detail ?? err.title) : "The change was not saved.";
    } finally {
      savingAllow = false;
    }
  }

  async function saveNotify() {
    if (!writable) return;
    savingNotify = true;
    refused = null;
    try {
      settings = await api.patch("/settings", { body: { notifyTargets: split(notify) } });
      notify = settings.notifyTargets.join(", ");
    } catch (err) {
      refused = err instanceof ApiError ? (err.detail ?? err.title) : "The change was not saved.";
    } finally {
      savingNotify = false;
    }
  }

  async function saveResolvers() {
    if (!writable) return;
    savingResolvers = true;
    refused = null;
    try {
      settings = await api.patch("/settings", { body: { resolvers: split(resolvers) } });
      resolvers = settings.resolvers.join(", ");
    } catch (err) {
      refused = err instanceof ApiError ? (err.detail ?? err.title) : "The change was not saved.";
    } finally {
      savingResolvers = false;
    }
  }

  async function saveProxies(list = split(proxies)) {
    if (!administers) return;
    savingProxies = true;
    refused = null;
    try {
      settings = await api.patch("/settings", { body: { proxies: list } });
      proxies = settings.proxies.join(", ");
      // How this browser gets here is judged anew.
      await session.check();
    } catch (err) {
      refused = err instanceof ApiError ? (err.detail ?? err.title) : "The change was not saved.";
    } finally {
      savingProxies = false;
    }
  }

  /**
   * split takes a list the way somebody types one. Commas only: an entry may
   * hold a space, because a notify target names its key after the address.
   */
  const split = (v: string) =>
    v
      .split(",")
      .map((entry) => entry.trim())
      .filter(Boolean);

  /**
   * The wording follows docs/decisions/ D3. Each says what the server does,
   * not what the value is called, because the name alone does not tell you
   * which of two names ends up answering.
   */
  const policies: { value: ReverseConflictPolicy; label: string; what: string }[] = [
    {
      value: "first-wins",
      label: "Keep the first",
      what:
        "The name already answering keeps the address, and the write reports the conflict. " +
        "The only setting that never changes an answer nobody asked to change.",
    },
    {
      value: "last-wins",
      label: "Take it over",
      what:
        "The new name takes the address, and the conflict is still reported. A reverse " +
        "entry somebody wrote by hand is never replaced.",
    },
    {
      value: "multi",
      label: "Keep both",
      what:
        "Every name answers. The literal reading of “generate the reverse entry”, and " +
        "it turns a routine change into a multi-record PTR set that reverse-lookup checks " +
        "in mail and logging are not built for.",
    },
    {
      value: "reject",
      label: "Refuse the write",
      what: "The whole change fails, address record included.",
    },
  ];
</script>

<svelte:head><title>Settings — Wegweiser</title></svelte:head>

<Bar title="Settings" />

<SettingsLayout
  sections={[
    { id: "reverse", label: "Reverse entries" },
    { id: "transfer", label: "Zone transfer" },
    { id: "resolvers", label: "A resolver in front" },
    { id: "proxies", label: "A proxy in front" },
  ]}
>
  <!-- Only when there is something to say: :empty does not see through the
       anchors Svelte leaves for each block, and an empty box still takes a gap. -->
  {#if failed || refused || (!writable && !standing.stopped)}
    <div class="flex flex-col gap-3">
      {#if failed}
        <Notice tone="crit" title="The settings could not be read">{failed}</Notice>
      {/if}
      {#if refused}
        <Notice tone="crit" title="The change was not saved">{refused}</Notice>
      {/if}
      {#if !writable && !standing.stopped}
        <Notice tone="signal" title={standing.withheld}>
          {standing.writes.reason}
        </Notice>
      {/if}
    </div>
  {/if}

  <Section id="reverse" heading="Reverse entries">
    <Row title="When an address already answers">
      {#snippet about()}
        Several names on one address is the normal case: a virtual host, a load balancer, an
        alias. This decides what the reverse entry does when the second name arrives, for the
        whole server.
      {/snippet}

      {#if settings === null && failed === null}
        <p class="text-sm text-ink-mute">Reading the settings…</p>
      {:else if settings}
        <div class="flex flex-col gap-px overflow-hidden rounded-md border border-line bg-line">
          {#each policies as p (p.value)}
            <button
              type="button"
              disabled={!writable || saving !== null}
              onclick={() => choose(p.value)}
              aria-pressed={settings.reverseConflictPolicy === p.value}
              class="group flex cursor-pointer flex-col gap-1 bg-surface px-4 py-3 text-left
                     transition-colors hover:bg-raised disabled:cursor-not-allowed
                     aria-pressed:bg-signal-lo"
            >
              <span class="flex items-center gap-2">
                <span
                  class="size-1.5 shrink-0 rounded-full bg-ink-faint
                         group-aria-pressed:bg-signal"
                ></span>
                <span class="text-sm font-medium text-ink group-aria-pressed:text-signal">
                  {p.label}
                </span>
                <span class="num text-2xs text-ink-faint">{p.value}</span>
                {#if saving === p.value}
                  <span class="text-2xs text-ink-mute">saving…</span>
                {/if}
              </span>
              <span class="pl-3.5 text-sm text-ink-mute">{p.what}</span>
            </button>
          {/each}
        </div>
      {/if}
    </Row>
  </Section>

  <Section id="transfer" heading="Zone transfer">
    <Row title="Who may pull a whole zone">
      {#snippet about()}
        A transfer hands over every name and every address at once, an inventory of the
        network. Nobody may until somebody is named here, and the same list decides who may
        ask for only what has changed.
      {/snippet}

      {#if settings}
        <ListSetting
          label="Allowed clients"
          placeholder="192.0.2.0/24, 2001:db8::1"
          bind:value={allow}
          stored={settings.transferAllow}
          reads="Transfers go to"
          empty="nobody"
          disabled={!administers}
          saving={savingAllow}
          onsave={saveAllow}
        />
        {#if writable && !administers}
          <p class="text-sm text-ink-faint">Changing it needs the admin scope.</p>
        {/if}
        <p class="text-sm text-ink-faint">
          Addresses or CIDR prefixes, separated by commas. A bare address means that host alone.
        </p>
      {/if}
    </Row>

    <Row title="Who is told when a zone changes">
      {#snippet about()}
        A secondary that is not told waits for its own refresh timer, usually an hour. This list
        says where the news goes, so it holds addresses rather than networks.
      {/snippet}

      {#if settings}
        <ListSetting
          label="Secondaries"
          placeholder="192.0.2.53, 198.51.100.53 key:secondary.example.com."
          bind:value={notify}
          stored={settings.notifyTargets}
          reads="A change is announced to"
          empty="nobody"
          disabled={!writable}
          saving={savingNotify}
          onsave={saveNotify}
        />
        <p class="text-sm text-ink-faint">
          A port may follow a colon, and a key after the address signs the notification for a
          secondary that insists on one.
        </p>
      {/if}
    </Row>
  </Section>

  <Section id="resolvers" heading="A resolver in front">
    <Row title="Trusted resolvers">
      {#snippet about()}
        A resolver that sends the client subnet option of RFC 7871 says which client it asks
        for. The query stream shows that client only for a resolver listed here, since anybody
        can write anything into the option. No answer depends on it.
      {/snippet}

      {#if settings}
        <ListSetting
          label="Resolvers"
          placeholder="127.0.0.1, ::1"
          bind:value={resolvers}
          stored={settings.resolvers}
          reads="This server trusts"
          empty="nobody"
          disabled={!writable}
          saving={savingResolvers}
          onsave={saveResolvers}
        />
        <p class="text-sm text-ink-faint">
          Addresses or CIDR prefixes, separated by commas. Unbound on this machine is 127.0.0.1.
        </p>
      {/if}
    </Row>
  </Section>

  <Section id="proxies" heading="A proxy in front">
    <Row title="Trusted proxies">
      {#snippet about()}
        Behind Caddy, nginx or Traefik every request comes from the proxy. Its headers
        X-Forwarded-For and X-Forwarded-Proto say who sent it and whether that was over HTTPS.
        They count only for a proxy listed here, since anybody can write them.
      {/snippet}

      {#if settings}
        {#if amiss}
          <Notice title={amiss.title}>
            <p>{amiss.detail}</p>
            {#if via && !via.trusted}
              <Button
                class="mt-3"
                disabled={!administers || savingProxies}
                onclick={() => saveProxies([...(settings?.proxies ?? []), via.address])}
              >
                Trust {via.address}
              </Button>
            {/if}
          </Notice>
        {:else if via}
          <p class="text-base text-ink">
            You reach this server through <span class="num">{via.address}</span> and count as
            <span class="num">{via.for}</span>.
          </p>
        {/if}
        <ListSetting
          label="Proxies"
          placeholder="10.0.0.5, 2001:db8::5"
          bind:value={proxies}
          stored={settings.proxies}
          reads="This server trusts"
          empty="nobody"
          disabled={!administers}
          saving={savingProxies}
          onsave={() => saveProxies()}
        />
        {#if writable && !administers}
          <p class="text-sm text-ink-faint">Changing it needs the admin scope.</p>
        {/if}
        <p class="text-sm text-ink-faint">
          Addresses or CIDR prefixes, separated by commas. A trusted proxy may use plain HTTP
          to reach this server from another host or a container. Passwords and tokens then cross
          that stretch unencrypted.
        </p>
      {/if}
    </Row>
  </Section>
</SettingsLayout>
