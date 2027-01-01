// Every printer, with what it does now. A row opens the page of its printer.
import { LinkPhase, PrinterState } from '@workfort/proto';
import { createMemo, createSignal, For, Show } from 'solid-js';
import type { Client, FleetPrinter } from './client';
import { copy } from './copy';
import { on } from './events';
import { exactTime, hours, percent } from './format';
import { OpenIcon, SearchIcon } from './icons';
import { driverLabel, stateLabel } from './labels';
import { POLL } from './live';
import { createQuery } from './query';
import { Link, Notice, State, type Go } from './ui';

const words = copy.printers;

const nameOf = ({ summary }: FleetPrinter) => summary.displayName || summary.printerId;
const modelOf = ({ summary }: FleetPrinter) => driverLabel(summary.driver);
/** What a printer does. One whose status can't be read is offline when its link is known to be down. */
const stateOf = ({ summary, status }: FleetPrinter) => status?.state ?? (summary.link?.phase === LinkPhase.DOWN ? PrinterState.OFFLINE : PrinterState.UNSPECIFIED);

const ORDER: Partial<Record<PrinterState, number>> = {
  [PrinterState.PRINTING]: 0,
  [PrinterState.PREPARING]: 1,
  [PrinterState.PAUSED]: 2,
  [PrinterState.OFFLINE]: 4,
};

/** Those that print or are paused, then those that are ready, then those that are offline, each by name. */
export function inOrder(printers: FleetPrinter[]): FleetPrinter[] {
  const rank = (p: FleetPrinter) => ORDER[stateOf(p)] ?? 3;
  return [...printers].sort((a, b) => rank(a) - rank(b) || nameOf(a).localeCompare(nameOf(b), undefined, { numeric: true }));
}

/** The printers whose name or model has every word of `query`. */
export function matching(printers: FleetPrinter[], query: string): FleetPrinter[] {
  const parts = query.toLowerCase().split(/\s+/).filter(Boolean);
  return printers.filter((p) => {
    const said = `${nameOf(p)} ${modelOf(p)}`.toLowerCase();
    return parts.every((part) => said.includes(part));
  });
}

export function Printers(props: { client: Client; go: Go }) {
  const [query, setQuery] = createSignal('', { ownedWrite: true });
  const { answer, reload } = createQuery(
    () => 'printers',
    (signal) => props.client.fleet(signal),
    POLL,
  );
  const all = createMemo(() => inOrder(answer().data ?? []));
  const shown = createMemo(() => matching(all(), query()));
  return (
    <div class="rp-page rp-printers">
      <div class="rp-head">
        <h1>{words.heading}</h1>
        <div class="rp-search">
          <SearchIcon />
          <void-input type="search" aria-label={words.search} placeholder={words.search} ref={on<{ value: string }>('void-input', ({ value }) => setQuery(value))} />
        </div>
      </div>
      <Show when={!answer().data && !answer().failed}>
        <void-skeleton aria-busy="true" />
      </Show>
      <Show when={answer().failed}>
        <Notice color="error" onRetry={reload}>
          {words.error}
        </Notice>
      </Show>
      <Show when={answer().data && shown().length === 0}>
        <void-empty bordered>
          <h2>{words.emptyHeading}</h2>
          <Show when={all().length === 0}>
            <p>{words.emptyBody}</p>
          </Show>
        </void-empty>
      </Show>
      <Show when={shown().length > 0}>
        {/* Each row says it all by itself. */}
        <div class="rp-row rp-columns rp-muted" aria-hidden="true">
          <span>{words.printer}</span>
          <span>{words.state}</span>
          <span>{words.currentPrint}</span>
          <span>{words.printTime}</span>
        </div>
        <ul class="rp-list">
          <For each={shown()} keyed={(p: FleetPrinter) => p.summary.printerId}>
            {(printer) => (
              <li>
                <Row printer={printer()} go={props.go} />
              </li>
            )}
          </For>
        </ul>
      </Show>
    </div>
  );
}

function Row(props: { printer: FleetPrinter; go: Go }) {
  const state = () => stateOf(props.printer);
  const progress = () => (state() === PrinterState.PRINTING || state() === PrinterState.PAUSED ? props.printer.status?.progress : undefined);
  const left = () => {
    const seconds = progress()?.remainingSeconds;
    return seconds === undefined ? '' : `${exactTime(seconds)} ${words.left}`;
  };
  /** On a phone the progress takes the place of the model. */
  const short = () => {
    const done = progress()?.percent;
    return [done === undefined ? '' : percent(done), left()].filter(Boolean).join(', ');
  };
  return (
    <Link go={props.go} to={{ view: 'printers', printer: props.printer.summary.printerId }} class="rp-row">
      <div>
        <div class="rp-name">{nameOf(props.printer)}</div>
        <div class={`rp-muted${short() ? ' rp-wide' : ''}`}>{modelOf(props.printer)}</div>
        <Show when={short()}>
          <div class="rp-muted rp-narrow">{short()}</div>
        </Show>
      </div>
      <State label={stateLabel(state())} />
      <div class="rp-print">
        <Show when={progress()}>
          {(p) => (
            <>
              <div class="rp-line">
                <span>{p().jobName}</span>
                <span class="rp-muted">{left()}</span>
              </div>
              <Show when={p().percent !== undefined}>
                <void-progress aria-label={copy.live.progress} color={state() === PrinterState.PAUSED ? 'caution' : 'info'} prop:value={p().percent!} />
              </Show>
            </>
          )}
        </Show>
      </div>
      <span class="rp-hours">{props.printer.summary.printTimeTotalS === undefined ? '' : hours(props.printer.summary.printTimeTotalS)}</span>
      <OpenIcon />
    </Link>
  );
}
