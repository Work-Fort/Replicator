import { createEffect, createSignal, onCleanup } from 'solid-js';
import type { Page } from './client';

export interface Answer<T> {
  /** The last answer. Dropped when a later attempt fails: it may no longer hold. */
  data: T | undefined;
  failed: boolean;
}

/**
 * Asks when `key` changes, and again every `poll` milliseconds while the page
 * is visible. It asks nothing while `key` is undefined.
 */
export function createQuery<T>(key: () => string | undefined, ask: (signal: AbortSignal) => Promise<T>, poll: number) {
  const [answer, setAnswer] = createSignal<Answer<T>>({ data: undefined, failed: false }, { ownedWrite: true });
  let active = false;
  let running: AbortController | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;

  const stop = () => {
    clearTimeout(timer);
    running?.abort();
  };
  async function load(): Promise<void> {
    stop();
    const mine = (running = new AbortController());
    let next: Answer<T>;
    try {
      next = { data: await ask(mine.signal), failed: false };
    } catch {
      next = { data: undefined, failed: true };
    }
    if (mine.signal.aborted) return;
    setAnswer(next);
    timer = setTimeout(tick, poll);
  }
  // A hidden page asks nothing; it asks at once when it is shown again.
  const tick = () => {
    if (active && document.visibilityState !== 'hidden') void load();
  };
  document.addEventListener('visibilitychange', tick);
  createEffect(key, (now) => {
    active = now !== undefined;
    if (active) void load();
    else stop();
  });
  onCleanup(() => {
    active = false;
    stop();
    document.removeEventListener('visibilitychange', tick);
  });
  return { answer, reload: () => void load() };
}

/** Whether the element that `watch` is the `ref` of is in sight, or nearly. */
export function createSeen() {
  const [seen, setSeen] = createSignal(typeof IntersectionObserver === 'undefined', { ownedWrite: true });
  let observer: IntersectionObserver | undefined;
  const watch = (el: HTMLElement) => {
    if (typeof IntersectionObserver === 'undefined') return;
    observer = new IntersectionObserver((entries) => setSeen(entries.at(-1)!.isIntersecting), { rootMargin: '200px' });
    observer.observe(el);
  };
  onCleanup(() => observer?.disconnect());
  return { seen, watch };
}

export interface ListState<T> {
  items: T[] | undefined;
  next: string;
  loading: boolean;
  failed: boolean;
}

/** A list that grows by a page at a time. It starts to load at once. */
export function createList<T>(id: (item: T) => string, ask: (token: string, signal: AbortSignal) => Promise<Page<T>>) {
  let last: ListState<T> = { items: undefined, next: '', loading: true, failed: false };
  const [state, setState] = createSignal(last, { ownedWrite: true });
  let pages = 1;
  let running: AbortController | undefined;
  let retry: () => void = () => refresh();

  const show = (next: Partial<ListState<T>>) => {
    last = { ...last, ...next };
    setState(last);
  };
  async function load(work: (signal: AbortSignal) => Promise<Page<T>>, quiet = false): Promise<void> {
    running?.abort();
    const mine = (running = new AbortController());
    if (!quiet) show({ loading: true, failed: false });
    try {
      const { items, next } = await work(mine.signal);
      if (mine.signal.aborted) return;
      // A file that came in between two pages moves the others along.
      const unique = [...new Map(items.map((item) => [id(item), item])).values()];
      show({ items: unique, next, loading: false });
    } catch {
      if (!mine.signal.aborted) show({ loading: false, failed: true });
    }
  }
  /** Reads again what is shown, so that nobody loses their place. */
  function refresh(quiet = false): void {
    retry = () => refresh();
    void load(async (signal) => {
      let page = await ask('', signal);
      const items = [...page.items];
      for (let i = 1; i < pages && page.next; i++) {
        page = await ask(page.next, signal);
        items.push(...page.items);
      }
      return { items, next: page.next };
    }, quiet);
  }
  function more(): void {
    if (last.loading || !last.next) return;
    retry = more;
    void load(async (signal) => {
      const page = await ask(last.next, signal);
      pages++;
      return { items: [...(last.items ?? []), ...page.items], next: page.next };
    });
  }
  /** Starts over, when `ask` now asks for something else. */
  function restart(): void {
    pages = 1;
    show({ items: undefined, next: '' });
    refresh();
  }
  /** Takes out an item that is gone, and reads the rest again. */
  function drop(gone: string): void {
    show({ items: last.items?.filter((item) => id(item) !== gone) });
    refresh();
  }
  refresh();
  onCleanup(() => running?.abort());
  return { state, refresh: () => refresh(), /** Refreshes without a sign of it. */ poll: () => refresh(true), restart, drop, more, retry: () => retry() };
}

export type List<T> = ReturnType<typeof createList<T>>;
