// The dialogs of the print queue. No status ever says that the bed is clear:
// only a person does, for one start, in ConfirmDialog.
import { ArtifactKind, type Artifact, type ConfirmationChallenge, type PrinterSummary, type PrintJob } from '@workfort/proto';
import { createSignal, For, onCleanup, Show } from 'solid-js';
import { RequestError, type Client, type Waiting } from './client';
import { copy } from './copy';
import { on } from './events';
import { moment } from './format';
import { createFiles, JobNotice, needsDeveloperMode } from './jobs';
import { jobLabel } from './labels';
import { isModel } from './preview';
import { createSeen } from './query';
import { ActionDialog, Button, Fact, Facts, Notice, State } from './ui';

const words = copy.queue;

interface DialogProps {
  client: Client;
  /** Called when an action ended, well or not. */
  onSettled: () => void;
  onClose: () => void;
}

const nameOf = (p: PrinterSummary) => p.displayName || p.printerId;

/** Reads something for a dialog, again when `load` is called, until the dialog closes. */
function createRead<T>(ask: (signal: AbortSignal) => Promise<T>) {
  type Read = { is: 'loading' } | { is: 'failed'; why: unknown } | { is: 'ready'; value: T };
  const [read, setRead] = createSignal<Read>({ is: 'loading' }, { ownedWrite: true });
  const closed = new AbortController();
  onCleanup(() => closed.abort());
  const load = async () => {
    setRead({ is: 'loading' });
    let next: Read;
    try {
      next = { is: 'ready', value: await ask(closed.signal) };
    } catch (why) {
      next = { is: 'failed', why };
    }
    if (!closed.signal.aborted) setRead(next);
  };
  void load();
  const value = () => {
    const now = read();
    return now.is === 'ready' ? now.value : undefined;
  };
  const failure = () => {
    const now = read();
    return now.is === 'failed' ? now : undefined;
  };
  return { loading: () => read().is === 'loading', value, failure, load: () => void load() };
}

const JobName = (props: { children: string }) => (
  <p style={{ 'font-size': 'var(--void-text-lg)', 'font-weight': '600', 'line-height': '1.3', 'overflow-wrap': 'anywhere' }}>{props.children}</p>
);

/** The code of a start that failed for want of Developer Mode. */
const DEVELOPER_MODE_OFF = 'developer_mode_off';

function refusal(why: unknown): string {
  if (!(why instanceof RequestError)) return words.confirmError;
  if (why.code === DEVELOPER_MODE_OFF) return words.confirmDeveloperMode;
  return why.status === 403 ? words.confirmHumanRequired : words.confirmError;
}

/** Does a step of a start. The service says only that the printer is not ready, so the printer's status has to say why. */
async function startStep<T>(client: Client, printer: string, step: () => Promise<T>): Promise<T> {
  try {
    return await step();
  } catch (why) {
    if (why instanceof RequestError && why.code === 'printer_not_ready' && needsDeveloperMode(await client.status(printer).catch(() => undefined))) {
      throw new RequestError(why.status, DEVELOPER_MODE_OFF);
    }
    throw why;
  }
}

/** Asks a person to look at the bed. Each challenge needs its own look, so the box is empty again with every new one. */
export function ConfirmDialog(props: DialogProps & { job: PrintJob; printer: string; onStarted: (job: PrintJob | undefined) => void }) {
  const { client, job } = props;
  const [checked, setChecked] = createSignal(false, { ownedWrite: true });
  const { name } = createFiles(client, () => job);
  const { loading, value, failure, load } = createRead(async (signal): Promise<ConfirmationChallenge> => {
    const c = await startStep(client, job.printerId, () => client.challenge(job.jobId, signal));
    // What is confirmed has to be what is shown.
    if (c.jobId !== job.jobId || c.printerId !== job.printerId || c.printableSha256 !== job.printableSha256 || c.optionsHash !== job.optionsHash) {
      throw new RequestError(409);
    }
    return c;
  });
  const again = () => {
    setChecked(false);
    load();
  };
  return (
    <ActionDialog
      title={words.confirmTitle}
      submit={words.confirmSubmit}
      busy={words.confirmStarting}
      error={refusal}
      disabled={!value() || !checked()}
      run={async () => {
        const challenge = value();
        if (!challenge || !checked()) throw new RequestError(0);
        const { onStarted } = props;
        onStarted(await startStep(client, job.printerId, () => client.confirmStart(challenge)));
      }}
      onRetry={again}
      onSettled={props.onSettled}
      onClose={props.onClose}
    >
      <JobName>{name()}</JobName>
      <Facts>
        <Fact label={words.printerLabel}>{props.printer}</Fact>
        <Fact label={words.bedType}>{job.options?.bedType || copy.missing}</Fact>
      </Facts>
      <Notice color="warning" quiet>{words.confirmWarning}</Notice>
      <Show when={loading()}>
        <p role="status" style={{ color: 'var(--void-color-text-muted)' }}>
          {words.confirmLoading}
        </p>
      </Show>
      <Show when={failure()}>
        {(f) => (
          <Notice color="error" onRetry={again}>
            {refusal(f().why)}
          </Notice>
        )}
      </Show>
      <Show when={value()}>
        <div
          style={{
            padding: 'var(--void-space-4)',
            'border-radius': 'var(--void-control-radius)',
            border: `1px solid ${checked() ? 'var(--void-color-success)' : 'var(--void-color-border-strong)'}`,
            background: checked() ? 'var(--void-color-success-subtle)' : undefined,
          }}
        >
          <void-checkbox color="success" prop:checked={checked()} ref={on<{ checked: boolean }>('void-change', (d) => setChecked(d.checked))}>
            {words.confirmCheckbox}
          </void-checkbox>
        </div>
      </Show>
    </ActionDialog>
  );
}

/** A file to choose. Files often have the same name, so its date is with it. */
const optionText = (file: Artifact) => (file.createdAt ? `${file.filename} · ${moment(file.createdAt, 'short')}` : file.filename);

export function AddDialog(props: DialogProps & { printer: string }) {
  const { client, printer } = props;
  const [printable, setPrintable] = createSignal('', { ownedWrite: true });
  const [bedType, setBedType] = createSignal<string>(words.bedTypePlaceholder, { ownedWrite: true });
  const [bedLeveling, setBedLeveling] = createSignal(false, { ownedWrite: true });
  const [timelapse, setTimelapse] = createSignal(false, { ownedWrite: true });
  let source = '';
  const { loading, value, failure, load } = createRead(async (signal) => {
    const all = await client.allArtifacts(signal);
    // A file of another printer is refused.
    const gcode = all.filter((a) => a.kind === ArtifactKind.GCODE && (!a.printerId || a.printerId === printer));
    if (!signal.aborted) setPrintable(gcode[0]?.artifactId ?? '');
    return { gcode, models: all.filter((a) => a.kind !== ArtifactKind.GCODE && isModel(a)) };
  });
  const typed = on<{ value: string }>('void-input', (d) => setBedType(d.value));
  return (
    <ActionDialog
      title={words.addJobTitle}
      submit={words.addJobSubmit}
      busy={words.addingJob}
      error={words.addJobError}
      disabled={!printable() || !bedType().trim()}
      run={() => client.enqueue(printer, { printable: printable(), source, bedType: bedType().trim(), bedLeveling: bedLeveling(), timelapse: timelapse() })}
      onSettled={props.onSettled}
      onClose={props.onClose}
    >
      <Show when={loading()}>
        <p role="status">{copy.files.loading}</p>
      </Show>
      <Show when={failure()}>
        <Notice color="error" onRetry={load}>
          {copy.files.error}
        </Notice>
      </Show>
      <Show when={value()?.gcode.length === 0}>
        <Notice color="info" quiet>{words.noGcodeFiles}</Notice>
      </Show>
      <Show when={value()?.gcode.length ? value() : undefined}>
        {(files) => (
          <void-stack>
            <void-field label={words.selectPrintable}>
              <void-select ref={on<{ value: string }>('void-change', (d) => setPrintable(d.value))}>
                <select>
                  <For each={files().gcode}>{(a) => <option value={a.artifactId}>{optionText(a)}</option>}</For>
                </select>
              </void-select>
            </void-field>
            <void-field label={words.selectSource}>
              <void-select ref={on<{ value: string }>('void-change', (d) => void (source = d.value))}>
                <select>
                  <option value="">{words.noSource}</option>
                  <For each={files().models}>{(a) => <option value={a.artifactId}>{optionText(a)}</option>}</For>
                </select>
              </void-select>
            </void-field>
            <void-field label={words.bedType}>
              <void-input prop:value={bedType()} placeholder={words.bedTypePlaceholder} ref={typed} />
            </void-field>
            <void-switch block prop:checked={bedLeveling()} ref={on<{ checked: boolean }>('void-change', (d) => setBedLeveling(d.checked))}>
              {words.bedLeveling}
            </void-switch>
            <void-switch block prop:checked={timelapse()} ref={on<{ checked: boolean }>('void-change', (d) => setTimelapse(d.checked))}>
              {words.timelapse}
            </void-switch>
          </void-stack>
        )}
      </Show>
    </ActionDialog>
  );
}

export function ReorderDialog(props: DialogProps & { printer: string }) {
  const { client, printer } = props;
  const [order, setOrder] = createSignal<PrintJob[]>([], { ownedWrite: true });
  const { loading, value, failure, load } = createRead(async (signal): Promise<Waiting> => {
    const waiting = await client.waiting(printer, signal);
    if (!signal.aborted) setOrder(waiting.jobs);
    return waiting;
  });
  const move = (from: number, by: number) => {
    const next = [...order()];
    const [job] = next.splice(from, 1);
    next.splice(from + by, 0, job!);
    setOrder(next);
  };
  return (
    <ActionDialog
      title={words.reorderTitle}
      submit={words.reorderSave}
      busy={words.reordering}
      error={words.reorderError}
      disabled={!value() || order().length < 2}
      run={() => client.reorder(printer, value()!.version, order().map((j) => j.jobId))}
      // The queue most likely changed, and then only its new state can be ordered.
      onRetry={load}
      onSettled={props.onSettled}
      onClose={props.onClose}
    >
      <Show when={loading()}>
        <p role="status">{words.loading}</p>
      </Show>
      <Show when={failure()}>
        <Notice color="error" onRetry={load}>
          {words.error}
        </Notice>
      </Show>
      <Show when={value()}>
        <ol style={{ display: 'grid', gap: 'var(--void-space-2)', 'list-style': 'none', margin: '0', padding: '0' }}>
          <For each={order()} keyed={(j: PrintJob) => j.jobId}>
            {(job, i) => <OrderRow client={client} job={job()} place={i()} last={i() === order().length - 1} onMove={(by) => move(i(), by)} />}
          </For>
        </ol>
      </Show>
    </ActionDialog>
  );
}

function OrderRow(props: { client: Client; job: PrintJob; place: number; last: boolean; onMove: (by: number) => void }) {
  // A queue may be long: only the names in sight are asked for.
  const { seen, watch } = createSeen();
  const { name } = createFiles(props.client, () => props.job, seen);
  let row!: HTMLLIElement;
  const move = (by: number) => {
    props.onMove(by);
    // Moving the row takes the focus from its button, which may now be at its end.
    setTimeout(() => {
      const buttons = [...row.querySelectorAll<HTMLElement & { disabled: boolean }>('[data-move]')].filter((b) => !b.disabled);
      (buttons.find((b) => b.dataset.move === String(by)) ?? buttons[0])?.focus();
    });
  };
  const Move = (p: { by: number; label: string; off: boolean; children: string }) => (
    <void-button
      size="sm"
      variant="outline"
      data-move={p.by}
      aria-label={`${p.label} ${name()}`}
      prop:disabled={p.off}
      ref={on('void-click', () => {
        if (!p.off) move(p.by);
      })}
    >
      {p.children}
    </void-button>
  );
  return (
    <li
      ref={(el: HTMLLIElement) => {
        row = el;
        watch(el);
      }}
      style={{ display: 'flex', 'align-items': 'center', gap: 'var(--void-space-3)', padding: 'var(--void-space-3)', 'border-radius': 'var(--void-control-radius)', background: 'var(--void-color-bg-hover)' }}
    >
      <span style={{ 'min-inline-size': '1.5rem', color: 'var(--void-color-text-muted)', 'font-variant-numeric': 'tabular-nums' }}>{props.place + 1}</span>
      <span style={{ flex: '1 1 0', 'min-inline-size': '0', 'font-weight': '500', 'overflow-wrap': 'anywhere' }}>{name()}</span>
      <void-actions style={{ 'flex-wrap': 'nowrap' }}>
        <Move by={-1} label={words.moveUp} off={props.place === 0}>
          ↑
        </Move>
        <Move by={1} label={words.moveDown} off={props.last}>
          ↓
        </Move>
      </void-actions>
    </li>
  );
}

export function CancelDialog(props: DialogProps & { job: PrintJob }) {
  const { client, job } = props;
  const { name } = createFiles(client, () => job);
  return (
    <ActionDialog
      size="sm"
      title={words.cancelJobTitle}
      description={words.cancelJobConfirm}
      submit={words.cancelJobSubmit}
      busy={words.cancelling}
      error={words.controlError}
      color="error"
      dismiss={copy.files.close}
      run={() => client.cancel(job.jobId)}
      onSettled={props.onSettled}
      onClose={props.onClose}
    >
      <JobName>{name()}</JobName>
    </ActionDialog>
  );
}

export function ReconcileDialog(props: DialogProps & { job: PrintJob }) {
  const { client, job } = props;
  const { name } = createFiles(client, () => job);
  const [found, setFound] = createSignal('', { ownedWrite: true });
  let note = '';
  return (
    <ActionDialog
      title={words.reconcileTitle}
      description={words.reconcileBody}
      submit={words.reconcileSubmit}
      busy={words.reconciling}
      error={words.reconcileError}
      disabled={!found()}
      run={() => client.reconcile(job, found() === 'running', note.trim())}
      onSettled={props.onSettled}
      onClose={props.onClose}
    >
      <JobName>{name()}</JobName>
      <void-radio-group aria-label={words.reconcileTitle} ref={on<{ value: string }>('void-change', (d) => setFound(d.value))}>
        <void-radio value="running">{words.reconcileRunning}</void-radio>
        <void-radio value="not-running">{words.reconcileNotRunning}</void-radio>
      </void-radio-group>
      <void-field label={words.reconcileNote}>
        {/* The service takes 2000 bytes, and a character has up to three of them for each unit that is counted here. */}
        <void-textarea rows={2} maxlength={666} ref={on<{ value: string }>('void-input', (d) => void (note = d.value))} />
      </void-field>
    </ActionDialog>
  );
}

export function StopDialog(props: DialogProps & { printer: PrinterSummary }) {
  const { client, printer } = props;
  return (
    <ActionDialog
      size="sm"
      title={words.emergencyStopTitle}
      description={words.emergencyStopConfirm}
      submit={words.emergencyStopSubmit}
      busy={words.emergencyStopping}
      error={words.emergencyStopError}
      color="error"
      run={() => client.emergencyStop(printer.printerId)}
      onSettled={props.onSettled}
      onClose={props.onClose}
    >
      <JobName>{nameOf(printer)}</JobName>
    </ActionDialog>
  );
}

export function JobDialog(props: { client: Client; id: string; onClose: () => void }) {
  const { loading, value: job, failure, load } = createRead((signal) => props.client.job(props.id, signal));
  const { name, source } = createFiles(props.client, job);
  // Left out is not off: the printer then keeps its own setting.
  const onOff = (value: boolean | undefined) => (value === undefined ? copy.missing : value ? words.on : words.off);
  return (
    <void-dialog prop:open={true} ref={on('void-close', () => props.onClose())}>
      <void-dialog-title>{words.detailsTitle}</void-dialog-title>
      <void-dialog-description style={{ 'overflow-wrap': 'anywhere' }}>{props.id}</void-dialog-description>
      <void-dialog-body>
        <Show when={loading()}>
          <p role="status">{words.detailsLoading}</p>
        </Show>
        <Show when={failure()}>
          <Notice color="error" onRetry={load}>
            {words.detailsError}
          </Notice>
        </Show>
        <Show when={job()}>
          {(j) => (
            <void-stack>
              <div>
                <State label={jobLabel(j().status)} />
              </div>
              <JobNotice status={j().status} />
              <Fact label={words.printableFile}>{name()}</Fact>
              <Fact label={words.sourceFile}>{source()?.filename || j().sourceArtifactId || copy.missing}</Fact>
              <Facts>
                <Fact label={words.position}>{j().position > 0 ? String(j().position) : copy.missing}</Fact>
                <Fact label={words.bedType}>{j().options?.bedType || copy.missing}</Fact>
                <Fact label={words.bedLeveling}>{j().options?.bedLeveling ? words.yes : words.no}</Fact>
                <Fact label={words.timelapse}>{onOff(j().options?.timelapse)}</Fact>
                <Fact label={words.autoRefill}>{onOff(j().options?.autoRefill)}</Fact>
                <Fact label={words.createdBy}>{j().createdBy || copy.missing}</Fact>
                <Fact label={words.createdAt}>{moment(j().createdAt)}</Fact>
                <Fact label={words.updatedAt}>{moment(j().updatedAt)}</Fact>
              </Facts>
            </void-stack>
          )}
        </Show>
      </void-dialog-body>
      <void-dialog-actions>
        <Button onPress={() => props.onClose()}>{copy.files.close}</Button>
      </void-dialog-actions>
    </void-dialog>
  );
}
