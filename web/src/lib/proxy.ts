/**
 * What is missing between this browser, the reverse proxy in front and the
 * server (docs/decisions/d68-a-proxy-is-believed-when-it-is-named.md).
 */

import type { Via } from "./api";

/** missing says what to put right about the proxy, or null when nothing is. */
export function missing(via: Via | undefined): { title: string; detail: string } | null {
  if (!via) return null;
  if (!via.trusted) {
    return {
      title: "The proxy in front is not trusted yet",
      detail:
        `You reach this server through ${via.address}` +
        (via.for ? `, which says you are ${via.for}` : "") +
        ". This server does not take its word for that yet, so everybody behind it counts as one " +
        "address, and ten wrong tokens from any of them keep all of them from signing in." +
        (via.proto === "http"
          ? " You reached it over plain HTTP: once it is trusted, signing in takes HTTPS."
          : ""),
    };
  }
  if (!via.for) {
    return {
      title: "The proxy in front does not say who is behind it",
      detail:
        `${via.address} is trusted and sends no X-Forwarded-For, so everybody behind it still ` +
        "counts as one address.",
    };
  }
  if (!via.proto) {
    return {
      title: "The proxy in front does not say how it was reached",
      detail:
        `${via.address} is trusted and sends no X-Forwarded-Proto, so this server cannot tell ` +
        "whether you came over HTTPS.",
    };
  }
  if (via.proto === "http") {
    return {
      title: "The proxy in front was reached over plain HTTP",
      detail: "Nobody can sign in this way. Open this page with https:// instead.",
    };
  }
  return null;
}
