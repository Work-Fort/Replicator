import { createSignal, For, Match, onCleanup, Show, Switch } from 'solid-js';
import type { JSX } from '@solidjs/web';
import type { Client } from './client';
import { copy } from './copy';
import { Files } from './files';
import { AppIcon, FileIcon, MenuIcon, PrinterIcon, QueueIcon, StorageIcon } from './icons';
import { PrinterPage } from './printer';
import { Printers } from './printers';
import { createQuery } from './query';
import { Queue } from './queue';
import { parsePlace, placeHref, type Place, type View } from './route';
import { Storage } from './storage';
import { installStyles } from './styles';
import { createStills } from './thumbnail';
import { Link, type Go } from './ui';

const SECTIONS: { view: View; name: string; Icon: () => JSX.Element }[] = [
  { view: 'printers', name: copy.printers.heading, Icon: PrinterIcon },
  { view: 'queue', name: copy.queue.heading, Icon: QueueIcon },
  { view: 'files', name: copy.files.heading, Icon: FileIcon },
  { view: 'storage', name: copy.storage.heading, Icon: StorageIcon },
];

/** How often the numbers in the menu are read, besides when the user goes to another view. */
const COUNTS_POLL = 60_000;
/** With more printers than this, their queues aren't all read for one number in the menu. */
const COUNTED = 50;

export function App(props: { client: Client; fort?: string; route?: string }) {
  installStyles();
  const [place, setPlace] = createSignal<Place>(parsePlace(props.route), { ownedWrite: true });
  const [menu, setMenu] = createSignal(false, { ownedWrite: true });
  // Kept while the user goes from view to view.
  const stills = createStills();
  const href = (to: Place) => placeHref(props.fort, to);
  const home = href({ view: 'printers' });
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
  const go: Go = {
    href,
    to: (to) => {
      setMenu(false);
      if (href(place()) === href(to)) return;
      setPlace(to);
      window.history.pushState(null, '', href(to));
    },
  };

  const { answer: counts } = createQuery(
    () => place().view,
    async (signal) => {
      const printers = await props.client.allPrinters(signal);
      return { printers: printers.length, queue: printers.length <= COUNTED ? await props.client.waitingAt(printers, signal) : undefined };
    },
    COUNTS_POLL,
  );
  const count = (view: View) => (view === 'printers' || view === 'queue' ? counts().data?.[view] : undefined);
  const view = () => place().view;

  return (
    <div class="rp-app">
      <div class="rp-frame">
        <void-sidebar aria-label={copy.title}>
          <div class="rp-brand">
            <button type="button" class="rp-hamburger" aria-label={copy.menu} aria-expanded={menu() ? 'true' : 'false'} onClick={() => setMenu((open) => !open)}>
              <MenuIcon />
            </button>
            <AppIcon />
            <span>{copy.title}</span>
          </div>
          <nav class="rp-sections" data-open={menu() ? '' : undefined} aria-label={copy.title}>
            <void-nav-links orientation="vertical">
              <For each={SECTIONS}>
                {({ view: to, name, Icon }) => (
                  <Link go={go} to={{ view: to }} current={view() === to}>
                    <Icon />
                    <span data-section>{name}</span>
                    <Show when={count(to) !== undefined}>
                      <span class="rp-count">{count(to)}</span>
                    </Show>
                  </Link>
                )}
              </For>
            </void-nav-links>
          </nav>
        </void-sidebar>
        <div class="rp-main">
          <Switch fallback={<Printers client={props.client} go={go} />}>
            <Match when={view() === 'queue'}>
              <div class="rp-page">
                <Queue client={props.client} stills={stills} />
              </div>
            </Match>
            <Match when={view() === 'files'}>
              <div class="rp-page">
                <Files client={props.client} />
              </div>
            </Match>
            <Match when={view() === 'storage'}>
              <div class="rp-page">
                <Storage client={props.client} />
              </div>
            </Match>
            {/* Another printer has another page, which starts anew. */}
            <Match when={place().printer} keyed>
              {(id) => <PrinterPage client={props.client} stills={stills} go={go} id={id} live={place().live === true} />}
            </Match>
          </Switch>
        </div>
      </div>
    </div>
  );
}
