/**
 * Who this browser is authenticated as.
 *
 * The interface holds no token. It posts one once and the server sets an
 * httpOnly session cookie, which no script injected into the page can read —
 * which is the entire reason this is not localStorage (docs/decisions/ D5).
 * So there is nothing to keep here but the answer to "who am I", and the
 * server is the only one who can give it.
 */

import { invalidateAll } from "$app/navigation";

import {
  ApiError,
  NetworkError,
  allows,
  onSessionEnded,
  signIn,
  signInToDirectory,
  signOut,
  whoami,
} from "./api";
import type { Scope, Session } from "./api";

/** Status is what the interface should be showing. */
export type Status =
  /** Nothing has been asked yet; the first request is in flight. */
  | "checking"
  /** The server answered, and this browser is nobody. Show the token screen. */
  | "anonymous"
  /** There is a session. Show the interface. */
  | "authenticated"
  /**
   * The session ended while something was being filled in. Show the sign-in
   * over the interface, which stays as it was for the same person to go on.
   */
  | "ended"
  /** The server could not be reached at all, which is not the same thing. */
  | "unreachable";

let status = $state<Status>("checking");
let who = $state<Session | null>(null);
let refused = $state<string | null>(null);
let busy = $state(false);

/** typed is the field somebody typed into last. It is gone once its form is. */
let typed: Element | null = null;

// One place notices a session ending. Without it every open view would have to
// recognise a 401 for itself and agree on what to do about it.
onSessionEnded(() => {
  if (status === "ended") return;
  if (status === "authenticated" && typed?.isConnected) {
    status = "ended";
    return;
  }
  status = "anonymous";
  who = null;
});

/** enter shows the interface to whoever a session has just been opened for. */
async function enter(by: Session) {
  const goesOn = status === "ended" && typed?.isConnected && by.name === who?.name;
  // What somebody else had open is not theirs.
  if (status === "ended" && !goesOn) status = "anonymous";
  who = by;
  // What the page loads was refused while nobody was signed in. A form that is
  // kept was loaded before, and would be filled in afresh.
  if (!goesOn) await invalidateAll();
  status = "authenticated";
}

/** attempt opens a session one way, and says why not if it does not work. */
async function attempt(open: () => Promise<Session>, notAccepted: string): Promise<boolean> {
  busy = true;
  refused = null;
  try {
    await enter(await open());
    return true;
  } catch (err) {
    if (err instanceof NetworkError) {
      refused = "The server could not be reached. Check that it is running and that this page is served by it.";
    } else if (err instanceof ApiError && err.status === 429) {
      refused = err.detail ?? "Too many attempts. Wait a moment and try again.";
    } else if (err instanceof ApiError && err.unauthenticated) {
      refused = notAccepted;
    } else if (err instanceof ApiError) {
      refused = err.detail ?? err.title;
    } else {
      refused = "Something went wrong that the interface does not recognise.";
    }
    return false;
  } finally {
    busy = false;
  }
}

export const session = {
  get status(): Status {
    return status;
  },

  /** who is the session, or null when there is none. */
  get who(): Session | null {
    return who;
  },

  /** refused is why the last attempt to sign in did not work. */
  get refused(): string | null {
    return refused;
  },

  /** busy is true while a sign-in is in flight. */
  get busy(): boolean {
    return busy;
  },

  /** can reports whether this session carries at least the given scope. */
  can(scope: Scope): boolean {
    return allows(who?.scopes, scope);
  },

  /**
   * check asks the server who this browser is.
   */
  async check(): Promise<void> {
    try {
      who = await whoami();
      // The same when the server was away.
      if (status === "unreachable") await invalidateAll();
      status = "authenticated";
    } catch (err) {
      who = null;
      if (err instanceof NetworkError) {
        status = "unreachable";
        return;
      }
      status = "anonymous";
    }
  },

  /** typing notes a field somebody is filling in, for when the session ends. */
  typing(field: EventTarget | null) {
    if (status !== "authenticated" || !(field instanceof Element)) return;
    // A search is asked again in a moment, and no reason to keep a page.
    if (field.matches('input:not([aria-label^="Search"], [aria-label^="Filter"]), textarea')) {
      typed = field;
    }
  },

  /** resume goes on after a session that ended, if another tab has opened one. */
  async resume(): Promise<void> {
    if (status !== "ended") return;
    try {
      await enter(await whoami());
    } catch {
      // Still nobody, or no server to ask.
    }
  },

  /** open exchanges a token for a session. */
  open(token: string): Promise<boolean> {
    return attempt(
      () => signIn(token.trim()),
      "That token was not accepted. Tokens start with weg_ and are shown once, when they are created.",
    );
  },

  /** openThrough signs a person in through a directory. */
  openThrough(providerId: string, username: string, password: string): Promise<boolean> {
    return attempt(
      () => signInToDirectory(providerId, username.trim(), password),
      "That name and password were not accepted.",
    );
  },

  /**
   * refuse says why a sign-in did not work, for one that failed somewhere
   * this page was not: an OpenID Connect provider sends the browser back with
   * the reason in the address.
   */
  refuse(reason: string) {
    refused = reason;
  },

  /** close ends the session here and on the server. */
  async close(): Promise<void> {
    try {
      await signOut();
    } catch {
      // The cookie is gone either way as far as this page is concerned, and
      // refusing to let somebody sign out because the network hiccuped is the
      // wrong side to fail on.
    }
    who = null;
    refused = null;
    status = "anonymous";
  },
};
