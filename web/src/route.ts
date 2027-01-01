// The address of what is shown: only the view.
export type Place = 'printers' | 'queue' | 'files' | 'storage';

/** Whatever isn't an address of the UI shows its start. */
export function parsePlace(route: string | undefined): Place {
  const { pathname } = new URL(route || '/', 'http://ui');
  const view = /^(?:\/forts\/[^/]+)?\/replicator\/(queue|files|storage)\/?$/.exec(pathname)?.[1];
  return (view as Place | undefined) ?? 'printers';
}

export function placeHref(fort: string | undefined, place: Place): string {
  const base = `${fort ? `/forts/${encodeURIComponent(fort)}` : ''}/replicator`;
  return place === 'printers' ? base : `${base}/${place}`;
}
