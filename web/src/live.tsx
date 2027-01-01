// What a printer is making, with its print as large as the page allows. It
// shows what Replicator last heard, and has no control of a printer.
import { JobStatus, ObservationFreshness, PrinterState, type Artifact, type PrinterStatus, type PrintJob, type TemperatureReading } from '@workfort/proto';
import { createEffect, createSignal, For, onCleanup, Show, untrack } from 'solid-js';
import type { Client } from './client';
import { copy } from './copy';
import { degrees, moment } from './format';
import { isModel } from './preview';
import { Progress } from './progress';
import { createQuery } from './query';
import { Stage } from './stage';
import { Alerts } from './ui';

const words = copy.live;
/** How often the status of a printer in sight is read. */
export const POLL = 10_000;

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
export function createSources(client: Client, printer: string, key: () => string | undefined) {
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

/** The print as large as the page allows. `sources` is from `createSources`. */
export function Live(props: { client: Client; status: PrinterStatus; sources: Artifact[] | null | undefined }) {
  const s = () => props.status;
  const progress = () => s().progress;
  const sources = () => props.sources;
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
          <Progress progress={progress()} paused={s().state === PrinterState.PAUSED} apart={sources() !== null} exact />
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

const muted = { color: 'var(--void-color-text-muted)', 'font-size': 'var(--void-text-sm)' };

function LastUpdated(props: { status: PrinterStatus }) {
  return (
    <Show when={props.status.observedAt}>
      <p style={muted}>
        {words.lastUpdated} {moment(props.status.observedAt)}
      </p>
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
  const current = () => degrees(props.reading.currentC ?? 0);
  /** None for a heater that is off, or one that is as hot as it should be. */
  const target = () => {
    const { targetC } = props.reading;
    return targetC && degrees(targetC) !== current() ? degrees(targetC) : undefined;
  };
  return (
    <div data-heat style={{ display: 'grid', 'align-content': 'start', gap: 'var(--void-space-1)' }}>
      <span style={muted}>{props.name}</span>
      <span style={{ display: 'flex', 'align-items': 'baseline', gap: 'var(--void-space-2)', 'line-height': '1.1', 'font-variant-numeric': 'tabular-nums', 'white-space': 'nowrap' }}>
        <strong style={{ 'font-size': 'clamp(var(--void-text-2xl), 2.2vw, var(--void-text-3xl))', 'font-weight': '700', 'letter-spacing': '-0.02em' }}>{current()}</strong>
        <Show when={target()}>
          <span data-target style={{ ...muted, 'font-weight': '400' }}>{target()}</span>
        </Show>
      </span>
    </div>
  );
}
