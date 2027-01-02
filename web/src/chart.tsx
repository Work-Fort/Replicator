// The print time of the last 30 days, in Voidable's bar chart. The chart only
// knows numbers, so the date and the exact time of a bar are said here. Dates that
// don't fit beside each other are slanted by the chart.
import type { DailyPrintTime } from '@workfort/proto';
import { createEffect, createSignal, onCleanup, Show } from 'solid-js';
import { copy } from './copy';
import { exactTime } from './format';

const DAYS = 30;

export interface Day {
  /** YYYY-MM-DD */
  date: string;
  /** Undefined when it isn't known, which is not 0. */
  seconds?: bigint;
}

const utc = (date: string) => new Date(`${date}T00:00:00Z`);
const iso = (d: Date) => d.toISOString().slice(0, 10);

/** The 30 days up to `today`, or to the last one that is known if that is later. */
export function lastDays(known: Pick<DailyPrintTime, 'date' | 'durationS'>[], today: string): Day[] {
  const times = new Map(known.map((d) => [d.date, d.durationS]));
  const end = utc([today, ...times.keys()].sort().at(-1)!);
  return Array.from({ length: DAYS }, (_, i) => {
    const date = iso(new Date(end.getTime() - (DAYS - 1 - i) * 86_400_000));
    return { date, seconds: times.get(date) };
  });
}

/** Today where the viewer is. */
function today(): string {
  const now = new Date();
  return iso(new Date(Date.UTC(now.getFullYear(), now.getMonth(), now.getDate())));
}

const named = (date: string, options: Intl.DateTimeFormatOptions) => utc(date).toLocaleDateString(undefined, { ...options, timeZone: 'UTC' });

/** The language that the dates are written in. The chart needs it to tell a date from a name, as it slants only dates. */
const language = () => new Intl.DateTimeFormat().resolvedOptions().locale;

export function PrintTimeChart(props: { days: DailyPrintTime[] }) {
  const days = () => lastDays(props.days, today());
  const [tip, setTip] = createSignal<{ index: number; x: number } | undefined>(undefined, { ownedWrite: true });
  let box!: HTMLElement;
  let drawn = '';
  const [chart, setChart] = createSignal<HTMLElement | undefined>(undefined, { ownedWrite: true });
  createEffect(
    () => ({ el: chart(), now: days() }),
    ({ el, now }) => {
      // The same numbers again would grow the bars anew.
      const key = now.map((d) => `${d.date}=${d.seconds}`).join();
      if (!el || key === drawn) return;
      drawn = key;
      Object.assign(el, {
        data: {
          labels: now.map((d) => named(d.date, { month: 'short', day: 'numeric' })),
          series: [{ name: copy.printer.printTime, values: now.map((d) => Number(d.seconds ?? 0n) / 3600), color: 'var(--void-color-accent)' }],
        },
      });
    },
  );
  // The chart finds the bar under a mouse or a finger, or the one that the arrow keys are at. Its own note, which the
  // styles hide, is there while a bar is read, and its slider says which one that is.
  const read = () => {
    const index = box.querySelector('.void-bar-chart-tooltip-bg') ? Number(box.querySelector('[role="slider"]')?.getAttribute('aria-valuenow')) - 1 : -1;
    const bar = box.querySelectorAll('.void-bar-chart-bar')[index]?.getBoundingClientRect();
    if (!bar) return void setTip(undefined);
    const { left, width } = box.getBoundingClientRect();
    // Half of the note stays on the page at both ends.
    setTip({ index, x: Math.min(width - 64, Math.max(64, bar.left + bar.width / 2 - left)) });
  };
  const reading = new MutationObserver(read);
  onCleanup(() => reading.disconnect());
  const of = () => days()[tip()?.index ?? -1];
  return (
    <div
      class="rp-chart"
      ref={(el: HTMLElement) => {
        box = el;
        reading.observe(el, { subtree: true, childList: true, attributeFilter: ['aria-valuenow'] });
      }}
    >
      <span class="rp-unit rp-muted" aria-hidden="true">
        h
      </span>
      <void-bar-chart lang={language()} aria-label={copy.printer.perDay} prop:height={220} ref={(el: HTMLElement) => void setChart(el)} />
      <Show when={of()}>
        {(d) => (
          <div class="rp-tip" role="status" style={{ left: `${tip()?.x ?? 0}px` }}>
            <span class="rp-muted">{named(d().date, { dateStyle: 'medium' })}</span>
            <strong>{d().seconds === undefined ? copy.printer.notKnown : exactTime(d().seconds!)}</strong>
          </div>
        )}
      </Show>
    </div>
  );
}
