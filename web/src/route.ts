// The address of what is shown: the view, and of a printer also which one.
export type View = 'printers' | 'queue' | 'files' | 'storage';
export interface Place {
  view: View;
  /** The printer that is open, in the view of the printers. */
  printer?: string;
  /** Whether its print is shown large. */
  live?: boolean;
}

const ROUTE = /^(?:\/forts\/[^/]+)?\/replicator\/(?:(queue|files|storage)|printers\/([^/]+)(\/live)?)\/?$/;

/** Whatever isn't an address of the UI shows its start. */
export function parsePlace(route: string | undefined): Place {
  const { pathname } = new URL(route || '/', 'http://ui');
  const [, view, id, live] = ROUTE.exec(pathname) ?? [];
  if (view) return { view: view as View };
  if (!id) return { view: 'printers' };
  try {
    return { view: 'printers', printer: decodeURIComponent(id), live: live !== undefined };
  } catch {
    return { view: 'printers' };
  }
}

export function placeHref(fort: string | undefined, { view, printer, live }: Place): string {
  const base = `${fort ? `/forts/${encodeURIComponent(fort)}` : ''}/replicator`;
  if (view !== 'printers') return `${base}/${view}`;
  return printer ? `${base}/printers/${encodeURIComponent(printer)}${live ? '/live' : ''}` : base;
}
