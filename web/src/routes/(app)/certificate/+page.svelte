<script lang="ts">
  /**
   * The certificate this server answers under, and the ways to replace it
   * (docs/decisions/d55-the-api-speaks-tls.md). It is per member: what is shown
   * is the member this session reached, and so is what a change reaches.
   *
   * The calls are on the local side of forwarding and need the admin scope, so
   * a session without it is told so once rather than shown controls that
   * would only be refused. A lost quorum does not stop them either, which is
   * why this page does not wait on how the cluster stands.
   */
  import { api, ApiError } from "#lib/api/index.ts";
  import type { CertificateState } from "#lib/api/index.ts";
  import { exact } from "#lib/format.ts";
  import { session } from "#lib/session.svelte.ts";
  import Bar from "#lib/components/Bar.svelte";
  import Button from "#lib/components/Button.svelte";
  import Dialog from "#lib/components/Dialog.svelte";
  import Field from "#lib/components/Field.svelte";
  import Notice from "#lib/components/Notice.svelte";
  import Row from "#lib/components/Row.svelte";
  import Section from "#lib/components/Section.svelte";
  import SettingsLayout from "#lib/components/SettingsLayout.svelte";

  const letsencrypt = "https://acme-v02.api.letsencrypt.org/directory";
  const staging = "https://acme-staging-v02.api.letsencrypt.org/directory";

  const sources = {
    selfSigned: "The one this server made for itself",
    upload: "Uploaded",
    request: "Signed from a request written here",
    acme: "Ordered through ACME",
  } as const;

  let current = $state<CertificateState | null>(null);
  let failed = $state<string | null>(null);
  let refused = $state<{ title: string; detail: string } | null>(null);
  let working = $state<string | null>(null);
  let resetting = $state(false);

  let chain = $state("");
  let key = $state("");
  let requestNames = $state("");
  let signed = $state("");

  let preset = $state("letsencrypt");
  let url = $state("");
  let email = $state("");
  let acmeNames = $state("");
  let eabKeyId = $state("");
  let eabKey = $state("");

  const allowed = $derived(session.can("admin"));

  $effect(() => {
    if (allowed) void load(true);
  });

  // An order runs on the server after the answer to it, so the page asks again
  // while it is under way, a bounded number of times rather than for ever.
  let watching: ReturnType<typeof setTimeout> | undefined;
  let gone = false;
  $effect(() => () => {
    gone = true;
    clearTimeout(watching);
  });

  // 120 reads 5 s apart: ten minutes, longer than the secondaries are waited for.
  function watchOrder(left = 120) {
    clearTimeout(watching);
    if (gone || left === 0 || !current?.acme || current.acme.lastAttempt) return;
    watching = setTimeout(async () => {
      await load();
      watchOrder(left - 1);
    }, 5000);
  }

  const message = (err: unknown, fallback: string) =>
    err instanceof ApiError ? (err.detail ?? err.title) : fallback;

  const split = (v: string) =>
    v
      .split(/[,\s]+/)
      .map((entry) => entry.trim())
      .filter(Boolean);

  /** load reads the state. fill puts the ACME settings into the form, which
   * otherwise keeps what was typed and not yet sent. */
  async function load(fill = false) {
    try {
      current = await api.get("/certificate");
      failed = null;
      const acme = current.acme;
      if (acme && fill) {
        preset =
          acme.directory === letsencrypt
            ? "letsencrypt"
            : acme.directory === staging
              ? "letsencrypt-staging"
              : "url";
        url = preset === "url" ? acme.directory : "";
        email = acme.email ?? "";
        acmeNames = acme.names.join(", ");
      }
    } catch (err) {
      failed = message(err, "The certificate could not be read.");
    }
  }

  /** run does one change, says why it was refused, and reads the state again. */
  async function run(what: string, title: string, change: () => Promise<void>) {
    working = what;
    refused = null;
    try {
      await change();
      await load(what === "acme");
    } catch (err) {
      refused = { title, detail: message(err, "The server did not answer.") };
    } finally {
      working = null;
    }
  }

  const upload = () =>
    run("upload", "The certificate was not replaced", async () => {
      await api.put("/certificate", { body: { chain, key } });
      chain = key = "";
    });

  const writeRequest = () =>
    run("request", "The request was not written", async () => {
      const made = await api.post("/certificate/request", { body: { names: split(requestNames) } });
      // The key stays on the server; only the request leaves, as a file.
      const href = URL.createObjectURL(new Blob([made.csr], { type: "application/pkcs10" }));
      const a = document.createElement("a");
      a.href = href;
      a.download = "certificate.csr";
      a.click();
      URL.revokeObjectURL(href);
    });

  const complete = () =>
    run("complete", "The certificate was not replaced", async () => {
      await api.put("/certificate/request", { body: { chain: signed } });
      signed = "";
    });

  const cancel = () =>
    run("cancel", "The request was not dropped", async () => {
      await api.delete("/certificate/request");
    });

  const useACME = () =>
    run("acme", "ACME was not set up", async () => {
      clearTimeout(watching);
      await api.put("/certificate/acme", {
        body: {
          directory: preset === "url" ? url.trim() : preset,
          email: email.trim() || undefined,
          names: split(acmeNames),
          eabKeyId: eabKeyId.trim() || undefined,
          eabKey: eabKey.trim() || undefined,
        },
      });
      eabKeyId = eabKey = "";
    }).then(() => watchOrder());

  async function reset() {
    resetting = false;
    await run("reset", "The certificate was not reset", async () => {
      await api.delete("/certificate");
    });
  }

  const area =
    "num w-full rounded-md border border-line bg-surface px-3 py-2 text-sm text-ink " +
    "outline-none placeholder:text-ink-faint focus:border-signal disabled:cursor-not-allowed";
</script>

<svelte:head><title>Certificate — Wegweiser</title></svelte:head>

<Bar title="Certificate" />

<SettingsLayout
  sections={[
    { id: "force", label: "In force" },
    { id: "replace", label: "Replace" },
    { id: "acme", label: "ACME" },
    { id: "reset", label: "Back to its own" },
  ]}
>
  {#if failed || refused || !allowed}
    <div class="flex flex-col gap-3">
      {#if !allowed}
        <Notice tone="signal" title="This session may not manage the certificate">
          Reading or replacing it needs the admin scope.
        </Notice>
      {/if}
      {#if failed}
        <Notice tone="crit" title="The certificate could not be read">{failed}</Notice>
      {/if}
      {#if refused}
        <Notice tone="crit" title={refused.title}>{refused.detail}</Notice>
      {/if}
    </div>
  {/if}

  <Section id="force" heading="In force">
    {#snippet blurb()}
      {#if current?.member}This is member <span class="num">{current.member}</span>.{/if}
      Each member of a cluster has a certificate of its own, and so does a change made here.
      {#if session.who?.via?.proto === "https"}
        You reach this server through a proxy at <span class="num">{session.who.via.address}</span>,
        and your browser shows the proxy's certificate.
      {/if}
    {/snippet}

    {#if current}
      <Row title="Fingerprint">
        {#snippet about()}
          The SHA-256 of its public key, which is what <span class="num">weg</span> pins. A
          renewal that keeps the key keeps it.
        {/snippet}
        <p class="num text-base break-all text-ink">{current.fingerprint}</p>
      </Row>
      <Row title="Where it came from">
        <p class="text-base text-ink">{sources[current.source]}</p>
        {#if current.pending}
          <p class="text-sm text-ink-mute">
            A request for {current.pending.names.join(", ")} has waited since
            {exact(current.pending.since)} for its signed chain.
          </p>
        {/if}
      </Row>
      <Row title="Names">
        <p class="num text-base text-ink">{current.names.join(", ")}</p>
      </Row>
      <Row title="Issuer and validity">
        <p class="num text-base text-ink">{current.issuer}</p>
        <p class="text-sm text-ink-mute">
          From {exact(current.notBefore)} until {exact(current.notAfter)}.
        </p>
      </Row>
    {:else if failed === null && allowed}
      <p class="py-5 text-sm text-ink-mute">Reading the certificate…</p>
    {/if}
  </Section>

  {#if allowed}
    <Section id="replace" heading="Replace">
      <Row title="Upload a chain and its key">
        {#snippet about()}
          Served from the next connection on, without a restart. The key may be ECDSA P-256 or
          P-384, or RSA of at least 2048 bits, in any of the usual PEM forms. It is never read
          back.
        {/snippet}
        <label class="flex flex-col gap-1.5">
          <span class="text-sm font-medium text-ink-mute">Certificate chain</span>
          <textarea class={area} rows="6" spellcheck="false" bind:value={chain}></textarea>
        </label>
        <label class="flex flex-col gap-1.5">
          <span class="text-sm font-medium text-ink-mute">Private key</span>
          <textarea class={area} rows="4" spellcheck="false" bind:value={key}></textarea>
        </label>
        <div>
          <Button
            weight="primary"
            onclick={upload}
            disabled={working !== null || !chain.trim() || !key.trim()}
          >
            {working === "upload" ? "Uploading…" : "Upload"}
          </Button>
        </div>
      </Row>

      <Row title="Have it signed elsewhere">
        {#snippet about()}
          The server makes a key that stays on it and writes a request for the names given. What
          is served does not change until the signed chain comes back. A new request replaces
          the one that waits.
        {/snippet}
        <Field
          label="Names"
          bind:value={requestNames}
          placeholder="ns1.example.com, 192.0.2.1"
          hint="The first is the common name. A wildcard may be the whole first label."
          autocomplete="off"
          spellcheck={false}
        />
        <div>
          <Button onclick={writeRequest} disabled={working !== null || !split(requestNames).length}>
            {working === "request" ? "Writing…" : "Write request and download it"}
          </Button>
        </div>

        {#if current?.pending}
          <label class="flex flex-col gap-1.5">
            <span class="text-sm font-medium text-ink-mute">Signed chain</span>
            <textarea class={area} rows="6" spellcheck="false" bind:value={signed}></textarea>
          </label>
          <div class="flex gap-2">
            <Button
              weight="primary"
              onclick={complete}
              disabled={working !== null || !signed.trim()}
            >
              {working === "complete" ? "Completing…" : "Complete"}
            </Button>
            <Button weight="quiet" onclick={cancel} disabled={working !== null}>
              Cancel the request
            </Button>
          </div>
        {/if}
      </Row>
    </Section>

    <Section id="acme" heading="ACME">
      {#snippet blurb()}
        The challenge is DNS-01, answered from this server's own zones, so every name has to lie
        in a zone it holds. Uploading a certificate or completing a request switches this off.
      {/snippet}

      {#if current?.acme?.lastError}
        <div class="pt-4">
          <Notice tone="warn" title="The last order failed">{current.acme.lastError}</Notice>
        </div>
      {/if}

      <Row title="Order it from a CA">
        {#snippet about()}
          Ordered at once, and again when a third of its lifetime is left. A failed order is
          tried again an hour later.
        {/snippet}
        <label class="flex flex-col gap-1.5">
          <span class="text-sm font-medium text-ink-mute">Directory</span>
          <select
            bind:value={preset}
            class="h-9 rounded-md border border-line bg-surface px-3 text-base text-ink
                   outline-none focus:border-signal"
          >
            <option value="letsencrypt">Let's Encrypt</option>
            <option value="letsencrypt-staging">Let's Encrypt, staging</option>
            <option value="url">Another directory, by URL</option>
          </select>
        </label>
        {#if preset === "url"}
          <Field
            label="Directory URL"
            bind:value={url}
            placeholder="https://ca.example.com/acme/directory"
            spellcheck={false}
          />
        {/if}
        <Field label="Email" bind:value={email} type="email" autocomplete="off" />
        <Field
          label="ACME names"
          bind:value={acmeNames}
          placeholder="ns1.example.com, *.example.com"
          spellcheck={false}
        />
        <Field label="EAB key id" bind:value={eabKeyId} autocomplete="off" spellcheck={false} />
        <Field
          label="EAB key"
          bind:value={eabKey}
          type="password"
          autocomplete="off"
          hint={current?.acme?.eab
            ? "An external account binding is in use. Its key is never shown; enter it again to change it."
            : "Base64url, as the CA hands it out. Only for a CA that wants external account binding."}
        />
        <div>
          <Button
            weight="primary"
            onclick={useACME}
            disabled={working !== null ||
              !split(acmeNames).length ||
              (preset === "url" && !url.trim())}
          >
            {working === "acme" ? "Saving…" : "Order through ACME"}
          </Button>
        </div>

        {#if current?.acme}
          <p class="text-sm text-ink-mute">
            {#if current.acme.lastAttempt}Last attempt {exact(current.acme.lastAttempt)}.{/if}
            {#if current.acme.nextRenewal}Next order {exact(current.acme.nextRenewal)}.{/if}
          </p>
        {/if}
      </Row>
    </Section>

    <Section id="reset" heading="Back to its own">
      <Row title="Serve the self-signed certificate again">
        {#snippet about()}
          The one this server made on its first start, the same one as before, so a fingerprint
          pinned on it holds. A request that waits keeps waiting.
        {/snippet}
        <div>
          <Button
            onclick={() => (resetting = true)}
            disabled={working !== null || current?.source === "selfSigned"}
          >
            Go back to its own
          </Button>
        </div>
      </Row>
    </Section>
  {/if}
</SettingsLayout>

<Dialog open={resetting} onclose={() => (resetting = false)} title="Go back to its own">
  <p class="text-base text-ink-mute">
    Clients are served the self-signed certificate from the next connection on, and anything
    that trusts the current one stops doing so. The uploaded or ordered certificate is not kept.
  </p>
  {#snippet actions()}
    <Button weight="quiet" onclick={() => (resetting = false)}>Cancel</Button>
    <Button
      weight="primary"
      onclick={reset}
      class="border-crit bg-crit text-ground hover:border-crit hover:bg-crit"
    >
      Go back to its own
    </Button>
  {/snippet}
</Dialog>
