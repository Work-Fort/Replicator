// The dialogs that store, describe and delete a file.
import { ArtifactKind, type Artifact, type PrinterSummary } from '@workfort/proto';
import { createSignal, For, onCleanup, Show } from 'solid-js';
import type { Client } from './client';
import { copy } from './copy';
import { on } from './events';
import { bytes, moment } from './format';
import { kindLabel } from './labels';
import { Button, Field, Notice } from './ui';

const words = copy.files;

const KINDS = [
  ArtifactKind.MODEL_STL,
  ArtifactKind.MODEL_3MF,
  ArtifactKind.MODEL_STEP,
  ArtifactKind.GCODE,
  ArtifactKind.TIMELAPSE,
  ArtifactKind.SNAPSHOT,
];

/** What a file most likely is, by its name. The user has the last word. */
function kindOf(filename: string): ArtifactKind | undefined {
  switch (/\.([^.]+)$/.exec(filename)?.[1]?.toLowerCase()) {
    case 'stl':
      return ArtifactKind.MODEL_STL;
    case '3mf':
      return ArtifactKind.MODEL_3MF;
    case 'step':
    case 'stp':
      return ArtifactKind.MODEL_STEP;
    case 'gcode':
      return ArtifactKind.GCODE;
    case 'mp4':
      return ArtifactKind.TIMELAPSE;
    case 'png':
    case 'jpg':
    case 'jpeg':
      return ArtifactKind.SNAPSHOT;
    default:
      return undefined;
  }
}

export function UploadDialog(props: { client: Client; onClose: () => void; onDone: () => void }) {
  const [file, setFile] = createSignal<File | undefined>(undefined, { ownedWrite: true });
  const [kind, setKind] = createSignal<ArtifactKind>(ArtifactKind.MODEL_STL, { ownedWrite: true });
  const [printers, setPrinters] = createSignal<PrinterSummary[]>([], { ownedWrite: true });
  const [state, setState] = createSignal<'ready' | 'busy' | 'failed'>('ready', { ownedWrite: true });
  const [unlisted, setUnlisted] = createSignal(false, { ownedWrite: true });
  let printer = '';
  // Closing the dialog also stops an upload.
  const closed = new AbortController();
  onCleanup(() => closed.abort());

  const listPrinters = async () => {
    setUnlisted(false);
    try {
      const all = await props.client.allPrinters(closed.signal);
      if (!closed.signal.aborted) setPrinters(all);
    } catch {
      if (!closed.signal.aborted) setUnlisted(true);
    }
  };
  void listPrinters();

  const upload = async () => {
    const chosen = file();
    if (!chosen) return;
    setState('busy');
    try {
      await props.client.upload({ file: chosen, kind: kind(), printer }, closed.signal);
      if (!closed.signal.aborted) props.onDone();
    } catch {
      if (!closed.signal.aborted) setState('failed');
    }
  };
  const choose = on<{ files: File[] }>('void-change', ({ files }) => {
    setFile(files[0]);
    const likely = files[0] && kindOf(files[0].name);
    if (likely !== undefined) setKind(likely);
  });
  return (
    <void-dialog prop:open={true} ref={on('void-close', () => props.onClose())}>
      <void-dialog-title>{words.uploadTitle}</void-dialog-title>
      <void-dialog-body>
        <void-stack>
          <void-field label={words.uploadFile}>
            <void-file-upload prop:disabled={state() === 'busy'} ref={choose} />
          </void-field>
          <void-field label={words.uploadKind}>
            <void-select ref={on<{ value: string }>('void-change', ({ value }) => setKind(Number(value)))}>
              <select disabled={state() === 'busy'}>
                <For each={KINDS}>
                  {(k) => (
                    <option value={String(k)} selected={kind() === k}>
                      {kindLabel(k)}
                    </option>
                  )}
                </For>
              </select>
            </void-select>
          </void-field>
          <void-field label={words.uploadPrinter}>
            <void-select ref={on<{ value: string }>('void-change', ({ value }) => void (printer = value))}>
              <select disabled={state() === 'busy'}>
                <option value="">{words.uploadNoPrinter}</option>
                <For each={printers()}>{(p) => <option value={p.printerId}>{p.displayName || p.printerId}</option>}</For>
              </select>
            </void-select>
          </void-field>
          <Show when={unlisted()}>
            <Notice color="error" onRetry={() => void listPrinters()}>
              {copy.printers.error}
            </Notice>
          </Show>
          <Show when={state() === 'failed'}>
            <Notice color="error">{words.uploadError}</Notice>
          </Show>
        </void-stack>
      </void-dialog-body>
      <void-dialog-actions>
        <Button onPress={() => props.onClose()}>{copy.cancel}</Button>
        <Button variant="filled" disabled={!file() || state() === 'busy'} onPress={() => void upload()}>
          {state() === 'busy' ? words.uploading : words.uploadSubmit}
        </Button>
      </void-dialog-actions>
    </void-dialog>
  );
}

export function DetailsDialog(props: { client: Client; file: Artifact; printer: string; onClose: () => void }) {
  const [read, setRead] = createSignal<Artifact | 'loading' | 'failed'>('loading', { ownedWrite: true });
  const closed = new AbortController();
  onCleanup(() => closed.abort());
  const load = async () => {
    setRead('loading');
    try {
      const file = await props.client.artifact(props.file.artifactId, closed.signal);
      if (!closed.signal.aborted) setRead(file);
    } catch {
      if (!closed.signal.aborted) setRead('failed');
    }
  };
  void load();
  const file = () => {
    const now = read();
    return typeof now === 'string' ? undefined : now;
  };
  return (
    <void-dialog prop:open={true} ref={on('void-close', () => props.onClose())}>
      <void-dialog-title>{words.detailsTitle}</void-dialog-title>
      <void-dialog-description style={{ 'overflow-wrap': 'anywhere' }}>{props.file.filename}</void-dialog-description>
      <void-dialog-body>
        <Show when={read() === 'loading'}>
          <p role="status">{words.detailsLoading}</p>
        </Show>
        <Show when={read() === 'failed'}>
          <Notice color="error" onRetry={() => void load()}>
            {words.detailsError}
          </Notice>
        </Show>
        <Show when={file()}>
          {(f) => (
            <void-description-list justify="start" style={{ 'overflow-wrap': 'anywhere' }}>
              <dl>
                <Field label={words.type}>{kindLabel(f().kind)}</Field>
                <Field label={words.size}>{bytes(f().sizeBytes)}</Field>
                <Field label={words.uploaded}>{moment(f().createdAt)}</Field>
                <Field label={words.uploadedBy}>{f().createdBy || copy.missing}</Field>
                <Field label={words.printer}>{props.printer}</Field>
                <Field label={words.contentType}>{f().contentType || copy.missing}</Field>
                <Field label={words.version}>{f().version || copy.missing}</Field>
                <Field label={words.sha256}>{f().sha256 || copy.missing}</Field>
              </dl>
            </void-description-list>
          )}
        </Show>
      </void-dialog-body>
      <void-dialog-actions>
        <Button onPress={() => props.onClose()}>{words.close}</Button>
      </void-dialog-actions>
    </void-dialog>
  );
}

export function DeleteDialog(props: { client: Client; file: Artifact; onClose: () => void; onDone: () => void }) {
  const [state, setState] = createSignal<'ready' | 'busy' | 'failed'>('ready', { ownedWrite: true });
  let gone = false;
  onCleanup(() => {
    gone = true;
  });
  const remove = async () => {
    setState('busy');
    try {
      await props.client.deleteArtifact(props.file.artifactId);
      // Also when the dialog was closed meanwhile: the file is gone from the list.
      props.onDone();
    } catch {
      if (!gone) setState('failed');
    }
  };
  return (
    <void-dialog size="sm" prop:open={true} ref={on('void-close', () => props.onClose())}>
      <void-dialog-title>{words.deleteTitle}</void-dialog-title>
      <void-dialog-description>{words.deleteConfirm}</void-dialog-description>
      <void-dialog-body>
        <void-stack>
          <p style={{ 'overflow-wrap': 'anywhere' }}>{props.file.filename}</p>
          <Show when={state() === 'failed'}>
            <Notice color="error">{words.deleteError}</Notice>
          </Show>
        </void-stack>
      </void-dialog-body>
      <void-dialog-actions>
        <Button onPress={() => props.onClose()}>{copy.cancel}</Button>
        <Button variant="filled" color="error" disabled={state() === 'busy'} onPress={() => void remove()}>
          {state() === 'busy' ? words.deleting : words.deleteSubmit}
        </Button>
      </void-dialog-actions>
    </void-dialog>
  );
}
