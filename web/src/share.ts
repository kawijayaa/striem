// Links that carry a query and its time range to a teammate, in the URL
// fragment: #q= with base64url JSON. Browsers never send fragments to the
// server.

import type { TimeRange } from './api';

export type Shared = { query: string; range: TimeRange | null };

/** The longest query the server accepts, in bytes. */
const maxQueryBytes = 32 << 10;

/** The link that opens query, or null when it is too long to run anyway. */
export function shareLink(query: string, range: TimeRange | null): string | null {
  if (new TextEncoder().encode(query).length > maxQueryBytes) return null;
  const bytes = new TextEncoder().encode(JSON.stringify({ q: query, ...range }));
  const text = btoa(Array.from(bytes, b => String.fromCharCode(b)).join(''));
  return `${location.origin}/#q=${text.replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')}`;
}

/** Reads the shared query from the address and removes it, along with an
 * access key: a player who is already signed in may open the access link
 * again. Null when there is none or it is malformed. */
export function takeShared(): Shared | null {
  const fragment = new URLSearchParams(location.hash.slice(1));
  if (!fragment.has('q') && !fragment.has('key')) return null;
  const text = fragment.get('q');
  fragment.delete('q');
  fragment.delete('key');
  history.replaceState(null, '', location.pathname + location.search + (fragment.size ? `#${fragment}` : ''));
  return text === null ? null : decode(text);
}

function decode(text: string): Shared | null {
  // JSON escapes a control character to six bytes and base64 adds a third.
  if (text.length > maxQueryBytes * 8 + 200) return null;
  try {
    const binary = atob(text.replace(/-/g, '+').replace(/_/g, '/'));
    const json = new TextDecoder('utf-8', { fatal: true }).decode(Uint8Array.from(binary, c => c.charCodeAt(0)));
    const { q, start, end } = JSON.parse(json) as Record<string, unknown>;
    if (typeof q !== 'string' || !q.trim() || new TextEncoder().encode(q).length > maxQueryBytes) return null;
    if (start === undefined && end === undefined) return { query: q, range: null };
    if (typeof start !== 'string' || typeof end !== 'string' || !(Date.parse(start) < Date.parse(end))) return null;
    return { query: q, range: { start: new Date(start).toISOString(), end: new Date(end).toISOString() } };
  } catch {
    return null;
  }
}
