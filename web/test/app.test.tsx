// The Void components aren't loaded here: their events are sent by hand.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { copy } from '../src/copy';
import { fit, type Camera } from '../src/fit';
import { manifest, mount, unmount } from '../src/index';

vi.mock('@voidable/model-viewer', () => ({}));

const BASE = '/forts/home/api/replicator';
const SECRET = 'https://storage.example/object?signature=secret';

interface Call {
  method: string;
  url: string;
  body: unknown;
  init: RequestInit;
}
let el: HTMLElement;
let calls: Call[];
let answer: (call: Call) => unknown;
let logged: unknown[][];

const settle = () => vi.advanceTimersByTimeAsync(50);
const text = (within: Element = el) => within.textContent!.replace(/\s+/g, ' ');
const button = (name: string, within: Element = el) => {
  const found = [...within.querySelectorAll('void-button')].find((b) => b.textContent!.trim() === name);
  if (!found) throw new Error(`no button ${name} in ${text()}`);
  return found;
};
const buttons = () => [...new Set([...el.querySelectorAll('void-button, button')].map((b) => b.textContent!.trim()))].sort();
const press = (name: string, within?: Element) => {
  button(name, within).dispatchEvent(new CustomEvent('void-click', { bubbles: true }));
  return settle();
};
/** What sits on a line of controls: a menu counts as one. */
const lines = () => [...el.querySelectorAll('void-actions, void-toolbar, void-nav-links, void-dialog-actions, void-alert-actions')].map((line) => [...line.children].map((c) => (c.querySelector('[data-section]') ?? c).textContent!.replace(/\s+/g, ' ').trim()));
const menu = (within: Element) => [...within.querySelectorAll('void-dropdown-menu void-dropdown-menu-content > void-dropdown-menu-item')];
const choose = (name: string, within: Element) => {
  menu(within)
    .find((i) => i.textContent === name)!
    .dispatchEvent(new CustomEvent('void-select', { bubbles: true, detail: { value: '' } }));
  return settle();
};
/** Has a component say that the user changed it. */
const change = (target: Element, detail: object) => {
  target.dispatchEvent(new CustomEvent('void-change', { bubbles: true, detail }));
  return settle();
};
const dialog = () => el.querySelector('void-dialog')!;
const card = (title: string) => [...el.querySelectorAll('void-card')].find((c) => c.querySelector('void-card-title')!.textContent === title)!;
/** The printer whose page is open, which has to be this one. */
const shown = (name: string) => {
  const [view, ...more] = el.querySelectorAll('[data-printer]');
  expect([view?.getAttribute('aria-label'), more.length]).toEqual([name, 0]);
  return view!;
};
/** The large view of what printer a makes. */
const LIVE = '/printers/a/live';
const picker = () => el.querySelector('void-section-head void-select')!;
const fields = (within: Element) => Object.fromEntries([...within.querySelectorAll('dl > div')].map((d) => [d.querySelector('dt')!.textContent, d.querySelector('dd')!.textContent]));
/** The states said there, each as a dot and a word. */
const stateWords = (within: Element) => [...within.querySelectorAll('void-state')].map((b) => b.textContent);
const heat = (within: Element) => [...within.querySelectorAll('[data-heat]')].map((t) => [t.querySelector('span')!, t.querySelector('strong')!, ...t.querySelectorAll('[data-target]')].map((s) => s.textContent).join(' '));
const asked = (path: string) => calls.filter((c) => c.url.startsWith(BASE + path));

const summary = (id: string, more = {}) => ({ printer_id: id, display_name: `Printer ${id}`, driver: 'PRINTER_DRIVER_ELEGOO_CC2', ...more });
const status = (id: string, more = {}) => ({
  status: {
    ...summary(id),
    link: { phase: 'LINK_PHASE_UP', since: '2026-12-30T08:00:00Z' },
    freshness: 'OBSERVATION_FRESHNESS_FRESH',
    observed_at: '2026-12-30T09:00:00Z',
    state: 'PRINTER_STATE_PRINTING',
    ...more,
  },
});
const down = (more = {}) => ({ link: { phase: 'LINK_PHASE_DOWN', reason: 'timeout' }, state: 'PRINTER_STATE_OFFLINE', ...more });
const file = (id: string, kind: string, more = {}) => ({
  artifact_id: id,
  kind: `ARTIFACT_KIND_${kind}`,
  filename: `${id}.bin`,
  content_type: 'application/octet-stream',
  size_bytes: '2500000',
  created_at: '2026-12-30T09:00:00Z',
  ...more,
});

const bucket = (kind: string, id: string, more = {}) => ({ kind, id, name: `Bucket ${id}`, live_bytes: '2500000', ...more });
const usage = (more = {}) => ({ service: 'replicator', as_of: '2026-12-30T09:00:00Z', visible_live_bytes: '5000000', ...more });

async function open(route = '') {
  mount(el, { fort: 'home', apiBase: `${BASE}/`, connected: true, route: `/forts/home/replicator${route}` });
  await settle();
}
/** One printer with this status. */
const one = (more = {}) => (answer = (c) => (c.url.includes('/status') ? status('a', more) : { printers: [summary('a')] }));
/** These files, whose links all work. */
const stored = (...artifacts: object[]) =>
  (answer = (c) => {
    if (c.url.includes('/download-link')) return { url: SECRET, expires_at: '2026-12-30T10:00:00Z' };
    if (c.url === SECRET) return new Response('solid part');
    return c.url.includes('/status') ? status('a') : { artifacts };
  });

beforeEach(() => {
  vi.useFakeTimers({ now: new Date('2026-12-30T09:00:05Z') });
  el = document.createElement('main');
  document.body.append(el);
  calls = [];
  logged = [];
  for (const level of ['log', 'info', 'warn', 'error', 'debug'] as const) vi.spyOn(console, level).mockImplementation((...args) => void logged.push(args));
  vi.stubGlobal('fetch', async (url: string, init: RequestInit = {}) => {
    const call = { method: init.method ?? 'GET', url, body: typeof init.body === 'string' ? JSON.parse(init.body) : init.body, init };
    calls.push(call);
    const a = await answer(call);
    if (a instanceof Error) throw a;
    return a instanceof Response ? a : typeof a === 'number' ? new Response('{}', { status: a }) : new Response(JSON.stringify(a));
  });
});
afterEach(() => {
  unmount(el);
  el.remove();
  expect(JSON.stringify(logged)).not.toContain('secret');
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

it('is what /ui/health says', () => {
  expect(manifest).toEqual({ name: 'replicator', label: '3D Printers', route: '/replicator', display: 'nav' });
});

it('has no em dash in its words', () => {
  expect(JSON.stringify(copy)).not.toContain('—');
});

describe('printers', () => {
  it('shows a print large, with the way back and no control of it', async () => {
    one({
      nozzle_temp: { current_c: 180.4, target_c: 220 },
      bed_temp: { current_c: 60 },
      progress: { job_name: 'bracket', percent: 42, current_layer: 12, total_layers: 100, elapsed_seconds: '3723', remaining_seconds: '59' },
      exception_codes: [103, 7],
    });
    await open(LIVE);
    const view = shown('Printer a');
    expect([...view.querySelectorAll('header a')].map((a) => [a.textContent, a.getAttribute('href')])).toEqual([
      ['Printer a', '/forts/home/replicator/printers/a'],
    ]);
    expect(stateWords(view)).toEqual(['Printing']);
    expect(heat(view)).toEqual(['Nozzle 180° 220°', 'Bed 60°']);
    expect(view.querySelector('h2')!.textContent).toBe('bracket');
    expect((view.querySelector('void-progress') as HTMLElement & { value: number }).value).toBe(42);
    expect(text(view.querySelector('[data-stage]')!)).toContain('42%');
    expect(text(view)).toContain('Layer 12 of 100 · 42% · 1 h 02 min elapsed · 59 s left');
    expect(view.querySelector('void-alert')!.textContent).toBe('Alerts: 103, 7');
    expect(view.querySelector('void-select, void-button')).toBeNull();
    // What it has done isn't here, so it isn't asked for.
    expect(asked('/v1/printers/a/stats')).toEqual([]);
  });

  it('shows every printer state as a void-state, a dot and a word, and never as a badge', async () => {
    for (const [state, label, color] of [
      ['IDLE', 'Ready', 'success'],
      ['PREPARING', 'Preparing', 'info'],
      ['PRINTING', 'Printing', 'info'],
      ['PAUSED', 'Paused', 'caution'],
      ['COMPLETED', 'Completed', 'success'],
      ['STOPPED', 'Stopped', 'caution'],
      ['ERROR', 'Error', 'error'],
      ['OFFLINE', 'Offline', null],
      ['NEW', 'Unknown', 'caution'],
    ]) {
      one({ state: `PRINTER_STATE_${state}` });
      for (const route of ['', '/printers/a']) {
        await open(route);
        expect([...el.querySelectorAll('.rp-main void-state')].map((s) => [s.textContent, s.getAttribute('color')])).toEqual([[label, color]]);
        expect(el.querySelector('void-badge')).toBeNull();
        unmount(el);
      }
    }
  });

  it('drops a status that it can no longer read, and keeps asking', async () => {
    one();
    await open(LIVE);
    expect(stateWords(shown('Printer a'))).toEqual(['Printing']);
    answer = () => new TypeError('offline');
    await vi.advanceTimersByTimeAsync(10_000);
    expect(stateWords(shown('Printer a'))).toEqual([]);
    expect(text(shown('Printer a'))).toContain('Could not load printers.');
    one();
    await press('Try again');
    expect(stateWords(shown('Printer a'))).toEqual(['Printing']);
  });

  describe('of a print', () => {
    const PRINT = {
      nozzle_temp: { current_c: 219.8, target_c: 220 },
      bed_temp: { current_c: 60, target_c: 60 },
      progress: { job_name: 'bracket', percent: 42, current_layer: 84, total_layers: 200, elapsed_seconds: '3600', remaining_seconds: '4980' },
    };
    const job = (state: string, source?: string) => ({ job_id: `pjob_${state}`, printer_id: 'a', status: `JOB_STATUS_${state}`, printable_artifact_id: 'art_g', source_artifact_id: source });
    /** Printer a prints, b is idle and c is offline. */
    const fleet = (jobs: object[], files: Record<string, object>, print: object = PRINT) =>
      (answer = (c) => {
        const { pathname } = new URL(c.url, 'http://ui');
        const id = pathname.split('/').at(-1)!;
        if (c.url === SECRET) return new Response('solid part');
        if (pathname.endsWith('/download-link')) return { url: SECRET };
        if (pathname.endsWith('/v1/printers')) return { printers: ['a', 'b', 'c'].map((p) => summary(p)) };
        if (pathname.endsWith('/a/status')) return status('a', print);
        if (pathname.endsWith('/b/status')) return status('b', { state: 'PRINTER_STATE_IDLE', nozzle_temp: { current_c: 24.5, target_c: 0 } });
        if (pathname.endsWith('/c/status')) return status('c', down({ freshness: 'OBSERVATION_FRESHNESS_STALE' }));
        if (pathname.endsWith('/jobs')) return { jobs };
        return files[id] ? { artifact: files[id] } : 404;
      });
    const viewer = () => el.querySelector('void-model-viewer') as (HTMLElement & { model: Blob }) | null;

    it('renders Voidable 3D model viewer for active prints and none on idle and offline printers', async () => {
      const files = { stl: file('stl', 'MODEL_STL', { filename: 'bracket.stl' }), next: file('next', 'MODEL_3MF') };
      fleet([job('DISPATCHING', 'next'), job('PRINTING', 'stl'), job('QUEUED', 'next')], files);
      await open(LIVE);
      // Only the printer in view is asked for its jobs, and only the files of that print are read.
      expect(calls.filter((c) => c.url.includes('/jobs?page_size=50')).map((c) => [c.method, c.url])).toEqual([['GET', `${BASE}/v1/printers/a/jobs?page_size=50`]]);
      expect(calls.filter((c) => c.url.includes('/artifacts/')).map((c) => [c.url, c.body])).toEqual([
        [`${BASE}/v1/artifacts/art_g`, undefined],
        [`${BASE}/v1/artifacts/stl`, undefined],
        [`${BASE}/v1/artifacts/stl/download-link`, { disposition: 'attachment' }],
      ]);
      expect(calls.find((c) => c.url === SECRET)!.init).toMatchObject({ credentials: 'omit', referrerPolicy: 'no-referrer' });

      const print = shown('Printer a');
      expect(print.contains(viewer())).toBe(true);
      expect(viewer()!.getAttribute('loading')).toBe('lazy');
      expect(viewer()!.getAttribute('format')).toBe('stl');
      expect(viewer()!.getAttribute('aria-label')).toBe('bracket.stl');
      expect(viewer()!.model.size).toBe('solid part'.length);
      // A lazy view that is hidden would never load.
      expect(viewer()!.closest('[hidden]')).toBeNull();
      expect(text(print)).toContain('Loading 3D preview...');
      viewer()!.dispatchEvent(new CustomEvent('void-load'));
      await settle();
      expect(text(print)).not.toContain('Loading 3D preview...');
      expect(text(print)).toContain('42%');
      expect(text(print)).toContain('Layer 84 of 200 · 1 h elapsed · 1 h 23 min left');
      expect((print.querySelector('void-progress') as HTMLElement & { value: number }).value).toBe(42);
      expect(heat(print)).toEqual(['Nozzle 220°', 'Bed 60°']);

      // The view is left alone while the numbers beside it go on.
      const before = viewer();
      fleet([job('PRINTING', 'stl')], files, { ...PRINT, progress: { ...PRINT.progress, percent: 43 } });
      await vi.advanceTimersByTimeAsync(10_000);
      expect(text(shown('Printer a'))).toContain('43%');
      expect(viewer()).toBe(before);
      // The next print has another model.
      fleet([job('PAUSED', 'next')], files, { ...PRINT, state: 'PRINTER_STATE_PAUSED' });
      await vi.advanceTimersByTimeAsync(20_000);
      expect(viewer()!.getAttribute('format')).toBe('3mf');
      expect(el.innerHTML).not.toContain('secret');
      unmount(el);

      for (const id of ['b', 'c']) {
        await open(`/printers/${id}/live`);
        const calm = shown(`Printer ${id}`);
        expect(text(calm)).toContain('Nothing is printing');
        expect(calm.querySelector('void-model-viewer, void-progress, [data-stage], [data-heat], void-alert')).toBeNull();
        unmount(el);
      }
    });

    it('tracks live layer progress, scrubs every layer on one upright slider, and returns to live with Current progress', async () => {
      const files = { stl: file('stl', 'MODEL_STL'), next: file('next', 'MODEL_3MF') };
      const at = (current_layer: number | undefined, more = {}) => fleet([job('PRINTING', 'stl')], files, { ...PRINT, progress: { ...PRINT.progress, current_layer, ...more } });
      const poll = () => vi.advanceTimersByTimeAsync(10_000);
      const back = () => [...el.querySelectorAll('void-button')].filter((b) => b.textContent === 'Current progress');
      const slider = () => el.querySelector('void-slider') as HTMLElement & { min: number; max: number; value: number };
      const readout = () => el.querySelector('[data-scrubber] output')!.textContent;
      const mark = () => el.querySelector('[data-live]')?.getAttribute('data-live');
      /** Checks what is looked at, and that the way back is there only away from the print, which is `live`. */
      const looksAt = (n: number, live?: number) => {
        expect([slider().value, readout()]).toEqual([n, `Layer ${n} of 200`]);
        expect([back().length, mark()]).toEqual(live === undefined ? [0, undefined] : [1, String(live)]);
      };
      at(84);
      await open(LIVE);
      // One slider, stood upright, and no box to check.
      expect([el.querySelectorAll('void-slider').length, el.querySelector('void-checkbox')]).toEqual([1, null]);
      expect(slider().getAttribute('style')).toContain('rotate(-90deg)');
      expect(slider().getAttribute('aria-label')).toBe('Inspect layer');
      expect([slider().min, slider().max]).toEqual([1, 200]);
      looksAt(84);
      const view = viewer();
      expect(view).toBeTruthy();
      const loads = () => calls.filter((c) => c.url === SECRET).length;
      expect(loads()).toBe(1);

      at(90);
      await poll();
      looksAt(90);

      // Once moved, it stays where it is while the print goes on.
      await change(slider(), { value: 30 });
      looksAt(30, 90);
      at(96);
      await poll();
      looksAt(30, 96);
      expect(text(shown('Printer a'))).toContain('Layer 96 of 200');
      for (let n = 1; n <= 200; n++) {
        slider().dispatchEvent(new CustomEvent('void-input', { bubbles: true, detail: { value: n } }));
        await settle();
        looksAt(n, 96);
        expect(viewer()).toBe(view);
      }
      await press('Current progress');
      looksAt(96);

      // A finger or a mouse drags it up and down, from end to end, and not once it is let go.
      const track = el.querySelector('[data-scrubber]') as HTMLElement;
      track.getBoundingClientRect = () => ({ top: 100, bottom: 515, height: 415 }) as DOMRect;
      // The events made here have no active pointer behind them, which jsdom refuses to capture.
      track.setPointerCapture = () => {};
      const point = async (type: string, clientY: number) => {
        track.dispatchEvent(new MouseEvent(type, { bubbles: true, cancelable: true, clientY }));
        await settle();
      };
      // A phone shows the readout only while the slider is used.
      const used = () => track.hasAttribute('data-used');
      await point('pointermove', 300);
      looksAt(96);
      expect(used()).toBe(false);
      for (const [type, y, n] of [['pointerdown', 507, 1], ['pointermove', 307, 101], ['pointermove', 108, 200], ['pointermove', 0, 200], ['pointermove', 900, 1]] as const) {
        await point(type, y);
        looksAt(n, 96);
        expect(used()).toBe(true);
      }
      await point('pointerup', 900);
      expect(used()).toBe(false);
      slider().dispatchEvent(new KeyboardEvent('keydown', { bubbles: true, key: 'ArrowUp' }));
      expect(used()).toBe(true);
      slider().dispatchEvent(new FocusEvent('focusout', { bubbles: true }));
      expect(used()).toBe(false);
      await point('pointermove', 307);
      looksAt(1, 96);
      await press('Current progress');
      looksAt(96);
      at(97);
      await poll();
      looksAt(97);

      await change(slider(), { value: 12 });
      looksAt(12, 97);
      expect(viewer()).toBe(view);
      expect(loads()).toBe(1);

      // Another print is followed from its start.
      at(4, { job_name: 'hinge' });
      await poll();
      looksAt(4);
      unmount(el);

      // Without a number of layers it goes by percent.
      at(undefined, { total_layers: undefined });
      await open(LIVE);
      expect([slider().min, slider().max, slider().value, readout()]).toEqual([0, 100, 42, '42%']);
      await change(slider(), { value: 0 });
      expect([back().length, mark(), readout()]).toEqual([1, '42', '0%']);
      expect(calls.filter((c) => c.method !== 'GET' && !c.url.includes('/download-link'))).toEqual([]);
    });

    it('sets built-height in mm for G-code layers and in layer-share percent for STL models without using time percent or remounting', async () => {
      const files = { art_g: file('art_g', 'GCODE', { filename: 'bracket.gcode' }), stl: file('stl', 'MODEL_STL') };
      const layers = Array.from({ length: 200 }, (_, i) => Number((0.25 + i * 0.2).toFixed(2)));
      const say = (jobs: object[], more: object) => fleet(jobs, files, { ...PRINT, progress: { ...PRINT.progress, ...more } });
      const poll = () => vi.advanceTimersByTimeAsync(10_000);
      const built = () => viewer()!.getAttribute('built-height');
      const slider = () => el.querySelector('void-slider') as HTMLElement & { min: number; max: number };
      const readout = () => el.querySelector('[data-scrubber] output')!.textContent;
      const load = (detail: object | null = null) => {
        viewer()!.dispatchEvent(new CustomEvent('void-load', { detail }));
        return settle();
      };
      const reads = () => calls.filter((c) => c.url === SECRET).length;

      // The G-code leads, also when there is a model. The time is never the height: 42% here is not layer 90.
      const both = [job('PRINTING', 'stl')];
      say(both, { current_layer: 90 });
      await open(LIVE);
      const view = viewer()!;
      expect([view.getAttribute('format'), view.getAttribute('aria-label')]).toEqual(['gcode', 'bracket.gcode']);
      await load({ layers });
      expect(built()).toBe(String(layers[89]));
      const camera = vi.fn();
      Object.defineProperty(view, 'camera', { set: camera, get: () => null });
      say(both, { current_layer: 91, percent: 60 });
      await poll();
      expect(built()).toBe(String(layers[90]));
      for (const n of [1, 137, 200]) {
        await change(slider(), { value: n });
        expect([built(), readout()]).toEqual([String(layers[n - 1]), `Layer ${n} of 200`]);
      }
      await press('Current progress');
      expect(built()).toBe(String(layers[90]));
      say(both, { current_layer: 0 });
      await poll();
      expect(built()).toBe('0');
      expect(viewer()).toBe(view);
      expect([reads(), camera.mock.calls.length]).toEqual([1, 0]);
      unmount(el);

      // The file says how many layers there are when the printer doesn't.
      say([job('PRINTING')], { current_layer: 50, total_layers: undefined });
      await open(LIVE);
      expect(built()).toBeNull();
      await load({ layers });
      expect([built(), readout(), slider().min, slider().max]).toEqual([String(layers[49]), 'Layer 50 of 200', 1, 200]);
      unmount(el);

      // Without a layer from the printer nothing is cut, and no layer is named, until the user picks one.
      say([job('PRINTING')], { current_layer: undefined, total_layers: undefined });
      await open(LIVE);
      // A percentage that was picked while the file loads is not taken for a layer.
      await change(slider(), { value: 60 });
      await load({ layers });
      expect([built(), readout()]).toEqual([null, '42%']);
      await change(slider(), { value: 10 });
      expect([built(), readout()]).toEqual([String(layers[9]), 'Layer 10 of 200']);
      unmount(el);

      // A model has no layers of its own: it goes by the share of them.
      delete (files as Record<string, object>).art_g;
      say(both, { current_layer: 50, percent: 77 });
      await open(LIVE);
      const solid = viewer()!;
      expect(solid.getAttribute('format')).toBe('stl');
      await load();
      expect(built()).toBe('25%');
      await change(slider(), { value: 150 });
      expect(built()).toBe('75%');
      await press('Current progress');
      expect(built()).toBe('25%');
      // With only the time to go by, all of it is solid, wherever the slider is.
      say(both, { current_layer: undefined, total_layers: undefined });
      await poll();
      expect([built(), readout()]).toEqual([null, '42%']);
      await change(slider(), { value: 60 });
      expect(built()).toBeNull();
      say(both, { current_layer: 50, total_layers: undefined });
      await poll();
      expect(built()).toBeNull();
      expect(viewer()).toBe(solid);
    });

    it('gives the model a stage without any control or text of the job in it', async () => {
      fleet([job('PRINTING', 'stl')], { stl: file('stl', 'MODEL_STL') });
      await open(LIVE);
      const view = shown('Printer a');
      const stage = view.querySelector('[data-stage]')!;
      viewer()!.dispatchEvent(new CustomEvent('void-load'));
      await settle();
      expect(text(stage)).toBe('');
      expect(stage.querySelector('void-button, void-slider, void-checkbox, void-badge, void-state, void-progress, void-alert')).toBeNull();
      // Nor do the stage and the controls share a box.
      expect(stage.closest('void-card')).toBeNull();
      await change(view.querySelector('void-slider')!, { value: 150 });
      expect(view.querySelector('output')!.textContent).toBe('Layer 150 of 200');
      await vi.advanceTimersByTimeAsync(10_000);
      expect(view.querySelector('output')!.textContent).toBe('Layer 150 of 200');
      expect(calls.filter((c) => c.method !== 'GET' && !c.url.includes('/download-link'))).toEqual([]);
    });

    it('draws the progress of a print without a model, or whose model cannot be shown', async () => {
      const odd = { g: file('g', 'NEW') };
      for (const jobs of [[], [job('PRINTING')], [job('PRINTING', 'g')], [job('PRINTING', 'gone')], [job('QUEUED', 'g')]]) {
        fleet(jobs, odd);
        await open(LIVE);
        const stage = shown('Printer a').querySelector('[data-stage]')!;
        expect(viewer()).toBeNull();
        expect(text(stage)).toContain('42%');
        expect(text(stage)).toContain('No 3D model attached');
        expect(calls.some((c) => c.url.includes('/download-link'))).toBe(false);
        unmount(el);
      }
      fleet([job('PRINTING', 'stl')], { stl: file('stl', 'MODEL_STL') });
      await open(LIVE);
      viewer()!.dispatchEvent(new CustomEvent('void-error', { detail: { code: 'WEBGL_UNAVAILABLE' } }));
      await settle();
      expect(viewer()).toBeNull();
      expect(text(shown('Printer a').querySelector('[data-stage]')!)).toContain('42%');
      expect(text(shown('Printer a'))).toContain('Could not load preview.');
      expect(text(shown('Printer a'))).not.toContain('No 3D model attached');
    });
  });

  it('says when there are none, or they cannot be read', async () => {
    answer = () => 500;
    await open();
    expect(text()).toContain('Could not load printers.');
    answer = () => ({});
    await press('Try again');
    expect(text()).toContain('No printers found');
    expect(text()).toContain('Connect a 3D printer to see its status here.');
  });
});

it('renders thumbnail rows on Queue, a few at a time', async () => {
  const names = { stl: 'bracket.stl', two: 'hinge.stl', odd: 'broken.stl' };
  const files: Record<string, object> = Object.fromEntries(Object.entries(names).map(([id, filename]) => [id, file(id, 'MODEL_STL', { filename })]));
  const job = (id: string, state: string, position: number, source?: string) => ({
    job_id: id,
    printer_id: 'b',
    queue_version: '7',
    position,
    status: `JOB_STATUS_${state}`,
    printable_artifact_id: `g_${id}`,
    source_artifact_id: source,
    options: { bed_type: 'Textured PEI Plate' },
    created_by: 'kim',
    created_at: '2026-12-30T09:00:00Z',
    updated_at: '2026-12-30T09:00:00Z',
  });
  const jobs = [job('j1', 'PRINTING', 1, 'stl'), job('j2', 'AWAITING_CONFIRMATION', 2, 'two'), job('j3', 'QUEUED', 3, 'stl'), job('j4', 'QUEUED', 4), job('j5', 'COMPLETED', 0, 'odd'), job('j6', 'FAILED', 0, 'two')];
  const states: Record<string, object> = {
    a: { state: 'PRINTER_STATE_IDLE' },
    b: { progress: { job_name: 'bracket', percent: 42, current_layer: 84, total_layers: 200 } },
    c: { state: 'PRINTER_STATE_PAUSED', progress: { job_name: 'vase', percent: 10, current_layer: 5, total_layers: 50 } },
  };
  answer = (c) => {
    const { pathname } = new URL(c.url, 'http://ui');
    const id = pathname.split('/').at(-1)!;
    const printer = /printers\/(.)\//.exec(pathname)?.[1];
    if (c.url === SECRET) return new Response('solid part');
    if (pathname.endsWith('/download-link')) return { url: SECRET };
    if (pathname.endsWith('/status')) return status(printer!, states[printer!]);
    if (pathname.endsWith('/jobs')) return printer === 'b' ? { jobs } : {};
    if (pathname.endsWith('/v1/printers')) return { printers: ['a', 'b', 'c'].map((p) => summary(p)) };
    return files[id] ? { artifact: files[id] } : 404;
  };
  const drawn: string[] = [];
  vi.stubGlobal('URL', Object.assign(class extends URL {}, { createObjectURL: () => `blob:${drawn.push('')}`, revokeObjectURL: vi.fn() }));
  const views = () => [...el.querySelectorAll('void-model-viewer')];
  const row = (id: string) => el.querySelector(`[data-job="${id}"]`)!;
  const picture = (id: string) => row(id).querySelector('[data-thumbnail] img');

  await open();
  expect([...el.querySelectorAll('nav [data-section]')].map((a) => a.textContent)).toEqual(['Printers', 'Queue', 'Files', 'Storage']);
  expect(el.querySelector('[data-job], [data-thumbnail]')).toBeNull();

  // Queue: rows with pictures, and no stage.
  (el.querySelectorAll('nav a')[1] as HTMLElement).click();
  await settle();
  await change(picker(), { value: 'b' });
  expect(el.querySelector('[data-stage], [data-scrubber]')).toBeNull();
  for (const { job_id } of jobs) expect(row(job_id).querySelectorAll('[data-thumbnail]')).toHaveLength(1);
  // However many rows there are, few views draw at once, and each is gone when its picture is there.
  const viewed: string[] = [];
  while (views().length > 0) {
    expect(views().length).toBeLessThanOrEqual(2);
    const view = views()[0]!;
    const name = view.getAttribute('aria-label')!;
    viewed.push(name);
    expect(view.closest('[data-thumbnail]')).toBeTruthy();
    if (name === 'broken.stl') view.dispatchEvent(new CustomEvent('void-error', { detail: { code: 'PARSE_FAILED' } }));
    else {
      const far = { position: { x: 200, y: -350, z: 215 }, target: { x: 0, y: 0, z: 0 }, up: { x: 0, y: 0, z: 1 }, fov: 30 };
      const size = { x: 50, y: 50, z: 50 };
      // The part fills the picture, also where nothing is laid out yet.
      const toBlob = async () => {
        expect((view as Element & { camera?: Camera }).camera).toEqual(fit(far, size, 1.6));
        return new Blob(['picture']);
      };
      Object.assign(view, { camera: far, toBlob });
      view.dispatchEvent(new CustomEvent('void-load', { detail: { size } }));
    }
    await settle();
    expect(view.isConnected).toBe(false);
  }
  // A model of more than one job is drawn once.
  expect(viewed.sort()).toEqual(['bracket.stl', 'broken.stl', 'hinge.stl']);
  expect(['j1', 'j2', 'j3', 'j6'].map((id) => picture(id)?.getAttribute('alt'))).toEqual(['bracket.stl', 'hinge.stl', 'bracket.stl', 'hinge.stl']);
  expect(picture('j3')!.getAttribute('src')).toBe(picture('j1')!.getAttribute('src'));
  expect(text(row('j4').querySelector('[data-thumbnail]')!)).toContain('No 3D model attached');
  expect(text(row('j5').querySelector('[data-thumbnail]')!)).toContain('Could not load preview.');

  // Beside the picture is what the job is, and what can be done.
  expect(stateWords(row('j1'))).toEqual(['Printing']);
  for (const word of ['Layer 84 / 200', 'Build plate: Textured PEI Plate', 'Queued by: kim']) expect(text(row('j1'))).toContain(word);
  expect([...row('j1').querySelectorAll('void-actions > void-button')].map((b) => b.textContent)).toEqual(['Pause', 'Cancel job']);
  expect(text(row('j2'))).toContain('Waiting for a person to confirm the print bed is clear.');
  expect(menu(row('j3')).map((i) => i.textContent)).toEqual(['Preview', 'Details', 'Cancel job']);
  expect(['j1', 'j2', 'j3', 'j5'].map((id) => row(id).querySelector('[data-place]')?.textContent)).toEqual(['1', '2', '3', undefined]);
  expect(el.innerHTML).not.toContain('secret');

  // The pictures are still there after a look elsewhere, and go with the page.
  calls = [];
  (el.querySelectorAll('nav a')[2] as HTMLElement).click();
  await settle();
  (el.querySelectorAll('nav a')[1] as HTMLElement).click();
  await settle();
  await change(picker(), { value: 'b' });
  expect(picture('j1')).toBeTruthy();
  expect(calls.filter((c) => c.url.includes('/artifacts/stl'))).toEqual([]);
  unmount(el);
  expect(URL.revokeObjectURL).toHaveBeenCalledTimes(drawn.length);
});

it('enforces at most 4 controls per action bar and routes secondary file actions through overflow menu', async () => {
  const check = () => {
    expect(lines().length).toBeGreaterThan(0);
    for (const line of lines()) expect(line.length).toBeLessThanOrEqual(4);
  };
  one();
  await open();
  check();
  expect(lines()).toEqual([['Printers', 'Queue', 'Files', 'Storage']]);
  unmount(el);

  stored(file('part', 'MODEL_STL'), file('job', 'GCODE'));
  await open('/files');
  check();
  expect(lines()[1]).toEqual(['Upload file', 'Refresh']);
  const rows = ['part.bin', 'job.bin'].map((name) => card(name).querySelector('void-actions')!);
  expect(rows.map((row) => [...row.children].map((c) => c.localName))).toEqual([
    ['void-button', 'void-button', 'void-dropdown-menu'],
    ['void-button', 'void-button', 'void-dropdown-menu'],
  ]);
  for (const row of rows) {
    expect(menu(row).map((i) => i.textContent)).toEqual(['Details', 'Delete']);
    const inline = [...row.querySelectorAll('void-button')];
    expect(inline.map((b) => b.textContent)).not.toContain('Details');
    expect(inline.map((b) => b.textContent)).not.toContain('Delete');
    expect(inline.at(-1)!.textContent).toBe('⋯');
    expect(inline.at(-1)!.getAttribute('aria-label')).toContain('More actions');
  }
  await press('Upload file');
  check();
  unmount(el);

  answer = () => usage({ buckets: [bucket('printer', 'a')], next_page_token: 't2' });
  await open('/storage');
  check();
  expect([...el.querySelector('void-section-head void-actions')!.children].map((c) => c.localName)).toEqual(['void-select', 'void-button']);
});

describe('the camera', () => {
  /** Where the corners of the box are in the picture: 1 is its edge. */
  const corners = (c: Camera, size: { x: number; y: number; z: number }, aspect: number) => {
    const minus = (a: Camera['up'], b: Camera['up']) => ({ x: a.x - b.x, y: a.y - b.y, z: a.z - b.z });
    const dot = (a: Camera['up'], b: Camera['up']) => a.x * b.x + a.y * b.y + a.z * b.z;
    const long = minus(c.position, c.target);
    const distance = Math.hypot(long.x, long.y, long.z);
    const back = { x: long.x / distance, y: long.y / distance, z: long.z / distance };
    const right = { x: c.up.y * back.z - c.up.z * back.y, y: c.up.z * back.x - c.up.x * back.z, z: c.up.x * back.y - c.up.y * back.x };
    const half = Math.tan((c.fov * Math.PI) / 360);
    return [-0.5, 0.5].flatMap((x) =>
      [-0.5, 0.5].flatMap((y) =>
        [-0.5, 0.5].map((z) => {
          const eye = minus({ x: x * size.x, y: y * size.y, z: z * size.z }, c.position);
          const depth = -dot(eye, back) * half;
          return [dot(eye, right) / depth / aspect, dot(eye, c.up) / depth];
        }),
      ),
    );
  };

  it.each([
    ['flat', { x: 120, y: 80, z: 4 }],
    ['tall', { x: 10, y: 10, z: 200 }],
    ['cubic', { x: 50, y: 50, z: 50 }],
  ])('shows all of a %s part, as large as the view holds', (_, size) => {
    const now = { position: { x: 200, y: -350, z: 215 }, target: { x: 0, y: 0, z: 0 }, up: { x: 0, y: 0, z: 1 }, fov: 30 };
    for (const aspect of [0.5, 1, 2.8]) {
      const reach = Math.max(...corners(fit(now, size, aspect), size, aspect).flat().map(Math.abs));
      expect(reach).toBeLessThan(1);
      expect(reach).toBeGreaterThan(0.9);
    }
  });
});

describe('files', () => {
  it('lists the files', async () => {
    stored(file('part', 'MODEL_STL', { printer_id: 'a' }), file('job', 'GCODE'), file('odd', 'NEW'));
    await open('/files');
    expect(fields(card('part.bin'))).toMatchObject({ Type: 'STL model', Size: '2.5 MB', Printer: 'Printer a' });
    expect(fields(card('job.bin'))).toMatchObject({ Type: 'G-code', Printer: '-' });
    expect(fields(card('odd.bin'))).toMatchObject({ Type: 'File' });
    expect(button('Preview', card('job.bin')).getAttribute('aria-label')).toBe('Preview job.bin');
    expect(() => button('Preview', card('odd.bin'))).toThrow();
  });

  it.each([
    ['MODEL_STL', 'stl'],
    ['MODEL_3MF', '3mf'],
    ['MODEL_STEP', 'step'],
  ])('previews %s from the bytes of an attachment link', async (kind, format) => {
    stored(file('part', kind));
    await open('/files');
    await press('Preview');
    expect(asked('/v1/artifacts/part/download-link').map((c) => [c.method, c.body])).toEqual([['POST', { disposition: 'attachment' }]]);
    const read = calls.find((c) => c.url === SECRET)!;
    expect(read.init).toMatchObject({ credentials: 'omit', referrerPolicy: 'no-referrer' });
    const viewer = dialog().querySelector('void-model-viewer') as HTMLElement & { model: Blob };
    expect(viewer.getAttribute('format')).toBe(format);
    expect(viewer.model.size).toBe('solid part'.length);
    expect(text(dialog())).toContain('Loading 3D preview...');
    viewer.dispatchEvent(new CustomEvent('void-load'));
    await settle();
    expect(text(dialog())).not.toContain('Loading 3D preview...');
    await press('Close');
    expect(dialog()).toBeNull();
  });

  it('says when a model cannot be shown, without its link', async () => {
    stored(file('part', 'MODEL_STL'));
    const ok = answer;
    answer = (c) => (c.url === SECRET ? new TypeError(`cannot fetch ${SECRET}`) : ok(c));
    await open('/files');
    await press('Preview');
    expect(text(dialog())).toContain('Could not load preview.');
    await press('Close');
    answer = ok;
    await press('Preview');
    dialog().querySelector('void-model-viewer')!.dispatchEvent(new CustomEvent('void-error', { detail: { code: 'PARSE_FAILED' } }));
    await settle();
    expect(text(dialog())).toContain('Could not load preview.');
    expect(el.innerHTML).not.toContain('secret');
  });

  it('previews G-code files in Files and falls back cleanly on TOO_LARGE errors', async () => {
    const TOO_LARGE = 'This file is too large to preview here.';
    const view = () => el.querySelector('void-model-viewer')!;
    const refuse = (code = 'TOO_LARGE') => {
      view().dispatchEvent(new CustomEvent('void-error', { detail: { code } }));
      return settle();
    };
    const gcode = file('g', 'GCODE', { filename: 'part.gcode' });
    stored(gcode);
    await open('/files');
    await press('Preview', card('part.gcode'));
    expect(asked('/v1/artifacts/g/download-link').map((c) => c.body)).toEqual([{ disposition: 'attachment' }]);
    expect(view().getAttribute('format')).toBe('gcode');
    await refuse();
    expect(text(dialog())).toContain(TOO_LARGE);
    expect(text(dialog())).not.toContain('Could not load preview.');
    expect(view()).toBeNull();
    unmount(el);

    // The live view and Queue, for a job with a model and for one with only its G-code.
    const files: Record<string, object> = { g: gcode, stl: file('stl', 'MODEL_STL', { filename: 'part.stl' }) };
    const job = (source?: string) => ({ job_id: 'j', printer_id: 'a', status: 'JOB_STATUS_PRINTING', printable_artifact_id: 'g', source_artifact_id: source });
    const serve = (source?: string, read: () => unknown = () => new Response('G1')) =>
      (answer = (c) => {
        const { pathname } = new URL(c.url, 'http://ui');
        if (c.url === SECRET) return read();
        if (pathname.endsWith('/download-link')) return { url: SECRET };
        if (pathname.endsWith('/status')) return status('a', { progress: { job_name: 'part', percent: 42, current_layer: 50, total_layers: 200 } });
        if (pathname.endsWith('/jobs')) return { jobs: [job(source)] };
        if (pathname.endsWith('/v1/printers')) return { printers: [summary('a')] };
        return { artifact: files[pathname.split('/').at(-1)!] };
      });
    for (const code of ['TOO_LARGE', 'PARSE_FAILED']) {
      serve('stl');
      await open(LIVE);
      expect(view().getAttribute('format')).toBe('gcode');
      await refuse(code);
      expect([view().getAttribute('format'), view().getAttribute('aria-label'), view().getAttribute('built-height')]).toEqual(['stl', 'part.stl', '25%']);
      expect(text()).not.toContain(TOO_LARGE);
      // The next answers of the printer don't bring the G-code back.
      const model = view();
      await vi.advanceTimersByTimeAsync(20_000);
      expect(view()).toBe(model);
      unmount(el);
    }
    // Nor does a file whose bytes can't be had stand in the way.
    let first = true;
    serve('stl', () => (first ? ((first = false), 403) : new Response('solid part')));
    await open(LIVE);
    expect(view().getAttribute('format')).toBe('stl');
    unmount(el);

    serve();
    await open(LIVE);
    await refuse();
    expect(view()).toBeNull();
    expect(text(el.querySelector('[data-stage]')!)).toContain(TOO_LARGE);
    expect(text(el.querySelector('[data-stage]')!)).toContain('42%');
    await open('/queue');
    expect(view().closest('[data-thumbnail]')).toBeTruthy();
    expect(view().getAttribute('format')).toBe('gcode');
    await refuse();
    expect(view()).toBeNull();
    expect(el.querySelector('[data-thumbnail] img')).toBeNull();
    expect(el.querySelector('[data-thumbnail] svg')).toBeTruthy();
    unmount(el);

    // The picture is of the model if there is one.
    serve('stl');
    await open('/queue');
    expect(view().getAttribute('format')).toBe('stl');
    expect(el.innerHTML).not.toContain('secret');
  });

  it('stops reading a model when the preview is closed', async () => {
    stored(file('part', 'MODEL_STL'));
    const ok = answer;
    answer = (c) => (c.url === SECRET ? new Response(new ReadableStream()) : ok(c));
    await open('/files');
    await press('Preview');
    await press('Close');
    expect(calls.find((c) => c.url === SECRET)!.init.signal!.aborted).toBe(true);
  });

  it.each([
    ['SNAPSHOT', 'image/png', 'img'],
    ['TIMELAPSE', 'video/mp4', 'video'],
  ])('previews a %s by an inline link', async (kind, type, tag) => {
    stored(file('media', kind, { content_type: type }), file('unsafe', kind, { content_type: 'image/svg+xml' }));
    await open('/files');
    expect(() => button('Preview', card('unsafe.bin'))).toThrow();
    await press('Preview');
    expect(asked('/v1/artifacts/media/download-link').map((c) => c.body)).toEqual([{ disposition: 'inline' }]);
    expect(dialog().querySelector(tag)!.getAttribute('src')).toBe(SECRET);
  });

  it('downloads by an attachment link', async () => {
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      expect([this.href, this.rel]).toEqual([SECRET, 'noopener noreferrer']);
    });
    stored(file('photo', 'SNAPSHOT', { content_type: 'image/png' }));
    await open('/files');
    await press('Download');
    expect(asked('/v1/artifacts/photo/download-link').map((c) => c.body)).toEqual([{ disposition: 'attachment' }]);
    expect(click).toHaveBeenCalledOnce();
    answer = () => 404;
    await press('Download');
    expect(text()).toContain('Could not get download link.');
  });

  it('uploads a file with contract part order and refreshes the file list', async () => {
    const files = [file('part', 'GCODE')];
    let refuse = true;
    answer = (c) => {
      if (c.url.includes('/v1/printers?')) return c.url.includes('page_token=t2') ? { printers: [summary('b')] } : { printers: [summary('a')], next_page_token: 't2' };
      if (c.method !== 'POST') return { artifacts: files };
      if (refuse) return 413;
      files.unshift(file('new', 'MODEL_3MF'));
      return new Response(JSON.stringify({ artifact: files[0] }), { status: 201 });
    };
    await open('/files');
    await press('Upload file');
    const [kind, printer] = dialog().querySelectorAll('void-select');
    expect([...kind!.querySelectorAll('option')].map((o) => o.textContent)).toEqual(['STL model', '3MF model', 'STEP model', 'G-code', 'Timelapse', 'Snapshot']);
    expect([...printer!.querySelectorAll('option')].map((o) => o.textContent)).toEqual(['None', 'Printer a', 'Printer b']);
    // Nothing is sent without a file.
    await press('Upload', dialog());
    expect(asked('/v1/artifacts').filter((c) => c.method === 'POST')).toEqual([]);

    const chosen = new File(['solid part'], 'Bracket v2.3MF');
    await change(dialog().querySelector('void-file-upload')!, { files: [chosen], value: [chosen] });
    // The name says what it is, until the user does.
    expect(kind!.querySelector('select')!.selectedOptions[0]!.textContent).toBe('3MF model');
    await press('Upload', dialog());
    expect(text(dialog())).toContain('Could not upload file.');

    refuse = false;
    await change(kind!, { value: kind!.querySelectorAll('option')[3]!.value });
    await change(printer!, { value: 'b' });
    calls = [];
    await press('Upload', dialog());
    const [post, ...then] = asked('/v1/artifacts');
    expect([post!.method, post!.url]).toEqual(['POST', `${BASE}/v1/artifacts`]);
    const parts = [...(post!.body as FormData).entries()];
    expect(parts.map(([name]) => name)).toEqual(['kind', 'printer_id', 'file']);
    expect(parts.slice(0, 2).map(([, value]) => value)).toEqual(['ARTIFACT_KIND_GCODE', 'b']);
    expect((parts[2]![1] as File).name).toBe('Bracket v2.3MF');
    expect(new Headers(post!.init.headers).has('Content-Type')).toBe(false);
    expect(then.map((c) => c.method)).toEqual(['GET']);
    expect(dialog()).toBeNull();
    expect(card('new.bin')).toBeTruthy();

    // Without a printer that part is left out.
    await press('Upload file');
    await change(dialog().querySelector('void-file-upload')!, { files: [chosen], value: [chosen] });
    calls = [];
    await press('Upload', dialog());
    expect([...(asked('/v1/artifacts')[0]!.body as FormData).keys()]).toEqual(['kind', 'file']);
  });

  it('stops an upload when its dialog is closed', async () => {
    stored(file('part', 'GCODE'));
    const ok = answer;
    answer = (c) => (c.method === 'POST' ? new Promise(() => undefined) : ok(c));
    await open('/files');
    await press('Upload file');
    await change(dialog().querySelector('void-file-upload')!, { files: [new File(['x'], 'x.stl')] });
    await press('Upload', dialog());
    expect(text(dialog())).toContain('Uploading...');
    // However long it takes.
    await vi.advanceTimersByTimeAsync(600_000);
    const { signal } = calls.find((c) => c.method === 'POST')!.init;
    expect(signal!.aborted).toBe(false);
    await press('Cancel', dialog());
    expect(signal!.aborted).toBe(true);
    expect(dialog()).toBeNull();
  });

  it('shows file details from GET /v1/artifacts/:id and deletes a file after confirmation', async () => {
    const sha = 'ab'.repeat(32);
    let files = [file('part', 'MODEL_STL', { printer_id: 'a' }), file('job', 'GCODE')];
    let fail = true;
    answer = (c) => {
      if (c.url.includes('/status')) return status('a');
      if (c.url.includes('/v1/artifacts?')) return { artifacts: files };
      if (fail) return 500;
      if (c.method === 'GET') return { artifact: file('part', 'MODEL_STL', { printer_id: 'a', content_type: 'model/stl', sha256: sha, version: 'v7', created_by: 'kim' }) };
      files = files.slice(1);
      return new Response(null, { status: 204 });
    };
    await open('/files');
    await choose('Details', card('part.bin'));
    expect(text(dialog())).toContain('Could not load file details.');
    fail = false;
    await press('Try again', dialog());
    expect(asked('/v1/artifacts/').map((c) => [c.method, c.url])).toEqual(Array(2).fill(['GET', `${BASE}/v1/artifacts/part`]));
    expect(fields(dialog())).toMatchObject({
      Type: 'STL model',
      Size: '2.5 MB',
      Printer: 'Printer a',
      'Content type': 'model/stl',
      Version: 'v7',
      'Uploaded by': 'kim',
      'SHA-256': sha,
    });
    await press('Close', dialog());
    expect(dialog()).toBeNull();

    calls = [];
    await choose('Delete', card('part.bin'));
    expect(text(dialog())).toContain('Delete this stored file? This cannot be undone.');
    await press('Cancel', dialog());
    expect(dialog()).toBeNull();
    expect(calls).toEqual([]);

    fail = true;
    await choose('Delete', card('part.bin'));
    await press('Delete file', dialog());
    expect(text(dialog())).toContain('Could not delete file.');
    expect(card('part.bin')).toBeTruthy();
    fail = false;
    calls = [];
    await press('Delete file', dialog());
    expect(calls.map((c) => [c.method, c.url.split('?')[0]])).toEqual([
      ['DELETE', `${BASE}/v1/artifacts/part`],
      ['GET', `${BASE}/v1/artifacts`],
    ]);
    expect(dialog()).toBeNull();
    expect(card('part.bin')).toBeUndefined();
    expect(card('job.bin')).toBeTruthy();
    expect(document.activeElement).toBe(el.querySelector('h2'));
  });

  it('says when there are none, or more cannot be read', async () => {
    answer = () => ({});
    await open('/files');
    expect(text()).toContain('No files stored');
    unmount(el);
    answer = (c) => (c.url.includes('page_token') ? 503 : { artifacts: [file('part', 'GCODE')], next_page_token: 't2' });
    await open('/files');
    await press('Load more');
    expect(text()).toContain('Could not load files.');
    expect(card('part.bin')).toBeTruthy();
    answer = () => ({ artifacts: [file('part', 'GCODE'), file('older', 'GCODE')] });
    await press('Try again');
    expect(el.querySelectorAll('void-card')).toHaveLength(2);
  });
});

describe('queue', () => {
  const job = (id: string, state: string, more = {}) => ({
    job_id: `pjob_${id}`,
    printer_id: 'a',
    queue_version: '7',
    position: 1,
    status: `JOB_STATUS_${state}`,
    printable_artifact_id: `art_${id}`,
    options: { bed_type: 'Textured PEI Plate', bed_leveling: true, timelapse: false },
    created_by: 'kim',
    created_at: '2026-12-30T09:00:00Z',
    updated_at: '2026-12-30T09:00:00Z',
    ...more,
  });
  /** Printers a and b, the first with these jobs. Of the files only `known` can be read. */
  const queued = (jobs: object[], known: Record<string, object> = {}) =>
    (answer = (c) => {
      const { pathname } = new URL(c.url, 'http://ui');
      const id = pathname.split('/').at(-1)!;
      if (c.url === SECRET) return new Response('solid part');
      if (pathname.endsWith('/download-link')) return { url: SECRET };
      if (pathname.endsWith('/v1/printers')) return { printers: [summary('a'), summary('b')] };
      if (pathname.endsWith('/printers/a/jobs')) return { jobs };
      if (pathname.endsWith('/printers/b/jobs')) return {};
      if (pathname.includes('/v1/jobs/')) return { job: jobs.find((j) => (j as { job_id: string }).job_id === id) };
      return known[id] ? { artifact: known[id] } : 404;
    });
  const row = (id: string) => el.querySelector(`[data-job="pjob_${id}"]`)!;
  const names = () => [...el.querySelectorAll('[data-name]')].map((n) => n.textContent);
  const facts = (within: Element) => Object.fromEntries([...within.querySelectorAll('[data-fact]')].map((f) => [...f.children].map((c) => c.textContent)));
  const header = () => el.querySelector('void-section-head void-actions')!;
  const enabled = (b: Element) => !(b as HTMLElement & { disabled: boolean }).disabled;
  const posts = () => calls.filter((c) => c.method !== 'GET').map((c) => [c.method, c.url.slice(BASE.length), c.body]);
  /** The queue as `queued`, where `act` answers what is sent. */
  const acting = (jobs: object[], act: (c: Call) => unknown, known: Record<string, object> = {}) => {
    queued(jobs, known);
    const read = answer;
    answer = (c) => {
      if (c.url.includes('/v1/artifacts?')) return { artifacts: Object.values(known) };
      return c.method === 'POST' && !c.url.includes('/download-link') ? act(c) : read(c);
    };
  };
  const SHA = 'ab'.repeat(32);
  const OPTIONS = 'cd'.repeat(32);
  const TOKEN = 'cft_secret';
  const challenge = (more = {}) => ({
    challenge: {
      confirmation_token: TOKEN,
      printer_id: 'a',
      job_id: 'pjob_1',
      queue_version: '9007199254740993',
      connection_generation: '5',
      printable_sha256: SHA,
      options_hash: OPTIONS,
      expires_at: '2026-12-30T09:02:05Z',
      ...more,
    },
  });
  const startable = job('1', 'QUEUED', { printable_sha256: SHA, options_hash: OPTIONS });

  it('shows the queue of a printer as what is up now, what is next and what is over', async () => {
    const first = job('1', 'PRINTING', { source_artifact_id: 'art_src' });
    const files = { art_1: file('art_1', 'GCODE', { filename: 'bracket.gcode' }), art_src: file('art_src', 'MODEL_STL', { filename: 'bracket.stl' }) };
    queued([first], files);
    const rest = answer;
    let fail = true;
    answer = (c) => {
      if (c.url.includes('/status')) return status('a', { progress: { job_name: 'x', percent: 42, current_layer: 84, total_layers: 200 } });
      if (c.url.includes('/printers/a/jobs')) {
        return c.url.includes('page_token=t2')
          ? { jobs: [job('3', 'COMPLETED', { position: 0 })] }
          : { jobs: [first, job('2', 'QUEUED', { position: 2 })], next_page_token: 't2' };
      }
      return c.url.includes('/v1/jobs/') && fail ? 500 : rest(c);
    };
    await open('/queue');
    expect(text()).not.toContain('Queue view only.');
    expect(el.querySelector('dl, void-description-list')).toBeNull();
    expect(picker().getAttribute('aria-label')).toBe('Printer');
    expect([...picker().querySelectorAll('option')].map((o) => [o.value, o.textContent, o.selected])).toEqual([
      ['a', 'Printer a', true],
      ['b', 'Printer b', false],
    ]);
    expect(asked('/v1/printers/a/jobs?page_size=50').map((c) => c.url)).toEqual([`${BASE}/v1/printers/a/jobs?page_size=50`]);
    const sections = () => [...el.querySelectorAll('section')].map((s) => [s.querySelector('h3')!.textContent, ...[...s.querySelectorAll('[data-job]')].map((j) => j.getAttribute('data-job'))]);
    expect(sections()).toEqual([
      ['Up now', 'pjob_1'],
      ['Up next', 'pjob_2'],
    ]);
    expect(stateWords(row('1'))).toEqual(['Printing']);
    expect(text(row('1'))).toContain('Layer 84 / 200');
    expect(row('1').querySelector('void-model-viewer')).toBeTruthy();

    await press('Load more');
    expect(sections().at(-1)).toEqual(['Recent', 'pjob_3']);
    expect(stateWords(row('3'))).toEqual(['Completed']);
    // The ID of a file that can't be read stands in for its name.
    expect(names()).toEqual(['bracket.gcode', 'art_2', 'art_3']);
    expect(buttons()).not.toContain('Load more');

    await choose('Details', row('1'));
    expect(text(dialog())).toContain('Could not load job details.');
    fail = false;
    await press('Try again', dialog());
    expect(asked('/v1/jobs/').map((c) => [c.method, c.url])).toEqual(Array(2).fill(['GET', `${BASE}/v1/jobs/pjob_1`]));
    expect(text(dialog())).toContain('pjob_1');
    expect(stateWords(dialog())).toEqual(['Printing']);
    expect(facts(dialog())).toMatchObject({
      Position: '1',
      'Printable file': 'bracket.gcode',
      'Source file': 'bracket.stl',
      'Build plate': 'Textured PEI Plate',
      'Bed leveling': 'Yes',
      Timelapse: 'Off',
      // Not set, which is not off.
      'Auto refill': '-',
      'Queued by': 'kim',
    });
    await press('Close', dialog());
    expect(dialog()).toBeNull();

    expect(menu(row('2')).map((i) => i.textContent)).not.toContain('Preview');
    await choose('Preview', row('1'));
    expect(dialog().querySelector('void-model-viewer')).toBeTruthy();
    expect(el.innerHTML).not.toContain('secret');
    await press('Close', dialog());

    calls = [];
    await change(picker(), { value: 'b' });
    expect(asked('/v1/printers/b/jobs').map((c) => c.url)).toEqual([`${BASE}/v1/printers/b/jobs?page_size=50`]);
    expect(asked('/v1/printers/a/jobs')).toEqual([]);
    expect(el.querySelector('[data-job]')).toBeNull();
    expect(text()).toContain('Queue is empty');
    await choose('Refresh', header());
    expect(asked('/v1/printers/b/jobs')).toHaveLength(2);
    expect(picker().querySelector('select')!.value).toBe('b');
  });

  it('follows the queue by itself, and never sends anything by itself', async () => {
    acting([startable], () => 500);
    await open('/queue');
    calls = [];
    queued([job('1', 'DISPATCHING')]);
    await vi.advanceTimersByTimeAsync(5_000);
    expect(stateWords(row('1'))).toEqual(['Starting']);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(posts()).toEqual([]);
  });

  it('shows every job state as a void-state, a dot and a word, and never as a badge', async () => {
    for (const [state, label, color] of [
      ['QUEUED', 'Queued', 'info'],
      ['AWAITING_CONFIRMATION', 'Waiting for bed check', 'warning'],
      ['DISPATCHING', 'Starting', 'info'],
      ['PRINTING', 'Printing', 'info'],
      ['PAUSED', 'Paused', 'warning'],
      ['DISPATCH_UNKNOWN', 'Needs check', 'warning'],
      ['COMPLETED', 'Completed', 'success'],
      ['FAILED', 'Failed', 'error'],
      ['CANCELLED', 'Cancelled', 'caution'],
    ]) {
      queued([job('1', state!)]);
      await open('/queue');
      await choose('Details', row('1'));
      for (const place of [row('1'), dialog()]) {
        expect([...place.querySelectorAll('void-state')].map((s) => [s.textContent, s.getAttribute('color')])).toEqual([[label, color]]);
      }
      expect(el.querySelector('void-badge')).toBeNull();
      unmount(el);
    }
  });

  it('shows the state of every job, and offers only what the state allows', async () => {
    const awaiting = 'Waiting for a person to confirm the print bed is clear.';
    const fence = 'Printer state could not be confirmed after dispatch. Check the printer before taking action.';
    const pause = { pause: { pause_generation: '1', connection_generation: '1' } };
    const states = [
      ['QUEUED', 'Queued', 'info', ['Confirm & start', 'Cancel job'], {}],
      ['AWAITING_CONFIRMATION', 'Waiting for bed check', 'warning', ['Confirm & start', 'Cancel job'], {}],
      ['DISPATCHING', 'Starting', 'info', [], {}],
      ['PRINTING', 'Printing', 'info', ['Pause', 'Cancel job'], {}],
      ['PAUSED', 'Paused', 'warning', ['Resume', 'Cancel job'], pause],
      // Without a pause to name there is nothing to resume.
      ['PAUSED', 'Paused', 'warning', ['Cancel job'], {}],
      ['DISPATCH_UNKNOWN', 'Needs check', 'warning', ['Reconcile'], {}],
      ['NEW', 'Unknown', 'caution', [], {}],
    ] as const;
    for (const [state, label, color, actions, more] of states) {
      queued([job('1', state, more)]);
      await open('/queue');
      expect(stateWords(row('1'))).toEqual([label]);
      expect(row('1').querySelector('void-state')!.getAttribute('color')).toBe(color);
      const notices = [...row('1').querySelectorAll('void-alert')].map((a) => a.textContent);
      expect(notices).toEqual(state === 'AWAITING_CONFIRMATION' ? [awaiting] : state === 'DISPATCH_UNKNOWN' ? [fence] : []);
      const offered = [...row('1').querySelectorAll('void-actions > void-button')].filter(enabled).map((b) => b.textContent);
      expect(offered).toEqual(actions);
      unmount(el);
    }
    queued([job('1', 'COMPLETED', { position: 0 }), job('2', 'FAILED', { position: 0 }), job('3', 'CANCELLED', { position: 0 })]);
    await open('/queue');
    expect(['1', '2', '3'].map((id) => stateWords(row(id)))).toEqual([['Completed'], ['Failed'], ['Cancelled']]);
    for (const id of ['1', '2', '3']) expect(menu(row(id)).map((i) => i.textContent)).toEqual(['Details']);
    expect(posts()).toEqual([]);
  });

  it('requires explicit bed-clear confirmation challenge before starting a print', async () => {
    let refuse: number | undefined;
    const files = { art_1: file('art_1', 'GCODE', { filename: 'bracket.gcode' }) };
    acting([startable], (c) => (c.url.endsWith('/confirmation-challenge') ? challenge() : (refuse ?? { job: job('1', 'DISPATCHING') })), files);
    await open('/queue');
    calls = [];
    const box = () => dialog().querySelector('void-checkbox') as HTMLElement & { checked: boolean };
    const start = () => button('Start print', dialog());
    await press('Confirm & start');
    expect(posts()).toEqual([['POST', '/v1/jobs/pjob_1/confirmation-challenge', {}]]);
    expect(text(dialog())).toContain('bracket.gcode');
    expect(facts(dialog())).toEqual({ Printer: 'Printer a', 'Build plate': 'Textured PEI Plate' });
    expect(text(dialog())).toContain('Check the printer before starting. Starting a print on an occupied bed can damage the printer.');
    expect(box().textContent).toBe('I checked the printer and the print bed is clear.');

    // Nothing starts before the box is checked, however long it takes, nor after it is cleared.
    expect(box().checked).toBe(false);
    expect(enabled(start())).toBe(false);
    await press('Start print', dialog());
    await change(box(), { checked: true, value: 'on' });
    expect(enabled(start())).toBe(true);
    await change(box(), { checked: false, value: 'on' });
    expect(enabled(start())).toBe(false);
    await press('Start print', dialog());
    await vi.advanceTimersByTimeAsync(30_000);
    expect(posts()).toHaveLength(1);

    // After a refusal the person has to look again, with a new challenge.
    refuse = 409;
    await change(box(), { checked: true, value: 'on' });
    await press('Start print', dialog());
    expect(text(dialog())).toContain('Could not start print.');
    expect(enabled(start())).toBe(false);
    await press('Try again', dialog());
    expect(box().checked).toBe(false);
    expect(enabled(start())).toBe(false);

    refuse = undefined;
    calls = [];
    await change(box(), { checked: true, value: 'on' });
    button('Start print', dialog()).dispatchEvent(new CustomEvent('void-click'));
    await press('Start print', dialog());
    // Once, with exactly what the challenge is bound to.
    expect(posts()).toEqual([
      [
        'POST',
        '/v1/jobs/pjob_1/confirm-start',
        {
          confirmation_token: TOKEN,
          bed_clear_confirmed: true,
          expected_queue_version: '9007199254740993',
          expected_connection_generation: '5',
          expected_printable_sha256: SHA,
          expected_options_hash: OPTIONS,
        },
      ],
    ]);
    expect(dialog()).toBeNull();
    expect(el.innerHTML).not.toContain('secret');

    // Every dialog starts without the word of the person.
    await press('Confirm & start');
    expect(box().checked).toBe(false);
  });

  it('starts nothing for a challenge that is about something else, or that is refused', async () => {
    let given: unknown = challenge({ printable_sha256: 'ef'.repeat(32) });
    acting([startable], () => given);
    await open('/queue');
    for (const [reply, says] of [
      [given, 'Could not start print.'],
      [challenge({ options_hash: 'ef'.repeat(32) }), 'Could not start print.'],
      [409, 'Could not start print.'],
      [403, 'Only a signed-in person can confirm and start a print.'],
    ] as const) {
      given = reply;
      await press('Confirm & start');
      expect(text(dialog())).toContain(says);
      expect(dialog().querySelector('void-checkbox')).toBeNull();
      expect(enabled(button('Start print', dialog()))).toBe(false);
      await press('Cancel', dialog());
    }
    expect(calls.some((c) => c.url.includes('confirm-start'))).toBe(false);
  });

  describe('a start that the printer does not take', () => {
    const SAYS = 'The printer did not start the print. Check that Developer Mode is on.';
    const notReady = () => new Response(JSON.stringify({ status: 409, code: 'printer_not_ready' }), { status: 409 });
    const control = (driver: string, availability: string) => ({ driver: `PRINTER_DRIVER_${driver}`, control_availability: `PRINTER_CONTROL_AVAILABILITY_${availability}`, state: 'PRINTER_STATE_IDLE' });
    /** The queue as `acting`, with what printer a says of itself. */
    const printing = (jobs: object[], act: (c: Call) => unknown, now: () => object) => {
      acting(jobs, act);
      const rest = answer;
      answer = (c) => (c.url.endsWith('/printers/a/status') ? status('a', now()) : rest(c));
    };
    const confirm = async () => {
      await press('Confirm & start');
      await change(dialog().querySelector('void-checkbox')!, { checked: true, value: 'on' });
      await press('Start print', dialog());
    };

    it.each([
      ['BAMBU_LAN', 'DEVELOPER_MODE_OFF', SAYS],
      ['BAMBU_LAN', 'UNAVAILABLE', SAYS],
      ['BAMBU_LAN', 'AVAILABLE', 'Could not start print.'],
      ['BAMBU_LAN', 'WATCH_ONLY', 'Could not start print.'],
      ['ELEGOO_CC2', 'UNAVAILABLE', 'Could not start print.'],
    ])('%s, %s: says so in the dialog, before and after the confirmation', async (driver, availability, says) => {
      let challenged = false;
      printing([startable], (c) => (challenged && c.url.endsWith('/confirmation-challenge') ? challenge() : notReady()), () => control(driver, availability));
      await open('/queue');
      await press('Confirm & start');
      expect(text(dialog())).toContain(says);
      await press('Cancel', dialog());
      challenged = true;
      await confirm();
      expect(text(dialog())).toContain(says);
      expect(text(dialog()).includes(SAYS)).toBe(says === SAYS);
    });

    it('says so for the code itself, and nothing of it when the status cannot be read', async () => {
      let reply = () => new Response(JSON.stringify({ status: 409, code: 'developer_mode_off' }), { status: 409 });
      acting([startable], () => reply());
      await open('/queue');
      await press('Confirm & start');
      expect(text(dialog())).toContain(SAYS);
      await press('Cancel', dialog());
      reply = notReady;
      await press('Confirm & start');
      expect(text(dialog())).toContain('Could not start print.');
    });

    it.each([['FAILED', 0], ['QUEUED', 1]])('says so when the printer refuses it later, and the job is %s', async (ended, position) => {
      const jobs = [startable];
      let availability = 'AVAILABLE';
      const act = (c: Call) => (c.url.endsWith('/confirmation-challenge') ? challenge() : { job: job('1', 'DISPATCHING', { queue_version: '8' }) });
      printing(jobs, act, () => control('BAMBU_LAN', availability));
      await open('/queue');
      await confirm();
      // The list is still the one from before the start.
      expect(dialog()).toBeNull();
      availability = 'DEVELOPER_MODE_OFF';
      await vi.advanceTimersByTimeAsync(6_000);
      expect(text()).not.toContain(SAYS);
      jobs[0] = job('1', ended, { queue_version: '9', position });
      await vi.advanceTimersByTimeAsync(6_000);
      expect(text(row('1'))).toContain(SAYS);
      // It is on now.
      availability = 'AVAILABLE';
      await vi.advanceTimersByTimeAsync(6_000);
      expect(text()).not.toContain(SAYS);
    });

    it('does not say so of a print that did start, or that was not started here', async () => {
      const jobs = [startable, job('2', 'FAILED', { position: 0, queue_version: '9' })];
      const act = (c: Call) => (c.url.endsWith('/confirmation-challenge') ? challenge() : { job: job('1', 'DISPATCHING', { queue_version: '8' }) });
      printing(jobs, act, () => control('BAMBU_LAN', 'DEVELOPER_MODE_OFF'));
      await open('/queue');
      await confirm();
      for (const [state, version] of [['PRINTING', '9'], ['FAILED', '10']] as const) {
        jobs[0] = job('1', state, { queue_version: version, position: state === 'FAILED' ? 0 : 1 });
        await vi.advanceTimersByTimeAsync(6_000);
      }
      expect(text(row('1'))).toContain('Failed');
      expect(text()).not.toContain(SAYS);
    });
  });

  it('supports enqueue, reorder, pause, resume, cancel, reconcile, and emergency stop via typed API', async () => {
    const files = {
      g1: file('g1', 'GCODE'),
      g2: file('g2', 'GCODE', { printer_id: 'a' }),
      other: file('other', 'GCODE', { printer_id: 'b' }),
      m1: file('m1', 'MODEL_3MF'),
      photo: file('photo', 'SNAPSHOT'),
    };
    let reply: unknown = 403;
    const ok = (state: string) => (reply = { job: job('1', state) });
    const act = () => reply;
    const waiting = [job('1', 'AWAITING_CONFIRMATION'), job('2', 'QUEUED', { position: 2 }), job('3', 'QUEUED', { position: 3 })];

    // Add to queue
    acting(waiting, act, files);
    await open('/queue');
    calls = [];
    await press('Add to queue', header());
    const [printable, source] = dialog().querySelectorAll('void-select');
    const values = (s: Element) => [...s.querySelectorAll('option')].map((o) => o.value);
    expect(values(printable!)).toEqual(['g1', 'g2']);
    expect(values(source!)).toEqual(['', 'm1']);
    await press('Add to queue', dialog());
    expect(text(dialog())).toContain('Could not add print job.');
    expect(posts()).toEqual([['POST', '/v1/printers/a/jobs', { printable_artifact_id: 'g1', options: { bed_type: 'Textured PEI Plate' } }]]);
    await change(printable!, { value: 'g2' });
    await change(source!, { value: 'm1' });
    dialog().querySelector('void-input')!.dispatchEvent(new CustomEvent('void-input', { bubbles: true, detail: { value: 'Smooth Plate' } }));
    for (const s of dialog().querySelectorAll('void-switch')) await change(s, { checked: true, value: 'on' });
    calls = [];
    ok('QUEUED');
    await press('Add to queue', dialog());
    expect(posts()).toEqual([
      ['POST', '/v1/printers/a/jobs', { printable_artifact_id: 'g2', source_artifact_id: 'm1', options: { bed_type: 'Smooth Plate', bed_leveling: true, timelapse: true } }],
    ]);
    expect(dialog()).toBeNull();

    // Reorder queue
    await choose('Reorder queue', header());
    const order = () => [...dialog().querySelectorAll('li')].map((li) => li.children[1]!.textContent);
    const move = (label: string) => {
      dialog().querySelector(`[aria-label="${label}"]`)!.dispatchEvent(new CustomEvent('void-click'));
      return settle();
    };
    await move('Move down art_1');
    await move('Move up art_3');
    // At the end there is nowhere to go.
    await move('Move up art_2');
    expect(order()).toEqual(['art_2', 'art_3', 'art_1']);
    calls = [];
    reply = 409;
    await press('Save order', dialog());
    expect(text(dialog())).toContain('Could not save queue order.');
    expect(posts()).toEqual([['POST', '/v1/printers/a/queue/reorder', { expected_queue_version: '7', job_ids: ['pjob_2', 'pjob_3', 'pjob_1'] }]]);
    // The order starts over from the queue as it is now.
    await press('Try again', dialog());
    expect(order()).toEqual(['art_1', 'art_2', 'art_3']);
    await move('Move down art_1');
    reply = { jobs: [] };
    await press('Save order', dialog());
    expect(dialog()).toBeNull();

    // Cancel job, of one that waits
    calls = [];
    reply = 403;
    await choose('Cancel job', row('2'));
    expect(text(dialog())).toContain('Cancel this print job?');
    expect(posts()).toEqual([]);
    await press('Cancel job', dialog());
    expect(text(dialog())).toContain('Could not update print job.');
    ok('CANCELLED');
    await press('Cancel job', dialog());
    expect(posts()).toEqual(Array(2).fill(['POST', '/v1/jobs/pjob_2/cancel', {}]));
    expect(dialog()).toBeNull();
    unmount(el);

    // Pause and resume
    for (const [state, name, body] of [
      ['PRINTING', 'Pause', {}],
      ['PAUSED', 'Resume', { expected_pause_generation: '3', expected_connection_generation: '18446744073709551615' }],
    ] as const) {
      acting([job('1', state, state === 'PAUSED' ? { pause: { pause_generation: '3', connection_generation: '18446744073709551615' } } : {})], act);
      await open('/queue');
      calls = [];
      reply = 403;
      await press(name);
      expect(text(row('1'))).toContain('Could not update print job.');
      ok(state);
      await press(name);
      expect(text(row('1'))).not.toContain('Could not update print job.');
      expect(posts()).toEqual(Array(2).fill(['POST', `/v1/jobs/pjob_1/${name.toLowerCase()}`, body]));
      unmount(el);
    }

    // Reconcile
    acting([job('1', 'DISPATCH_UNKNOWN', { dispatch_fence_reason: 'reply_lost' })], act);
    await open('/queue');
    for (const [value, outcome, note] of [
      ['running', 'RUNNING_ON_PRINTER', ''],
      ['not-running', 'NOT_RUNNING_CLEAR_FENCE', 'bed was cold'],
    ] as const) {
      calls = [];
      reply = 403;
      await press('Reconcile');
      expect(text(dialog())).toContain('Could not confirm whether this print started. Check the printer and choose what you see.');
      // Neither answer is given for the person.
      expect(enabled(button('Save', dialog()))).toBe(false);
      await press('Save', dialog());
      expect(posts()).toEqual([]);
      await change(dialog().querySelector('void-radio-group')!, { value });
      dialog().querySelector('void-textarea')!.dispatchEvent(new CustomEvent('void-input', { detail: { value: note } }));
      await press('Save', dialog());
      expect(text(dialog())).toContain('Could not save printer state.');
      reply = { job: job('1', 'FAILED') };
      await press('Save', dialog());
      expect(posts()).toEqual(
        Array(2).fill(['POST', '/v1/jobs/pjob_1/reconcile-dispatch', { printer_id: 'a', outcome: `DISPATCH_RECONCILIATION_OUTCOME_${outcome}`, ...(note ? { note } : {}) }]),
      );
      expect(dialog()).toBeNull();
    }

    // Emergency stop
    calls = [];
    reply = 503;
    await press('Emergency stop');
    expect(text(dialog())).toContain('Stop this printer immediately? Any print in progress will be halted.');
    expect(posts()).toEqual([]);
    await press('Stop printer now', dialog());
    expect(text(dialog())).toContain('Could not send emergency stop.');
    reply = new Response(null, { status: 204 });
    await press('Stop printer now', dialog());
    expect(posts()).toEqual(Array(2).fill(['POST', '/v1/printers/a/emergency-stop', {}]));
    expect(dialog()).toBeNull();
  });

  it('can stop a printer that has nothing in its queue, or whose queue cannot be read', async () => {
    queued([]);
    await open('/queue');
    expect(enabled(button('Emergency stop'))).toBe(true);
    const read = answer;
    answer = (c) => (c.url.includes('/jobs') ? 503 : read(c));
    await choose('Refresh', header());
    expect(text()).toContain('Could not load print queue.');
    expect(enabled(button('Emergency stop'))).toBe(true);
  });

  it('orders every job that waits, also those on later pages', async () => {
    queued([]);
    const read = answer;
    answer = (c) => {
      const q = new URL(c.url, 'http://ui').searchParams;
      if (c.method === 'POST') return { jobs: [] };
      if (!c.url.includes('/printers/a/jobs')) return read(c);
      if (q.get('page_token') === 't2') return { jobs: [job('3', 'QUEUED', { position: 3 }), job('4', 'COMPLETED', { position: 0 })], next_page_token: 't3' };
      return { jobs: [job('1', 'PRINTING'), job('2', 'QUEUED', { position: 2 }), job('5', 'QUEUED', { position: 2 })], next_page_token: 't2' };
    };
    await open('/queue');
    calls = [];
    await choose('Reorder queue', header());
    await press('Save order', dialog());
    // Neither the one that prints nor what ended has a place to choose.
    expect(posts()).toEqual([['POST', '/v1/printers/a/queue/reorder', { expected_queue_version: '7', job_ids: ['pjob_2', 'pjob_5', 'pjob_3'] }]]);
    expect(calls.some((c) => c.url.includes('t3'))).toBe(false);
  });

  it('says that a print needs a G-code file', async () => {
    acting([], () => 500, { m1: file('m1', 'MODEL_STL') });
    await open('/queue');
    await press('Add to queue', header());
    expect(text(dialog())).toContain('Upload a G-code file in Files before adding a print job.');
    await press('Add to queue', dialog());
    expect(posts()).toEqual([]);
  });

  it('keeps all queue toolbars and job rows within 4 controls using overflow menus', async () => {
    const files = { art_src: file('art_src', 'MODEL_STL'), g1: file('g1', 'GCODE') };
    const src = { source_artifact_id: 'art_src' };
    const pause = { pause: { pause_generation: '1', connection_generation: '1' } };
    const check = () => {
      expect(lines().length).toBeGreaterThan(1);
      for (const line of lines()) expect(line.length).toBeLessThanOrEqual(4);
      // A row has a single button, that of its menu.
      for (const li of el.querySelectorAll('li[data-job]')) expect([...li.querySelectorAll('void-button')].map((b) => b.textContent)).toEqual(['⋯']);
    };
    for (const state of ['QUEUED', 'AWAITING_CONFIRMATION', 'DISPATCHING', 'PRINTING', 'PAUSED', 'DISPATCH_UNKNOWN']) {
      acting([job('1', state, { ...src, ...pause }), job('2', 'QUEUED', { position: 2, ...src }), job('3', 'QUEUED', { position: 3 }), job('4', 'FAILED', { position: 0, ...src })], () => challenge(), files);
      await open('/queue');
      check();
      expect(lines()[0]).toEqual(['Printers', 'Queue', 'Files', 'Storage']);
      expect([...header().children].map((c) => c.localName)).toEqual(['void-select', 'void-button', 'void-button', 'void-dropdown-menu']);
      expect(menu(header()).map((i) => i.textContent)).toEqual(['Refresh', 'Reorder queue']);
      expect(menu(row('1')).map((i) => i.textContent)).toEqual(['Preview', 'Details']);
      expect(menu(row('2')).map((i) => i.textContent)).toEqual(['Preview', 'Details', 'Cancel job']);
      expect(menu(row('4')).map((i) => i.textContent)).toEqual(['Preview', 'Details']);
      const dialogs: [string, () => Promise<unknown>][] = [
        ['Cancel', () => press('Add to queue', header())],
        ['Cancel', () => press('Emergency stop', header())],
        ['Cancel', () => choose('Reorder queue', header())],
        ['Close', () => choose('Cancel job', row('2'))],
        ['Close', () => choose('Details', row('2'))],
        ['Close', () => choose('Preview', row('2'))],
      ];
      if (state === 'QUEUED') dialogs.push(['Cancel', () => press('Confirm & start')]);
      if (state === 'DISPATCH_UNKNOWN') dialogs.push(['Cancel', () => press('Reconcile')]);
      for (const [end, show] of dialogs) {
        await show();
        expect(dialog().querySelector('void-dialog-actions')!.children.length).toBeLessThanOrEqual(2);
        check();
        await press(end, dialog());
        expect(dialog()).toBeNull();
      }
      unmount(el);
    }
  });

  it('says when there are no printers, or the queue cannot be read', async () => {
    answer = () => 503;
    await open('/queue');
    expect(text()).toContain('Could not load print queue.');
    answer = () => ({});
    await press('Try again');
    expect(text()).toContain('No printers found');
    expect(text()).toContain('Connect a 3D printer to view its print queue.');
    expect(picker()).toBeNull();
    expect(asked('/v1/printers/')).toEqual([]);
  });
});

describe('storage', () => {
  it('displays storage usage totals and hides reclaimable bytes when omitted by the server', async () => {
    const totals = { live_bytes: '9000000', estimated_reclaimable_bytes: '4000000', pending_gc_bytes: '0' };
    answer = (c) => {
      const q = new URL(c.url, 'http://ui').searchParams;
      if (q.get('bucket_kind') === 'unassigned') return usage({ fort_totals: totals, buckets: [bucket('unassigned', 'unassigned', { name: '' })] });
      if (q.get('page_token') === 't2') return usage({ fort_totals: totals, buckets: [bucket('shelf', 's1', { name: '' })] });
      return usage({ fort_totals: totals, buckets: [bucket('printer', 'a', { estimated_reclaimable_bytes: '0' }), bucket('printer', 'b')], next_page_token: 't2' });
    };
    await open('/storage');
    const head = () => fields(el.querySelector('void-description-list')!);
    expect(head()).toMatchObject({ 'Visible storage': '5 MB', 'Total stored': '9 MB', 'Estimated reclaimable': '4 MB', 'Pending cleanup': '0 byte' });
    expect(head()['As of']).toContain('2026');
    expect(text()).not.toContain(copy.storage.totalsWithheld);
    // 0 is a count, and one that was left out is not 0.
    expect(fields(card('Bucket a'))).toEqual({ Category: 'Printer', Used: '2.5 MB', 'Estimated reclaimable': '0 byte' });
    expect(fields(card('Bucket b'))).toEqual({ Category: 'Printer', Used: '2.5 MB' });

    await press('Load more');
    expect(fields(card('s1'))).toEqual({ Category: 'shelf', Used: '2.5 MB' });
    expect(el.querySelectorAll('void-card')).toHaveLength(3);

    const filter = el.querySelector('void-select')!;
    expect(filter.getAttribute('aria-label')).toBe('Filter');
    expect([...filter.querySelectorAll('option')].map((o) => [o.value, o.textContent])).toEqual([
      ['', 'All'],
      ['printer', 'Printers'],
      ['unassigned', 'Unassigned'],
    ]);
    calls = [];
    await change(filter, { value: 'unassigned' });
    // From the first page: the token belongs to the other filter.
    expect(calls.map((c) => c.url)).toEqual([`${BASE}/v1/storage/usage?page_size=50&bucket_kind=unassigned`]);
    expect(el.querySelectorAll('void-card')).toHaveLength(1);
    expect(fields(card('Unassigned'))).toEqual({ Category: 'Unassigned', Used: '2.5 MB' });

    answer = () => usage({ fort_totals_withheld: true, buckets: [bucket('printer', 'b')] });
    await press('Refresh');
    expect(text()).toContain('Fort-wide storage totals are not shown for your account.');
    expect(Object.keys(head())).toEqual(['Visible storage', 'As of']);
    expect(text()).not.toContain('Estimated reclaimable');
  });

  it('says when nothing is stored, or it cannot be read', async () => {
    answer = () => 503;
    await open('/storage');
    expect(text()).toContain('Could not load storage usage.');
    answer = () => usage({ visible_live_bytes: '0' });
    await press('Try again');
    expect(text()).toContain('No storage used');
    expect(text()).toContain('Stored files and printer storage buckets will appear here.');
  });
});

it('has no control of a printer in any state, and changes nothing', async () => {
  for (const state of ['IDLE', 'PREPARING', 'PRINTING', 'PAUSED', 'COMPLETED', 'STOPPED', 'ERROR', 'OFFLINE']) {
    one({ state: `PRINTER_STATE_${state}` });
    for (const route of ['', '/printers/a']) {
      await open(route);
      // The one of the phone's menu has no word.
      expect(buttons()).toEqual(['']);
      expect(el.querySelector('select, form, void-switch, void-slider, void-select')).toBeNull();
      unmount(el);
    }
    unmount(el);
  }
  stored(file('part', 'MODEL_STL'), file('job', 'GCODE'));
  await open('/files');
  expect(buttons()).toEqual(['', 'Download', 'Preview', 'Refresh', 'Upload file', '⋯']);
  expect([...new Set(menu(el).map((i) => i.textContent))]).toEqual(['Details', 'Delete']);
  unmount(el);
  answer = () => usage({ buckets: [bucket('printer', 'a')] });
  await open('/storage');
  expect(buttons()).toEqual(['', 'Refresh']);
  expect(calls.filter((c) => c.method !== 'GET')).toEqual([]);
});

it('goes between its views by address', async () => {
  answer = () => ({});
  await open();
  const tabs = () => [...el.querySelectorAll('nav a')].map((a) => [a.querySelector('[data-section]')!.textContent, a.getAttribute('href'), a.getAttribute('aria-current')]);
  expect(tabs()).toEqual([
    ['Printers', '/forts/home/replicator', 'page'],
    ['Queue', '/forts/home/replicator/queue', null],
    ['Files', '/forts/home/replicator/files', null],
    ['Storage', '/forts/home/replicator/storage', null],
  ]);
  (el.querySelectorAll('nav a')[2] as HTMLElement).click();
  await settle();
  expect(window.location.pathname).toBe('/forts/home/replicator/files');
  expect(text()).toContain('No files stored');
  window.dispatchEvent(new CustomEvent('workfort:deep-link', { detail: { serviceRoute: '/replicator', path: '/forts/home/replicator' } }));
  await settle();
  expect(text()).toContain('No printers found');
});
