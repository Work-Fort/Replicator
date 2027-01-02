// The list of printers, the page of one, and its access code. The Void
// components aren't loaded here: their events are sent by hand.
import { PrinterDriver, PrinterState } from '@workfort/proto';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { lastDays } from '../src/chart';
import type { FleetPrinter } from '../src/client';
import { efficiency, exactTime, hours, since, weight } from '../src/format';
import { mount, unmount } from '../src/index';
import { huesOf, spoolView } from '../src/printer';
import { inOrder, matching } from '../src/printers';

vi.mock('@voidable/model-viewer', () => ({}));

const BASE = '/forts/home/api/replicator';
const CODE = 'made-up-code';
const SINCE = '2026-12-03T12:00:00Z';
const H = 3600;

interface Call {
  method: string;
  path: string;
  body: unknown;
}
let el: HTMLElement;
let calls: Call[];
let logged: unknown[][];
/** What the service knows of printer prt_a, and how it answers what is sent. */
let status: Record<string, unknown>;
let stats: Record<string, unknown> | number;
let post: (call: Call) => unknown;

const settle = () => vi.advanceTimersByTimeAsync(50);
const text = (within: Element | null = el) => within!.textContent!.replace(/\s+/g, ' ').trim();
const buttons = (within: Element | null = el) => [...within!.querySelectorAll('void-button')].map((b) => text(b));
const press = (name: string, within: Element | null = el) => {
  const found = [...within!.querySelectorAll('void-button')].find((b) => text(b) === name);
  if (!found) throw new Error(`no button ${name} in ${text(within)}`);
  found.dispatchEvent(new CustomEvent('void-click', { bubbles: true }));
  return settle();
};
const dialog = () => el.querySelector('void-dialog');
const type = (value: string) => {
  dialog()!.querySelector('void-input')!.dispatchEvent(new CustomEvent('void-input', { bubbles: true, detail: { value } }));
  return settle();
};
const sent = () => calls.filter((c) => c.method !== 'GET');
const card = (label: string) => el.querySelector(`[data-card="${label}"]`)!;
const notice = () => el.querySelector('.rp-notice');
const codeRow = () => el.querySelector('[data-access-code]');
const problem = (status: number, code: string) => new Response(JSON.stringify({ status, code, detail: CODE }), { status });

const FULL = {
  print_time_total_s: String(420 * H + 3000),
  print_time_30d_s: String(140 * H + 59),
  prints_total: '41',
  prints_counted_since: SINCE,
  filament_total_g: 1204,
  filament_counted_since: SINCE,
  daily_print_time: [{ date: '2026-12-29', duration_s: '4980' }],
  filament_efficiency: { part_g: 924, supports_g: 132, failed_g: 84, purge_g: 60, counted_since: SINCE },
  top_users: { entries: [{ display_name: 'Alex', duration_s: String(71 * H), print_count: '20' }], counted_since: SINCE },
  maintenance: [
    { task_id: 'nozzle', label: 'Clean the nozzle', due_now: true },
    { task_id: 'rods', label: 'Grease the rods', due_now: false, due_in_hours: '80' },
  ],
  can_configure: true,
  credentials_updated_at: '2026-12-28T12:00:00Z',
};

async function open(route = '/printers/prt_a') {
  mount(el, { fort: 'home', apiBase: `${BASE}/`, connected: true, route: `/forts/home/replicator${route}` });
  await settle();
}

beforeEach(() => {
  vi.useFakeTimers({ now: new Date('2026-12-30T09:00:05Z') });
  el = document.createElement('main');
  document.body.append(el);
  calls = [];
  logged = [];
  status = {};
  stats = FULL;
  post = () => ({});
  for (const level of ['log', 'info', 'warn', 'error', 'debug'] as const) vi.spyOn(console, level).mockImplementation((...args) => void logged.push(args));
  vi.stubGlobal('fetch', async (url: string, init: RequestInit = {}) => {
    const call = { method: init.method ?? 'GET', path: url.slice(BASE.length), body: typeof init.body === 'string' ? JSON.parse(init.body) : undefined };
    calls.push(call);
    const printer = { printer_id: 'prt_a', display_name: 'Workshop', driver: 'PRINTER_DRIVER_ELEGOO_CC2' };
    const read = () => {
      if (call.path.includes('/stats')) return stats;
      if (call.path.includes('/jobs')) return {};
      if (call.path.endsWith('/status')) return { status: { ...printer, link: { phase: 'LINK_PHASE_UP' }, freshness: 'OBSERVATION_FRESHNESS_FRESH', state: 'PRINTER_STATE_IDLE', management_mode: 'PRINTER_MANAGEMENT_MODE_DIRECT', ...status } };
      return { printers: [printer] };
    };
    const a = call.method === 'GET' ? read() : await post(call);
    return a instanceof Response ? a : typeof a === 'number' ? new Response('{}', { status: a }) : new Response(JSON.stringify(a));
  });
});
afterEach(() => {
  // Whatever is shown, these are never said; and the code goes to the service and nowhere else.
  expect(el.textContent).not.toMatch(/—|counted/i);
  expect(JSON.stringify(logged) + el.innerHTML + window.location.href).not.toContain(CODE);
  unmount(el);
  el.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe('words', () => {
  it('writes times and weights', () => {
    expect([0n, 59n, 1080n, 7500n, 514_800n, 1_515_000n].map(exactTime)).toEqual(['0 min', '59 s', '18 min', '2 h 05 min', '143 h', '420 h 50 min']);
    expect([0n, 1500n, 3600n, 1_515_000n].map(hours)).toEqual(['0 h', '25 min', '1 h', '420 h']);
    expect([0, 84.4, 999, 999.6, 1000, 1240, 14_600].map(weight)).toEqual(['0 g', '84 g', '999 g', '1.0 kg', '1.0 kg', '1.2 kg', '14.6 kg']);
    expect(since(undefined)).toBe('');
  });

  it('takes color changes for lost in the filament efficiency', () => {
    expect(efficiency({ partG: 924, supportsG: 132, failedG: 84, purgeG: 60 })).toBe(77);
    expect(efficiency({ partG: 924, supportsG: 132, failedG: 84, purgeG: 0 })).toBe(81);
    expect(efficiency({ partG: 0, supportsG: 0, failedG: 10, purgeG: 0 })).toBe(0);
    expect(efficiency({ partG: 0, supportsG: 0, failedG: 0, purgeG: 0 })).toBeUndefined();
    expect(efficiency(undefined)).toBeUndefined();
  });

  it('says what is left on a spool', () => {
    const spool = { name: 'White', material: 'PLA', brand: 'Elegoo', capacityG: 1000, usedG: 120, finished: false };
    expect(spoolView(spool)).toEqual({ name: 'White', of: 'Elegoo PLA', bar: 88, amount: 'About 880 g left', low: false });
    expect([899, 900, 1200].map((usedG) => spoolView({ ...spool, usedG })).map((v) => [v.amount, v.low])).toEqual([
      ['About 101 g left', false],
      ['About 100 g left', true],
      ['About 0 g left', true],
    ]);
    expect(spoolView({ ...spool, finished: true })).toMatchObject({ bar: 0, amount: 'Used up', low: true });
    expect(spoolView({ ...spool, name: '' })).toMatchObject({ name: 'PLA', of: 'Elegoo' });
    expect(spoolView({ ...spool, name: '', material: '', brand: '' })).toEqual({ name: 'Unknown filament', of: '', bar: undefined, amount: '', low: false });
    expect(spoolView({ ...spool, capacityG: 0 })).toMatchObject({ name: 'White', bar: undefined, amount: '', low: false });
  });

  it('gives people a colour each, the same one again for the same list', () => {
    const names = ['Alex', 'Robin', 'Sam', 'Kim', 'Alex'];
    expect(new Set(huesOf(names)).size).toBe(5);
    expect(huesOf(names)).toEqual(huesOf(names));
  });
});

describe('the list', () => {
  const printer = (displayName: string, state: PrinterState, driver = PrinterDriver.ELEGOO_CC2) =>
    ({ summary: { printerId: displayName, displayName, driver }, status: { state } }) as unknown as FleetPrinter;
  const names = (all: FleetPrinter[]) => all.map((p) => p.summary.displayName);
  const all = [
    printer('off', PrinterState.OFFLINE),
    printer('Lab 10', PrinterState.IDLE, PrinterDriver.BAMBU_LAN),
    printer('paused', PrinterState.PAUSED),
    printer('Lab 9', PrinterState.COMPLETED),
    printer('z prints', PrinterState.PRINTING),
    printer('a prints', PrinterState.PRINTING, PrinterDriver.BAMBU_LAN),
  ];

  it('has those that print or are paused first, then those that are ready, then those that are offline', () => {
    expect(names(inOrder(all))).toEqual(['a prints', 'z prints', 'paused', 'Lab 9', 'Lab 10', 'off']);
    expect(names(all)[0]).toBe('off');
  });

  it('searches the name and the model', () => {
    expect(names(matching(all, ' LAB '))).toEqual(['Lab 10', 'Lab 9', 'a prints']);
    expect(names(matching(all, 'bambu'))).toEqual(['Lab 10', 'a prints']);
    expect(names(matching(all, 'centauri lab'))).toEqual(['Lab 9']);
    expect(names(matching(all, 'nothing'))).toEqual([]);
    expect(matching(all, '')).toHaveLength(6);
  });

  it('opens a printer by its row, and goes back', async () => {
    status = { state: 'PRINTER_STATE_PRINTING', progress: { job_name: 'hinge', percent: 42, remaining_seconds: '4980' } };
    await open('');
    const row = el.querySelector<HTMLElement>('.rp-list a')!;
    expect(row.getAttribute('href')).toBe('/forts/home/replicator/printers/prt_a');
    expect(text(row)).toContain('hinge');
    expect(text(row)).toContain('1 h 23 min left');
    el.querySelector('.rp-search void-input')!.dispatchEvent(new CustomEvent('void-input', { detail: { value: 'nothing' } }));
    await settle();
    expect(text()).toContain('No printers found');
    expect(text()).not.toContain('Connect a 3D printer');
    el.querySelector('.rp-search void-input')!.dispatchEvent(new CustomEvent('void-input', { detail: { value: 'work' } }));
    await settle();
    el.querySelector<HTMLElement>('.rp-list a')!.click();
    await settle();
    expect(window.location.pathname).toBe('/forts/home/replicator/printers/prt_a');
    expect(text(el.querySelector('h1'))).toBe('Workshop');
    expect(el.querySelector('nav a[aria-current] [data-section]')!.textContent).toBe('Printers');
    el.querySelector<HTMLElement>('.rp-back')!.click();
    await settle();
    expect(text(el.querySelector('h1'))).toBe('Printers');
  });
});

describe('the page of a printer', () => {
  it('shows what it has done', async () => {
    await open();
    const zone = encodeURIComponent(Intl.DateTimeFormat().resolvedOptions().timeZone);
    expect(calls.map((c) => c.path)).toContain(`/v1/printers/prt_a/stats?tz=${zone}`);
    expect(text(card('Print time'))).toBe('Print time420 h 50 min140 h in the last 30 days');
    expect(text(card('Prints'))).toBe('Prints41Since Dec 3, 2026');
    expect(text(card('Filament efficiency'))).toBe('Filament efficiency77%84 g failed · 132 g supports60 g color changes');
    expect(text(card('Filament printed'))).toBe('Filament printed1.2 kgSince Dec 3, 2026');
    expect(text(el.querySelector('[data-people]'))).toBe('Who prints the mostSince Dec 3, 2026Alex71 h');
    expect([...el.querySelectorAll('[data-task]')].map((t) => text(t))).toEqual(['Clean the nozzleDue nowMark as done', 'Grease the rodsIn 80 print hoursMark as done']);
    expect(text(codeRow())).toBe('Access codeUpdated Dec 28, 2026Update access code');
  });

  it('says what it does not know, and never 0', async () => {
    stats = { can_configure: false, top_users: {} };
    await open();
    for (const label of ['Print time', 'Prints', 'Filament efficiency', 'Filament printed']) expect(text(card(label))).toBe(`${label}Not known yet`);
    expect(el.querySelector('void-bar-chart')).toBeNull();
    expect(text(el.querySelector('[data-people]'))).toBe('Who prints the mostNot known yet');
    expect(text()).not.toContain('Spools');
    expect(el.querySelectorAll('.rp-card strong')).toHaveLength(0);
    unmount(el);

    stats = { ...FULL, print_time_counted_since: SINCE, filament_efficiency: { part_g: 80, supports_g: 20 } };
    await open();
    expect(text(card('Print time'))).toBe('Print time420 h 50 minSince Dec 3, 2026');
    expect(text(card('Filament efficiency'))).toBe('Filament efficiency80%0 g failed · 20 g supports');
  });

  it('tells no prints from prints that nobody is known for', async () => {
    const perDay = () => text([...el.querySelectorAll('.rp-charts section')].find((s) => text(s).startsWith('Print time per day'))!);
    const people = () => text(el.querySelector('[data-people]'));
    const empty = { entries: [], counted_since: SINCE };
    for (const days of [[], [{ date: '2026-12-29', duration_s: '0' }]]) {
      stats = { ...FULL, prints_total: '0', daily_print_time: days, top_users: empty };
      await open();
      expect(text(card('Prints'))).toBe('Prints0Since Dec 3, 2026');
      expect([perDay(), people()]).toEqual(['Print time per dayNo prints yet', 'Who prints the mostNo prints yet']);
      unmount(el);
    }
    // No prints used no filament, and have no efficiency.
    for (const filament_total_g of [undefined, 0]) {
      stats = { can_configure: false, prints_total: '0', filament_total_g, top_users: {} };
      await open();
      expect(text(card('Filament printed'))).toBe('Filament printed0 g');
      expect(text(card('Filament efficiency'))).toBe('Filament efficiencyNot known yet');
      expect(people()).toBe('Who prints the mostNo prints yet');
      unmount(el);
    }
    stats = { ...FULL, top_users: empty };
    await open();
    expect(people()).toBe('Who prints the mostNot known who printed');
    unmount(el);
    // The first print still runs: it has time, and isn't finished.
    stats = { ...FULL, prints_total: '0' };
    await open();
    expect(el.querySelector('void-bar-chart')).not.toBeNull();
  });

  it('says that the statistics could not be loaded', async () => {
    stats = 500;
    await open();
    expect(text(el.querySelector('article void-alert'))).toContain('Could not load the statistics.');
    expect(text()).not.toContain('Could not load printers.');
  });

  it('leaves out who prints, and what only an owner may do', async () => {
    stats = { ...FULL, top_users: undefined, can_configure: false };
    status = { link: { phase: 'LINK_PHASE_DOWN', reason: 'unauthorized' } };
    await open();
    expect(text()).not.toContain('Who prints the most');
    expect(el.querySelector('.rp-charts')!.hasAttribute('data-alone')).toBe(true);
    expect(text()).toContain('Due now');
    expect(buttons()).toEqual([]);
    expect(codeRow()).toBeNull();
    expect(text(notice())).toBe('The printer did not accept the access codeEnter the new code from the printer to connect again.');
  });

  it('shows what it does now, and no temperature that it does not report', async () => {
    await open();
    expect(text(el.querySelector('[data-current]'))).toBe('Nothing is printing');
    expect(el.querySelector('[data-current] void-progress')).toBeNull();
    unmount(el);
    status = { state: 'PRINTER_STATE_PRINTING', nozzle_temp: { current_c: 219.6, target_c: 220 }, progress: { job_name: 'hinge', percent: 42, current_layer: 63, total_layers: 150, remaining_seconds: '4980' } };
    await open();
    expect(text(el.querySelector('[data-current]'))).toBe('hingeLayer 63 of 150 · 1 h 23 min left42%Nozzle 220°');
    // Without a model there is nothing to open.
    expect(buttons(el.querySelector('[data-current]'))).toEqual([]);
  });

  it('never says of a printer that is offline that nothing is printing', async () => {
    for (const [freshness, said] of [
      ['STALE', 'Printer is disconnected. Showing the last recorded readings.'],
      ['UNAVAILABLE', 'No readings received from this printer yet.'],
    ]) {
      status = { state: 'PRINTER_STATE_OFFLINE', freshness: `OBSERVATION_FRESHNESS_${freshness}` };
      await open();
      expect(text(el.querySelector('[data-current]'))).toBe(said);
      unmount(el);
    }
  });

  it('shows the spools by their units', async () => {
    const slot = (unit: number, slot_number: number, more = {}) => ({ unit_id: unit, unit_name: `Unit ${unit}`, slot_number, present: true, ...more });
    const first = [slot(1, 1, { in_use: true, name: 'White', material: 'PLA', color: '#ffffff', capacity_g: 1000, used_g: 930 }), slot(1, 2), slot(1, 3, { present: false, in_use: true })];
    stats = { ...FULL, spools: first };
    await open();
    const slots = () => [...el.querySelectorAll('.rp-slot')].map((s) => [text(s), s.hasAttribute('data-used')]);
    expect(slots()).toEqual([
      ['Slot 1In useWhitePLAAbout 70 g left', true],
      ['Slot 2Unknown filament', false],
      ['Slot 3Empty', false],
    ]);
    expect(el.querySelectorAll('.rp-slot void-progress')).toHaveLength(1);
    expect(text()).not.toContain('Unit 1');
    unmount(el);
    stats = { ...FULL, spools: [...first, slot(2, 1)] };
    await open();
    expect([...el.querySelectorAll('.rp-spools h3')].map((h) => h.textContent)).toEqual(['Unit 1', 'Unit 2']);
  });

  it('names several units as their maker does when they have no name', async () => {
    stats = { ...FULL, spools: [0, 1].map((unit_id) => ({ unit_id, slot_number: 1, present: true })) };
    for (const [driver, names] of [['ELEGOO_CC2', ['Canvas 1', 'Canvas 2']], ['BAMBU_LAN', ['AMS 1', 'AMS 2']], ['NEW', ['Unit 1', 'Unit 2']]] as const) {
      status = { driver: `PRINTER_DRIVER_${driver}` };
      await open();
      expect([...el.querySelectorAll('.rp-spools h3')].map((h) => h.textContent)).toEqual(names);
      unmount(el);
    }
  });

  it('says of no spool that it is in use while the printer is not connected', async () => {
    stats = { ...FULL, spools: [{ unit_id: 0, slot_number: 1, present: true, in_use: true, name: 'White', material: 'PLA', capacity_g: 1000, used_g: 380 }] };
    for (const off of [
      { link: { phase: 'LINK_PHASE_DOWN', reason: 'unauthorized' }, state: 'PRINTER_STATE_OFFLINE' },
      { link: { phase: 'LINK_PHASE_CONNECTING' } },
      { state: 'PRINTER_STATE_OFFLINE' },
    ]) {
      status = off;
      await open();
      const slot = el.querySelector('.rp-slot')!;
      expect([text(slot), slot.hasAttribute('data-used')]).toEqual(['Slot 1WhitePLAAbout 620 g left', false]);
      unmount(el);
    }
  });

  it('says that it can only watch when Developer Mode is off, and for no other reason', async () => {
    for (const [availability, warns] of [['DEVELOPER_MODE_OFF', true], ['WATCH_ONLY', false], ['UNSPECIFIED', false], ['AVAILABLE', false]] as const) {
      status = { control_availability: `PRINTER_CONTROL_AVAILABILITY_${availability}` };
      await open();
      expect(notice() !== null).toBe(warns);
      if (warns) {
        expect(text(notice())).toContain('You can only watch this printer');
        expect([notice()!.getAttribute('color'), buttons(notice())]).toEqual(['caution', ['Try again']]);
      }
      unmount(el);
    }
  });

  it('marks maintenance as done', async () => {
    post = () => 500;
    await open();
    await press('Mark as done', el.querySelector('[data-task=nozzle]'));
    expect(sent().map((c) => c.path)).toEqual(['/v1/printers/prt_a/maintenance/nozzle/done']);
    expect(buttons(el.querySelector('[data-task=nozzle]'))).toEqual(['Try again']);
    post = () => ({});
    stats = { ...FULL, maintenance: [{ task_id: 'nozzle', label: 'Clean the nozzle', due_now: false, due_in_hours: '1' }] };
    await press('Try again', el.querySelector('[data-task=nozzle]'));
    expect(text(el.querySelector('[data-task=nozzle]'))).toBe('Clean the nozzleIn 1 print hourMark as done');
  });
});

describe('the chart', () => {
  it('has 30 days, and tells one that is not known from one without a print', () => {
    const days = lastDays([{ date: '2026-12-29', durationS: 0n }, { date: '2026-12-30', durationS: 60n }], '2026-12-30');
    expect([days.length, days[0]!.date]).toEqual([30, '2026-12-01']);
    expect(days.slice(-3).map((d) => d.seconds)).toEqual([undefined, 0n, 60n]);
    // The printer's day may be ahead of the viewer's clock.
    expect(lastDays([{ date: '2027-01-01', durationS: 1n }], '2026-12-31').at(-1)).toEqual({ date: '2027-01-01', seconds: 1n });
  });

  it('says the date and the exact time of a bar', async () => {
    await open();
    const chart = el.querySelector('void-bar-chart') as HTMLElement & { data: { labels: string[]; series: { values: number[] }[] } };
    expect([chart.data.labels.at(-2), chart.data.series[0]!.values.at(-2)]).toEqual(['Dec 29', 4980 / 3600]);
    expect(chart.lang).toBe(new Intl.DateTimeFormat().resolvedOptions().locale);
    // As the chart does for a mouse, a finger and the arrow keys: a slider at the bar that is read, and a note of its own.
    chart.innerHTML = `<b role="slider" aria-valuenow="30"></b>${'<i class="void-bar-chart-bar"></i>'.repeat(30)}`;
    const reads = async (bar?: number) => {
      chart.querySelector('.void-bar-chart-tooltip-bg')?.remove();
      if (bar) {
        chart.querySelector('b')!.setAttribute('aria-valuenow', String(bar));
        chart.insertAdjacentHTML('beforeend', '<u class="void-bar-chart-tooltip-bg"></u>');
      }
      await settle();
      const tip = el.querySelector('.rp-tip');
      return tip && text(tip);
    };
    expect(await reads(29)).toBe('Dec 29, 20261 h 23 min');
    expect(await reads(1)).toBe('Dec 1, 2026Not known yet');
    expect(await reads()).toBeNull();
  });
});

describe('TestPrinterCredentialMenuRouting', () => {
  const BRIDGED = { management_mode: 'PRINTER_MANAGEMENT_MODE_BRIDGED' };
  const REFUSED = { link: { phase: 'LINK_PHASE_DOWN', reason: 'unauthorized' } };
  const NOTE = 'This printer is connected through WorkFort Desktop. Change its access code there.';
  const posts = () => calls.filter((c) => c.path.includes('/credentials'));
  /** Listens as WorkFort Desktop does, where `own` says whether the printer is one of its own. */
  const desktop = (own: boolean) => {
    const heard: unknown[] = [];
    const listen = (e: Event) => {
      heard.push((e as CustomEvent).detail);
      if (own) e.preventDefault();
    };
    window.addEventListener('workfort:open-printer-credentials', listen);
    return { heard, stop: () => window.removeEventListener('workfort:open-printer-credentials', listen) };
  };

  it('direct, and allowed: asks for the code and sends it', async () => {
    const app = desktop(true);
    status = REFUSED;
    await open();
    expect(text(notice())).toContain('The printer did not accept the access code');
    // It has its own sign, so the theme draws none.
    expect([notice()!.hasAttribute('hide-icon'), notice()!.querySelectorAll('svg').length]).toEqual([true, 1]);
    await press('Update access code', notice());
    expect(text(dialog())).toBe('Update access codeWorkshopOn the printer, open the Device screen. The code is under LAN-Only Mode.CancelUpdate');
    expect(dialog()!.querySelector('void-field')!.getAttribute('label')).toBe('New access code');
    await press('Update', dialog());
    expect(posts()).toEqual([]);
    await type(` ${CODE} `);
    let done!: (a: unknown) => void;
    post = () => new Promise((resolve) => (done = resolve));
    await press('Update', dialog());
    expect(buttons(dialog())).toEqual(['Cancel', 'Connecting...']);
    await press('Connecting...', dialog());
    done({});
    await settle();
    expect(dialog()).toBeNull();
    expect(posts()).toEqual([{ method: 'POST', path: '/v1/printers/prt_a/credentials', body: { access_code: CODE } }]);
    expect(app.heard).toEqual([]);
    app.stop();
  });

  it('says where a Bambu printer shows its code', async () => {
    status = { driver: 'PRINTER_DRIVER_BAMBU_LAN' };
    await open();
    await press('Update access code', codeRow());
    expect(text(dialog())).toContain('You find it in the network settings on the printer.');
  });

  it('direct, and not allowed: has no way to it', async () => {
    status = REFUSED;
    for (const answer of [{ ...FULL, can_configure: false }, 403]) {
      stats = answer;
      await open();
      expect(text(notice())).toContain('The printer did not accept the access code');
      expect([buttons(notice()), codeRow(), el.querySelector('void-dialog, void-input')]).toEqual([[], null, null]);
      unmount(el);
    }
    expect(posts()).toEqual([]);
  });

  it('bridged, on the computer that it is connected to: leaves it to WorkFort Desktop', async () => {
    const app = desktop(true);
    status = { ...BRIDGED, ...REFUSED };
    await open();
    await press('Update access code', notice());
    await press('Update access code', codeRow());
    expect(app.heard).toEqual([{ printerId: 'prt_a' }, { printerId: 'prt_a' }]);
    expect(el.querySelector('void-dialog, void-input')).toBeNull();
    expect(text()).not.toContain(NOTE);
    expect(posts()).toEqual([]);
    app.stop();
  });

  it.each([['in a browser', undefined], ['on another computer', false]])('bridged, %s: says where to change it', async (_, own) => {
    const app = own === undefined ? undefined : desktop(own);
    status = BRIDGED;
    await open();
    expect(text()).not.toContain(NOTE);
    await press('Update access code', codeRow());
    expect(text(codeRow())).toContain(NOTE);
    expect([buttons(codeRow()), el.querySelector('void-dialog, void-input')]).toEqual([[], null]);
    expect(posts()).toEqual([]);
    app?.stop();
  });

  it.each(['PRINTER_MANAGEMENT_MODE_UNSPECIFIED', 'PRINTER_MANAGEMENT_MODE_NEW', undefined])('%s: is never taken for direct', async (mode) => {
    const app = desktop(true);
    for (const reason of ['unauthorized', 'serial_mismatch']) {
      status = { management_mode: mode, link: { phase: 'LINK_PHASE_DOWN', reason } };
      await open();
      expect([buttons(notice()), codeRow(), el.querySelector('void-dialog, void-input')]).toEqual([[], null, null]);
      unmount(el);
    }
    expect([posts(), app.heard]).toEqual([[], []]);
    app.stop();
  });

  it('closes the window when the printer turns out to be behind WorkFort Desktop', async () => {
    await open();
    await press('Update access code', codeRow());
    await type(CODE);
    // A lost answer is no reason to take away what was typed.
    stats = 500;
    await vi.advanceTimersByTimeAsync(60_000);
    expect(dialog()).not.toBeNull();
    status = BRIDGED;
    await vi.advanceTimersByTimeAsync(10_000);
    expect(dialog()).toBeNull();
    expect(posts()).toEqual([]);
  });

  it('says why a code was not taken', async () => {
    await open();
    await press('Update access code', codeRow());
    await type(CODE);
    const error = () => (dialog()!.querySelector('void-field') as HTMLElement & { error: string }).error;
    for (const [answer, said, label] of [
      [problem(422, 'auth_failed'), 'The printer did not accept this code. Check it on the printer, then try again.', 'Update'],
      [problem(409, 'serial_mismatch'), 'A different printer answered. Check which printer is connected.', 'Update'],
      [problem(503, 'sealing_key_unconfigured'), "This server can't store access codes yet. Ask your admin to set it up.", 'Update'],
      [problem(409, 'managed_by_bridge'), NOTE, 'Update'],
      [problem(500, CODE), '', 'Try again'],
    ] as const) {
      post = () => answer;
      await press(buttons(dialog()).at(-1)!, dialog());
      expect([error(), buttons(dialog())]).toEqual([said, ['Cancel', label]]);
    }
    post = () => problem(504, 'unreachable');
    await press('Try again', dialog());
    expect(text(dialog())).toContain('Printer not reachable. Turn it on and try again, or save the code now. It is used as soon as the printer is back.');
    expect(buttons(dialog())).toEqual(['Cancel', 'Save anyway', 'Try again']);
    post = () => ({});
    await press('Save anyway', dialog());
    expect(posts().at(-1)!.body).toEqual({ access_code: CODE, force: true });
    expect(posts().slice(0, -1).some((c) => 'force' in (c.body as object))).toBe(false);
    expect(dialog()).toBeNull();
  });

  it('says of a Bambu printer that a new one has to be added', async () => {
    status = { driver: 'PRINTER_DRIVER_BAMBU_LAN', link: { phase: 'LINK_PHASE_DOWN', reason: 'serial_mismatch' } };
    await open();
    await press('Connect again', notice());
    expect(text(dialog())).toContain(
      'Connect to this printer again?WorkshopA different printer answered. Only continue if you reset this printer yourself. If you replaced it, remove it here and add the new one.',
    );
    expect(text(dialog())).not.toContain('reset or replaced');
  });

  it('connects again only after the question, with a code and never by force', async () => {
    status = { link: { phase: 'LINK_PHASE_DOWN', reason: 'serial_mismatch' } };
    await open();
    expect(text(notice())).toBe('A different printer answeredCheck which printer is connected. If you reset or replaced it, connect it again.Connect again');
    await press('Connect again', notice());
    expect(text(dialog())).toContain('Connect to this printer again?WorkshopA different printer answered. Only continue if you reset or replaced this printer yourself.');
    expect(dialog()!.querySelector('void-field')!.getAttribute('label')).toBe('Access code');
    await press('Connect again', dialog());
    expect(posts()).toEqual([]);
    await type(CODE);
    post = () => problem(504, 'unreachable');
    await press('Connect again', dialog());
    expect(buttons(dialog())).toEqual(['Cancel', 'Try again']);
    expect(posts().map((c) => c.body)).toEqual([{ access_code: CODE }]);
    await press('Cancel', dialog());
    await press('Connect again', notice());
    // What was typed is gone.
    await press('Connect again', dialog());
    expect(posts()).toHaveLength(1);
  });
});
