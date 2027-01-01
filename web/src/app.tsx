import { createSignal, onCleanup, Match, Switch } from 'solid-js';
import type { Client } from './client';
import { copy } from './copy';
import { Files } from './files';
import { Printers } from './printers';
import { Queue } from './queue';
import { parsePlace, placeHref, type Place } from './route';
import { Storage } from './storage';
import { createStills } from './thumbnail';

export function App(props: { client: Client; fort?: string; route?: string }) {
  const [place, setPlace] = createSignal<Place>(parsePlace(props.route), { ownedWrite: true });
  // Kept while the user goes from view to view.
  const stills = createStills();
  const href = (to: Place) => placeHref(props.fort, to);
  const home = href('printers');
  const onPop = () => {
    const { pathname } = window.location;
    if (pathname === home || pathname.startsWith(`${home}/`)) setPlace(parsePlace(pathname));
  };
  const onDeepLink = (e: Event) => {
    const { serviceRoute, path } = (e as CustomEvent<{ serviceRoute?: string; path?: string }>).detail ?? {};
    if (serviceRoute === '/replicator' && path) setPlace(parsePlace(path));
  };
  window.addEventListener('popstate', onPop);
  window.addEventListener('workfort:deep-link', onDeepLink);
  onCleanup(() => {
    window.removeEventListener('popstate', onPop);
    window.removeEventListener('workfort:deep-link', onDeepLink);
  });

  // A real address, so that it opens in a new tab too.
  const Tab = (tab: { to: Place; children: string }) => (
    <a
      href={href(tab.to)}
      aria-current={place() === tab.to ? 'page' : undefined}
      onClick={(e: MouseEvent) => {
        if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
        e.preventDefault();
        if (place() === tab.to) return;
        setPlace(tab.to);
        window.history.pushState(null, '', href(tab.to));
      }}
    >
      {tab.children}
    </a>
  );
  return (
    <void-page width="wide">
      <void-page-head>
        <h1>{copy.title}</h1>
      </void-page-head>
      <nav aria-label={copy.title}>
        <void-nav-links>
          <Tab to="printers">{copy.printers.heading}</Tab>
          <Tab to="queue">{copy.queue.heading}</Tab>
          <Tab to="files">{copy.files.heading}</Tab>
          <Tab to="storage">{copy.storage.heading}</Tab>
        </void-nav-links>
      </nav>
      <Switch fallback={<Printers client={props.client} />}>
        <Match when={place() === 'queue'}>
          <Queue client={props.client} stills={stills} />
        </Match>
        <Match when={place() === 'files'}>
          <Files client={props.client} />
        </Match>
        <Match when={place() === 'storage'}>
          <Storage client={props.client} />
        </Match>
      </Switch>
    </void-page>
  );
}
