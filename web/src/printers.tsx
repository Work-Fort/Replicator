// What one printer is doing, with its print as large as the page allows. It
// shows what Replicator last heard, and has no control of a printer.
import {
  JobStatus,
  LinkPhase,
  ObservationFreshness,
  PrinterState,
  type Artifact,
  type PrinterStatus,
  type PrinterSummary,
  type PrintJob,
  type PrintProgress,
  type TemperatureReading,
} from '@workfort/proto';
import { createEffect, createSignal, For, onCleanup, Show, untrack } from 'solid-js';
import type { Client } from './client';
import { copy } from './copy';
import { duration, layer, moment, percent, temperature } from './format';
import { driverLabel, freshnessLabel, linkLabel, stateLabel, type Label } from './labels';
import { isModel } from './preview';
import { createList, createQuery } from './query';
import { Stage } from './stage';
import { Button, ListView, Notice, PrinterSelect, State } from './ui';

const words = copy.printers;
/** How often the status of a printer in sight is read. */
export const POLL = 10_000;

export function Printers(props: { client: Client }) {
  const [chosen, setChosen] = createSignal('', { ownedWrite: true });
  const [round, setRound] = createSignal(0, { ownedWrite: true });
  let printer = '';
  // What the printer in view last said, for the line that names it.
  const [status, setStatus] = createSignal<PrinterStatus | undefined>(undefined, { ownedWrite: true });
  const choose = (id: string) => {
    if (id !== printer) setStatus(undefined);
    printer = id;
    setChosen(id);
  };
  const list = createList<PrinterSummary>(
    (p) => p.printerId,
    async (_, signal) => {
      const all = await props.client.allPrinters(signal);
      signal.throwIfAborted();
      // The user's choice stays, as long as there is that printer.
      if (!all.some((p) => p.printerId === printer)) {
        choose('');
        const first = await firstToShow(props.client, all, signal);
        signal.throwIfAborted();
        if (!printer) choose(first);
      }
      return { items: all, next: '' };
    },
  );
  const printers = () => list.state().items ?? [];
  const current = () => printers().find((p) => p.printerId === chosen());
  const refresh = () => {
    setRound((n) => n + 1);
    list.refresh();
  };
  return (
    <void-section aria-label={words.heading}>
      {/* The tab names the view and the picker names the printer, or a heading where there is only one: neither is said again. */}
      <div data-bar style={{ display: 'flex', 'align-items': 'flex-start', gap: 'var(--void-space-3)' }}>
        <div style={{ flex: '1 1 0', 'min-inline-size': '0', display: 'flex', 'flex-wrap': 'wrap', 'align-items': 'center', gap: 'var(--void-space-2) var(--void-space-3)' }}>
          <Show when={printers().length > 1} fallback={<Show when={current()}>{(p) => <h2 style={{ 'font-size': 'var(--void-text-lg)', 'font-weight': '600', 'overflow-wrap': 'anywhere' }}>{p().displayName || p().printerId}</h2>}</Show>}>
            <PrinterSelect printers={printers()} chosen={chosen()} onChoose={choose} />
          </Show>
          <For each={status() ? labels(status()!) : []}>{(label) => <State label={label} />}</For>
          <Show when={current()}>{(p) => <span style={muted}>{driverLabel(p().driver)}</span>}</Show>
        </div>
        <void-actions>
          <Button onPress={refresh}>{words.refresh}</Button>
        </void-actions>
      </div>
      <ListView list={list} words={words}>
        {/* Another printer has another view, which starts anew. */}
        <Show when={current()?.printerId} keyed>
          {(id) => <PrinterView client={props.client} id={id} name={current()?.displayName || id} round={round()} onStatus={setStatus} />}
        </Show>
      </ListView>
    </void-section>
  );
}

/** How many printers are asked at once whether they print. */
const ASKED = 8;

/** The first printer that prints or is paused, or else the first of all. */
async function firstToShow(client: Client, all: PrinterSummary[], signal: AbortSignal): Promise<string> {
  if (all.length > 1) {
    for (let i = 0; i < all.length; i += ASKED) {
      const some = all.slice(i, i + ASKED);
      // One that can't be read prints nothing that could be shown.
      const answers = await Promise.all(some.map((p) => client.status(p.printerId, signal).catch(() => undefined)));
      signal.throwIfAborted();
      const at = answers.findIndex(isActive);
      if (at >= 0) return some[at]!.printerId;
    }
  }
  return all[0]?.printerId ?? '';
}

/** Whether a print is on the bed now. */
const isActive = (s: PrinterStatus | undefined) => s?.state === PrinterState.PRINTING || s?.state === PrinterState.PAUSED;
const isOffline = (s: PrinterStatus) => s.state === PrinterState.OFFLINE;

/** The state, and what makes it doubtful. A printer that is offline says that in words, below. */
function labels(s: PrinterStatus): Label[] {
  const all = [stateLabel(s.state)];
  if (s.link?.phase !== LinkPhase.UP && !(isOffline(s) && s.link?.phase !== LinkPhase.CONNECTING)) all.push(linkLabel(s.link?.phase));
  if (s.freshness !== ObservationFreshness.FRESH && !isOffline(s)) all.push(freshnessLabel(s.freshness));
  return all;
}

const muted = { color: 'var(--void-color-text-muted)', 'font-size': 'var(--void-text-sm)' };

function PrinterView(props: { client: Client; id: string; name: string; round: number; onStatus: (status: PrinterStatus | undefined) => void }) {
  const { id } = props;
  const { answer, reload } = createQuery(
    () => String(props.round),
    (signal) => props.client.status(id, signal),
    POLL,
  );
  createEffect(
    () => answer().data,
    (status) => void props.onStatus(status),
  );
  const active = () => isActive(answer().data);
  return (
    <article data-printer={id} aria-label={props.name} style={{ display: 'grid', gap: 'var(--void-space-4)', 'min-inline-size': '0' }}>
      <Show when={!answer().data && !answer().failed}>
        <void-skeleton aria-busy="true" />
      </Show>
      <Show when={answer().failed}>
        <Notice color="error" onRetry={reload}>
          {words.error}
        </Notice>
      </Show>
      <Show when={answer().data}>
        {(status) => (
          <Show when={active()} fallback={<Resting status={status()} />}>
            <Printing client={props.client} status={status()} />
          </Show>
        )}
      </Show>
    </article>
  );
}

/** The job that a printer works on. One that is only being sent counts when no other does. */
function currentJob(jobs: PrintJob[]): PrintJob | undefined {
  return (
    jobs.find((j) => j.status === JobStatus.PRINTING || j.status === JobStatus.PAUSED) ?? jobs.find((j) => j.status === JobStatus.DISPATCHING)
  );
}

/**
 * The files that show what is printed, the best first: undefined until they are known, null if there is none.
 * The G-code is what the printer follows, layer by layer; the model that it was made from stands in for it.
 */
function createSources(client: Client, printer: string, key: () => string | undefined) {
  const [sources, setSources] = createSignal<Artifact[] | null | undefined>(undefined, { ownedWrite: true });
  // What is printed now is at the head of the queue, so on its first page.
  const { answer } = createQuery(key, async (signal) => currentJob((await client.jobs(printer, '', signal)).items) ?? null, POLL);
  let gone = false;
  let last: string | undefined;
  onCleanup(() => {
    gone = true;
  });
  createEffect(answer, ({ data: job, failed }) => {
    // A model in view stays when one answer is lost.
    if (failed) return void setSources((now) => now ?? null);
    if (job === undefined) return;
    const ids = [job?.printableArtifactId, job?.sourceArtifactId].filter((id): id is string => !!id);
    const wanted = ids.join(' ');
    // The same files again would start their view anew.
    if (wanted === last && untrack(sources)) return;
    last = wanted;
    void Promise.all(ids.map((id) => client.jobFile(id))).then((files) => {
      if (gone || last !== wanted) return;
      const models = files.filter((file): file is Artifact => !!file && isModel(file));
      setSources(models.length > 0 ? models : null);
    });
  });
  return sources;
}

function Printing(props: { client: Client; status: PrinterStatus }) {
  const s = () => props.status;
  const progress = () => s().progress;
  const sources = createSources(props.client, s().printerId, () => progress()?.jobName ?? '');
  const title = () => progress()?.jobName || sources()?.[0]?.filename;
  return (
    <div style={{ display: 'grid', gap: 'var(--void-space-5)', 'min-inline-size': '0' }}>
      <Stage
        client={props.client}
        sources={sources()}
        print={progress()?.jobName ?? ''}
        paused={s().state === PrinterState.PAUSED}
        progress={progress()?.percent}
        currentLayer={progress()?.currentLayer}
        totalLayers={progress()?.totalLayers}
      />
      <div style={{ display: 'flex', 'flex-wrap': 'wrap', 'align-items': 'end', gap: 'var(--void-space-4) var(--void-space-8)' }}>
        <div style={{ flex: '1 1 min(22rem, 100%)', 'min-inline-size': '0', display: 'grid', gap: 'var(--void-space-2)' }}>
          <Show when={title()}>
            <h2 style={{ 'font-size': 'var(--void-text-xl)', 'font-weight': '600', 'line-height': '1.25', 'overflow-wrap': 'anywhere' }}>{title()}</h2>
          </Show>
          <Progress progress={progress()} paused={s().state === PrinterState.PAUSED} apart={sources() !== null} />
        </div>
        <Heat status={s()} />
      </div>
      <Alerts codes={s().exceptionCodes} />
      <Show when={s().freshness !== ObservationFreshness.FRESH}>
        <LastUpdated status={s()} />
      </Show>
    </div>
  );
}

/** How far a print is, with only what the printer reports. `apart`: the percentage by its bar, and not among the facts. `large`: the percentage leads. */
export function Progress(props: { progress: PrintProgress | undefined; paused?: boolean; apart?: boolean; large?: boolean }) {
  const p = () => props.progress;
  const facts = () => {
    const now = p();
    if (!now) return [];
    const layers = layer(now);
    return [
      layers && `${words.layerShort} ${layers}`,
      !props.apart && now.percent !== undefined && percent(now.percent),
      now.elapsedSeconds !== undefined && `${duration(now.elapsedSeconds)} ${words.elapsedShort}`,
      now.remainingSeconds !== undefined && `${duration(now.remainingSeconds)} ${words.remainingShort}`,
    ].filter((fact) => typeof fact === 'string' && fact !== '');
  };
  return (
    <div style={{ display: 'flex', 'flex-wrap': 'wrap', 'align-items': 'center', gap: 'var(--void-space-1) var(--void-space-3)', 'font-size': props.large ? 'var(--void-text-md)' : 'var(--void-text-sm)', 'font-variant-numeric': 'tabular-nums' }}>
      <Show when={p()?.percent !== undefined}>
        <Show when={props.apart}>
          <strong style={{ 'font-weight': '600', 'font-size': props.large ? 'var(--void-text-2xl)' : undefined, 'line-height': '1.2' }}>{percent(p()!.percent!)}</strong>
        </Show>
        <void-progress aria-label={words.progress} color={props.paused ? 'warning' : 'info'} prop:value={p()!.percent!} style={{ flex: props.large ? '1 1 8rem' : '0 1 6rem', 'min-inline-size': '4rem', 'max-inline-size': '24rem' }} />
      </Show>
      <Show when={facts().length > 0}>
        <p style={{ 'flex-basis': props.large ? '100%' : undefined, color: 'var(--void-color-text-secondary)' }}>{facts().join(' · ')}</p>
      </Show>
    </div>
  );
}

/** A printer that prints nothing, or can't be reached. */
function Resting(props: { status: PrinterStatus }) {
  const s = () => props.status;
  // What an idle printer still says of a print is of one that is over.
  const progress = () => (s().state === PrinterState.IDLE ? undefined : s().progress);
  const reason = () => (s().link?.phase === LinkPhase.UP ? '' : s().link?.reason);
  return (
    <div style={{ display: 'grid', gap: 'var(--void-space-4)', color: isOffline(s()) ? 'var(--void-color-text-secondary)' : undefined }}>
      <Show when={progress()?.jobName}>
        <h2 style={{ 'font-size': 'var(--void-text-base)', 'font-weight': '600', 'overflow-wrap': 'anywhere' }}>{progress()!.jobName}</h2>
      </Show>
      <Show when={s().state !== PrinterState.COMPLETED}>
        <Progress progress={progress()} />
      </Show>
      <Heat status={s()} />
      <Alerts codes={s().exceptionCodes} />
      <div style={{ ...muted, display: 'grid', gap: 'var(--void-space-1)' }}>
        <Show when={isOffline(s()) && s().freshness === ObservationFreshness.STALE}>
          <p role="note">{words.offlineNotice}</p>
        </Show>
        <Show when={freshnessLabel(s().freshness).text === 'Unavailable'}>
          <p role="note">{words.unavailableNotice}</p>
        </Show>
        <Show when={s().state === PrinterState.IDLE || s().state === PrinterState.COMPLETED}>
          <p role="note">{words.bedNotice}</p>
        </Show>
        <Show when={reason()}>
          <p style={{ 'overflow-wrap': 'anywhere' }}>
            {words.linkReason}: {reason()}
          </p>
        </Show>
        <LastUpdated status={s()} />
      </div>
    </div>
  );
}

function LastUpdated(props: { status: PrinterStatus }) {
  return (
    <Show when={props.status.observedAt}>
      <p style={muted}>
        {words.lastUpdated} {moment(props.status.observedAt)}
      </p>
    </Show>
  );
}

function Alerts(props: { codes: number[] }) {
  return (
    <Show when={props.codes.length > 0}>
      <Notice color="error" quiet>{`${words.alerts}: ${props.codes.join(', ')}`}</Notice>
    </Show>
  );
}

/** The temperatures that the printer reports, and no others. */
function Heat(props: { status: PrinterStatus }) {
  const tiles = () =>
    [
      { name: words.nozzle, reading: props.status.nozzleTemp },
      { name: words.bed, reading: props.status.bedTemp },
      { name: words.chamber, reading: props.status.chamberTemp },
    ].filter((t): t is { name: typeof t.name; reading: TemperatureReading } => t.reading?.currentC !== undefined);
  return (
    <Show when={tiles().length > 0}>
      <div style={{ display: 'flex', 'flex-wrap': 'wrap', gap: 'var(--void-space-3) clamp(var(--void-space-5), 2.5vw, var(--void-space-8))' }}>
        <For each={tiles()} keyed={(t) => t.name}>
          {(tile) => <HeatTile name={tile().name} reading={tile().reading} />}
        </For>
      </div>
    </Show>
  );
}

/** What it is leads; what it should be stands small beside it. */
function HeatTile(props: { name: string; reading: TemperatureReading }) {
  const shown = () => temperature(props.reading);
  return (
    <div data-heat style={{ display: 'grid', 'align-content': 'start', gap: 'var(--void-space-1)' }}>
      <span style={muted}>{props.name}</span>
      <span style={{ display: 'flex', 'align-items': 'baseline', gap: 'var(--void-space-2)', 'line-height': '1.1', 'font-variant-numeric': 'tabular-nums', 'white-space': 'nowrap' }}>
        <strong style={{ 'font-size': 'clamp(var(--void-text-2xl), 2.2vw, var(--void-text-3xl))', 'font-weight': '700', 'letter-spacing': '-0.02em' }}>{shown().current}</strong>
        <Show when={shown().target}>
          <span data-target style={{ ...muted, 'font-weight': '400' }}>{shown().target}</span>
        </Show>
      </span>
    </div>
  );
}
