import { MANUAL_COPY } from "./copy";

// Match config.ItemTextMaximumLength and the server's Unicode code point count.
const NOTES_LIMIT = 10_000;

/** A failed or skipped start has no approved URL. Never carry a fragment,
 * credentials or a potentially signed query from a page capture into Notes. */
export function unverifiedLink(raw: string, source: "capture" | "typed") {
  if (!raw) return undefined;
  try {
    const url = new URL(raw);
    if (
      url.protocol !== "https:" ||
      url.username ||
      url.password ||
      (source === "capture" && url.search)
    ) {
      return undefined;
    }
    return raw.split("#")[0];
  } catch {
    return undefined;
  }
}

/** A longer product path or a different query can identify a different item. */
export function mentionsLink(notes: string, url: string) {
  if (!notes.includes(url)) return false;
  return notes
    .split(/\s+/u)
    .some(
      (word) =>
        word === url ||
        word.replace(/^[([“"'‘<]+/u, "").replace(/[)\]”"'’>.,;!]+$/u, "") ===
          url,
    );
}

/** Only a fresh handover or an explicit choice may add text to Notes. */
export function notesWithLink(notes: string, url: string) {
  if (mentionsLink(notes, url)) return notes;
  const separator = notes && !notes.endsWith("\n") ? "\n" : "";
  const combined = notes + separator + MANUAL_COPY.notesLinkPrefix + url;
  return Array.from(combined).length <= NOTES_LIMIT ? combined : undefined;
}
