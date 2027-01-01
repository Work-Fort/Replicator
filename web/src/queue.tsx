// The print queue of a printer: what it works on now, what waits and what
// ended, each with a picture of its model. A print starts only through ConfirmDialog.
import { JobStatus, PrinterState, type Artifact, type PrinterStatus, type PrinterSummary, type PrintJob } from '@workfort/proto';
import type { JSX } from '@solidjs/web';
import { createEffect, createSignal, For, onCleanup, Show, untrack } from 'solid-js';
import { isWaiting, type Client } from './client';
import { copy } from './copy';
import { moment } from './format';
import { createFiles, JobNotice, needsDeveloperMode } from './jobs';
import { jobLabel } from './labels';
import { Preview } from './preview';
import { Progress } from './progress';
import { createList, createQuery, createSeen } from './query';
import { AddDialog, CancelDialog, ConfirmDialog, JobDialog, ReconcileDialog, ReorderDialog, StopDialog } from './queue-dialogs';
import { Thumbnail, type Stills } from './thumbnail';
import { Button, ListView, Menu, Notice, PrinterSelect, State, type MenuItem } from './ui';

const words = copy.queue;
const NO_PRINTERS = { ...words, emptyHeading: words.noPrintersHeading, emptyBody: words.noPrintersBody };
/** How often the queue is read again while it is in view. */
export const QUEUE_POLL = 5_000;

/** The dialog that is open, and what it is about. */
type Open =
  | { is: 'add' | 'reorder' | 'stop'; printer: PrinterSummary }
  | { is: 'details' | 'confirm' | 'cancel' | 'reconcile'; job: PrintJob }
  | { is: 'preview'; file: Artifact };

const ENDED = [JobStatus.COMPLETED, JobStatus.FAILED, JobStatus.CANCELLED];
/** A job that ended has no place in the queue. */
const hasEnded = (job: PrintJob) => job.position <= 0 || ENDED.includes(job.status);

export function Queue(props: { client: Client; stills: Stills }) {
  const [printers, setPrinters] = createSignal<PrinterSummary[]>([], { ownedWrite: true });
  const [chosen, setChosen] = createSignal('', { ownedWrite: true });
  const [open, setOpen] = createSignal<Open | undefined>(undefined, { ownedWrite: true });
  let printer = '';
  const choose = (id: string) => {
    printer = id;
    setChosen(id);
  };
  const list = createList<PrintJob>(
    (j) => j.jobId,
    async (token, signal) => {
      if (!token) {
        // Read each time, as the chosen printer may be gone.
        const all = await props.client.allPrinters(signal);
        signal.throwIfAborted();
        setPrinters(all);
        if (!all.some((p) => p.printerId === printer)) choose(all[0]?.printerId ?? '');
      }
      return printer ? props.client.jobs(printer, token, signal) : { items: [], next: '' };
    },
  );
  const change = (id: string) => {
    choose(id);
    list.restart();
  };
  // A print goes on by itself. A list that failed waits for the user, who was told so.
  const timer = setInterval(() => {
    const { loading, failed } = list.state();
    if (!loading && !failed && document.visibilityState !== 'hidden') list.poll();
  }, QUEUE_POLL);
  onCleanup(() => clearInterval(timer));

  const current = () => printers().find((p) => p.printerId === chosen());
  const items = () => list.state().items ?? [];
  const queued = () => items().filter((j) => !hasEnded(j));
  // The service gives the queue in its order, so its head is the first.
  const head = () => queued().slice(0, 1);
  const next = () => queued().slice(1);
  const ended = () => items().filter(hasEnded);
  // The printer answers a start after the dialog is closed. One that it refused
  // ends the job or puts it back in the queue, without the reason.
  const [started, setStarted] = createSignal<PrintJob | undefined>(undefined, { ownedWrite: true });
  const outcome = () => {
    const before = started();
    // A list from before the start says nothing about it.
    return before && items().find((j) => j.jobId === before.jobId && j.queueVersion >= before.queueVersion);
  };
  const didNotStart = () => {
    const job = outcome();
    return job?.status === JobStatus.FAILED || job?.status === JobStatus.QUEUED ? job : undefined;
  };
  createEffect(
    () => outcome()?.status,
    (status) => {
      // It did start: how it ends is another matter.
      if (status === JobStatus.PRINTING || status === JobStatus.PAUSED) setStarted(undefined);
    },
  );
  const { answer: starter } = createQuery(
    () => didNotStart()?.printerId,
    (signal) => props.client.status(started()!.printerId, signal),
    QUEUE_POLL,
  );
  const refused = () => (needsDeveloperMode(starter().data) ? didNotStart()?.jobId : undefined);
  const close = () => setOpen(undefined);
  const forPrinter = (is: Open['is']) => {
    const now = open();
    return now?.is === is && 'printer' in now ? now.printer : undefined;
  };
  const forJob = (is: Open['is']) => {
    const now = open();
    return now?.is === is && 'job' in now ? now.job : undefined;
  };
  const shown = () => {
    const now = open();
    return now?.is === 'preview' ? now.file : undefined;
  };
  const common = { client: props.client, onSettled: list.refresh, onClose: close };

  return (
    <void-section>
      <void-section-head>
        <h2>{words.heading}</h2>
        <void-actions>
          <Show when={printers().length > 0}>
            <PrinterSelect printers={printers()} chosen={chosen()} onChoose={change} />
          </Show>
          <Show when={current()} fallback={<Button onPress={list.refresh}>{words.refresh}</Button>}>
            {(p) => (
              <>
                <Button variant="filled" onPress={() => setOpen({ is: 'add', printer: p() })}>
                  {words.addJob}
                </Button>
                <Button color="error" onPress={() => setOpen({ is: 'stop', printer: p() })}>
                  {words.emergencyStop}
                </Button>
                <Menu
                  of={words.heading}
                  items={[
                    { text: words.refresh, onSelect: list.refresh },
                    { text: words.reorder, onSelect: () => setOpen({ is: 'reorder', printer: p() }), disabled: queued().filter(isWaiting).length < 2 },
                  ]}
                />
              </>
            )}
          </Show>
        </void-actions>
      </void-section-head>
      <ListView list={list} words={printers().length > 0 ? words : NO_PRINTERS}>
        <div style={{ display: 'grid', gap: 'var(--void-space-8)', 'min-inline-size': '0', 'padding-block-start': 'var(--void-space-4)' }}>
          <Show when={head().length > 0}>
            <Group title={words.activeSection}>
              <For each={head()} keyed={(j: PrintJob) => j.jobId}>
                {(job) => <Head client={props.client} stills={props.stills} job={job()} refused={refused()} onOpen={setOpen} onChanged={list.refresh} />}
              </For>
            </Group>
          </Show>
          <Show when={next().length > 0}>
            <Group title={words.waitingSection}>
              <Rows jobs={next()} refused={refused()} client={props.client} stills={props.stills} onOpen={setOpen} />
            </Group>
          </Show>
          <Show when={ended().length > 0}>
            <Group title={words.historySection}>
              <Rows jobs={ended()} refused={refused()} client={props.client} stills={props.stills} onOpen={setOpen} />
            </Group>
          </Show>
        </div>
      </ListView>

      <Show when={forPrinter('add')} keyed>
        {(p) => <AddDialog {...common} printer={p.printerId} />}
      </Show>
      <Show when={forPrinter('reorder')} keyed>
        {(p) => <ReorderDialog {...common} printer={p.printerId} />}
      </Show>
      <Show when={forPrinter('stop')} keyed>
        {(p) => <StopDialog {...common} printer={p} />}
      </Show>
      <Show when={forJob('confirm')} keyed>
        {(job) => <ConfirmDialog {...common} job={job} onStarted={setStarted} printer={printers().find((p) => p.printerId === job.printerId)?.displayName || job.printerId} />}
      </Show>
      <Show when={forJob('cancel')} keyed>
        {(job) => <CancelDialog {...common} job={job} />}
      </Show>
      <Show when={forJob('reconcile')} keyed>
        {(job) => <ReconcileDialog {...common} job={job} />}
      </Show>
      <Show when={forJob('details')} keyed>
        {(job) => <JobDialog client={props.client} id={job.jobId} onClose={close} />}
      </Show>
      <Show when={shown()} keyed>
        {(file) => <Preview client={props.client} file={file} onClose={close} />}
      </Show>
    </void-section>
  );
}

function Group(props: { title: string; children: JSX.Element }) {
  return (
    <section aria-label={props.title} style={{ display: 'grid', gap: 'var(--void-space-3)', 'min-inline-size': '0' }}>
      <h3 style={{ 'font-size': 'var(--void-text-md)', 'font-weight': '600', color: 'var(--void-color-text-secondary)' }}>{props.title}</h3>
      {props.children}
    </section>
  );
}

const isActive = (job: PrintJob) => job.status === JobStatus.PRINTING || job.status === JobStatus.PAUSED;
const isPrinting = (s: PrinterStatus | undefined) => s?.state === PrinterState.PRINTING || s?.state === PrinterState.PAUSED;

/** What every job of the queue shows: its model on the plate, and beside it what it is. */
function JobBody(props: {
  client: Client;
  stills: Stills;
  job: PrintJob;
  files: ReturnType<typeof createFiles>;
  seen: boolean;
  /** The head of the queue is larger, and its picture stands above the rest on a phone. */
  lead?: boolean;
  /** At the end of the line. */
  menu?: JSX.Element;
  children?: JSX.Element;
}) {
  const job = () => props.job;
  const over = () => hasEnded(job());
  const facts = () => [
    `${words.bedType}: ${job().options?.bedType || copy.missing}`,
    `${words.createdBy}: ${job().createdBy || copy.missing}`,
    moment(over() ? job().updatedAt : job().createdAt, 'short'),
  ];
  return (
    <div style={{ display: 'flex', 'flex-wrap': props.lead ? 'wrap' : 'nowrap', 'align-items': props.lead ? 'center' : 'flex-start', gap: 'var(--void-space-4) clamp(var(--void-space-4), 2.5vw, var(--void-space-8))', 'min-inline-size': '0' }}>
      <div style={{ position: 'relative', flex: props.lead ? '0 1 26rem' : '0 0 clamp(7.5rem, 20vw, 14rem)', 'min-inline-size': '0' }}>
        <Thumbnail client={props.client} stills={props.stills} file={props.files.model()} seen={props.seen} />
        <Show when={!over()}>
          <span
            data-place
            style={{
              position: 'absolute',
              'inset-block-start': 'var(--void-space-2)',
              'inset-inline-start': 'var(--void-space-2)',
              'min-inline-size': '1.75rem',
              padding: '0 var(--void-space-2)',
              'line-height': '1.75rem',
              'text-align': 'center',
              'font-size': 'var(--void-text-sm)',
              'font-weight': '600',
              'font-variant-numeric': 'tabular-nums',
              'border-radius': 'var(--void-control-radius)',
              background: 'var(--void-color-bg)',
            }}
          >
            {job().position}
          </span>
        </Show>
      </div>
      <div style={{ flex: props.lead ? '1 1 18rem' : '1 1 0', 'align-self': 'center', 'min-inline-size': '0', display: 'grid', gap: props.lead ? 'var(--void-space-5)' : 'var(--void-space-2)' }}>
        <div style={{ display: 'flex', 'align-items': 'flex-start', gap: 'var(--void-space-3)' }}>
          <div style={{ flex: '1 1 0', 'min-inline-size': '0', display: 'flex', 'flex-wrap': 'wrap', 'align-items': 'center', gap: 'var(--void-space-2) var(--void-space-3)' }}>
            <h4 data-name style={{ 'font-size': props.lead ? 'clamp(var(--void-text-2xl), 2.4vw, var(--void-text-3xl))' : 'clamp(var(--void-text-md), 1.5vw, var(--void-text-xl))', 'font-weight': '600', 'line-height': '1.25', 'overflow-wrap': 'anywhere' }}>
              {props.files.name()}
            </h4>
            <State label={jobLabel(job().status)} />
          </div>
          {props.menu}
        </div>
        {/* A fact is never cut in two where the line can break between facts. */}
        <p style={{ display: 'flex', 'flex-wrap': 'wrap', gap: 'var(--void-space-1) var(--void-space-4)', color: props.lead ? 'var(--void-color-text-secondary)' : 'var(--void-color-text-muted)', 'font-size': props.lead ? 'var(--void-text-md)' : 'var(--void-text-base)', 'overflow-wrap': 'anywhere' }}>
          <For each={facts()}>{(fact) => <span style={{ 'min-inline-size': '0' }}>{fact}</span>}</For>
        </p>
        {props.children}
      </div>
    </div>
  );
}

/** The head of the queue, with how far it is and what a person can do. */
function Head(props: { client: Client; stills: Stills; job: PrintJob; refused: string | undefined; onOpen: (what: Open) => void; onChanged: () => void }) {
  const job = () => props.job;
  const { seen, watch } = createSeen();
  const files = createFiles(props.client, job);
  const { name, model } = files;
  // A job stays with its printer.
  const printer = untrack(() => job().printerId);
  const { answer } = createQuery(
    () => (isActive(job()) ? printer : undefined),
    (signal) => props.client.status(printer, signal),
    QUEUE_POLL,
  );
  // What the printer reports is about this job only while both say that it prints.
  const progress = () => (isActive(job()) && isPrinting(answer().data) ? answer().data!.progress : undefined);
  const [busy, setBusy] = createSignal(false, { ownedWrite: true });
  const [failed, setFailed] = createSignal(false, { ownedWrite: true });
  let running = false;
  let gone = false;
  onCleanup(() => {
    gone = true;
  });
  const control = async (work: () => Promise<void>) => {
    if (running) return;
    running = true;
    setBusy(true);
    setFailed(false);
    try {
      await work();
    } catch {
      if (!gone) setFailed(true);
    } finally {
      running = false;
      if (!gone) {
        setBusy(false);
        props.onChanged();
      }
    }
  };
  const menu = (): MenuItem[] => [
    ...(model() ? [{ text: copy.files.preview, onSelect: () => props.onOpen({ is: 'preview', file: model()! }) }] : []),
    { text: words.details, onSelect: () => props.onOpen({ is: 'details', job: job() }) },
  ];
  const status = () => job().status;
  return (
    <div ref={watch} data-job={job().jobId} style={{ 'min-inline-size': '0' }}>
      <JobBody client={props.client} stills={props.stills} job={job()} files={files} seen={seen()} lead>
        <Show when={progress()}>
          <Progress progress={progress()} paused={status() === JobStatus.PAUSED} apart large />
        </Show>
        <JobNotice status={status()} refused={props.refused === job().jobId} />
        <Show when={failed()}>
          <Notice color="error">{words.controlError}</Notice>
        </Show>
        <void-actions>
          <Show when={isWaiting(job())}>
            <Button variant="filled" onPress={() => props.onOpen({ is: 'confirm', job: job() })}>
              {words.confirmStart}
            </Button>
          </Show>
          <Show when={status() === JobStatus.PRINTING}>
            <Button variant="filled" disabled={busy()} onPress={() => void control(() => props.client.pause(job().jobId))}>
              {busy() ? words.pausing : words.pause}
            </Button>
          </Show>
          <Show when={status() === JobStatus.PAUSED}>
            {/* Without a pause to name, the service is known to refuse. */}
            <Button variant="filled" disabled={busy() || !job().pause} onPress={() => void control(() => props.client.resume(job()))}>
              {busy() ? words.resuming : words.resume}
            </Button>
          </Show>
          <Show when={status() === JobStatus.DISPATCH_UNKNOWN}>
            <Button variant="filled" onPress={() => props.onOpen({ is: 'reconcile', job: job() })}>
              {words.reconcile}
            </Button>
          </Show>
          <Show when={isWaiting(job()) || isActive(job())}>
            <Button onPress={() => props.onOpen({ is: 'cancel', job: job() })}>{words.cancelJob}</Button>
          </Show>
          <Menu of={name()} items={menu()} />
        </void-actions>
      </JobBody>
    </div>
  );
}

/** `refused` is the job whose start the printer refused for want of Developer Mode. */
function Rows(props: { client: Client; stills: Stills; jobs: PrintJob[]; refused: string | undefined; onOpen: (what: Open) => void }) {
  return (
    <ul style={{ 'list-style': 'none', margin: '0', padding: '0' }}>
      <For each={props.jobs} keyed={(j: PrintJob) => j.jobId}>
        {(job) => <Row client={props.client} stills={props.stills} job={job()} refused={props.refused === job().jobId} onOpen={props.onOpen} />}
      </For>
    </ul>
  );
}

function Row(props: { client: Client; stills: Stills; job: PrintJob; refused: boolean; onOpen: (what: Open) => void }) {
  const job = () => props.job;
  // Only the files of jobs in sight are asked for.
  const { seen, watch } = createSeen();
  const files = createFiles(props.client, job, seen);
  const { name, model } = files;
  const menu = (): MenuItem[] => [
    ...(model() ? [{ text: copy.files.preview, onSelect: () => props.onOpen({ is: 'preview', file: model()! }) }] : []),
    { text: words.details, onSelect: () => props.onOpen({ is: 'details', job: job() }) },
    ...(isWaiting(job()) ? [{ text: words.cancelJob, onSelect: () => props.onOpen({ is: 'cancel', job: job() }), destructive: true }] : []),
  ];
  return (
    <li ref={watch} data-job={job().jobId} style={{ 'padding-block': 'var(--void-space-4)', 'border-block-start': '1px solid var(--void-color-border)' }}>
      <JobBody client={props.client} stills={props.stills} job={job()} files={files} seen={seen()} menu={<Menu size="sm" of={name()} items={menu()} />}>
        <JobNotice status={job().status} refused={props.refused} />
      </JobBody>
    </li>
  );
}
