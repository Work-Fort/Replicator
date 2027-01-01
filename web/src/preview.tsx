import { ArtifactKind, type Artifact } from '@workfort/proto';
import { createSignal, Match, onCleanup, Show, Switch } from 'solid-js';
import { readFile, type Client } from './client';
import { copy } from './copy';
import { on } from './events';
import { Button, Notice } from './ui';

const words = copy.files;

/** What became of a view. */
export type Outcome = 'shown' | 'failed' | 'tooLarge';
/** What is said of a model that can't be shown. */
export const failure = (how: Outcome) => (how === 'tooLarge' ? words.previewTooLarge : words.previewError);

type Shape = { as: 'model'; format: 'stl' | '3mf' | 'step' | 'gcode' } | { as: 'image' | 'video' };

/** How a file can be shown, if it can. Media only when the service checked its bytes: the kind is what the uploader said. */
export function previewOf(file: Artifact): Shape | undefined {
  switch (file.kind) {
    case ArtifactKind.MODEL_STL:
      return { as: 'model', format: 'stl' };
    case ArtifactKind.MODEL_3MF:
      return { as: 'model', format: '3mf' };
    case ArtifactKind.MODEL_STEP:
      return { as: 'model', format: 'step' };
    case ArtifactKind.GCODE:
      return { as: 'model', format: 'gcode' };
    case ArtifactKind.SNAPSHOT:
      return ['image/jpeg', 'image/png'].includes(file.contentType) ? { as: 'image' } : undefined;
    case ArtifactKind.TIMELAPSE:
      return file.contentType === 'video/mp4' ? { as: 'video' } : undefined;
    default:
      return undefined;
  }
}

/** Whether a file can be shown in 3D. */
export const isModel = (file: Artifact) => previewOf(file)?.as === 'model';

/**
 * A view of a model, to put on the page. It draws bytes that it is handed, so
 * a model never needs an inline link, and its link is never on the page.
 * `settle` also gets the height of each layer in millimetres, if the file has layers.
 */
export async function modelViewer(
  client: Client,
  file: Artifact,
  format: string,
  signal: AbortSignal,
  settle: (how: Outcome, layers?: readonly number[]) => void,
): Promise<HTMLElement> {
  const [bytes] = await Promise.all([
    client.downloadLink(file.artifactId, 'attachment', signal).then((link) => readFile(link, signal)),
    import('@voidable/model-viewer'),
  ]);
  const viewer = document.createElement('void-model-viewer');
  viewer.setAttribute('format', format);
  viewer.setAttribute('aria-label', file.filename);
  viewer.addEventListener('void-load', (e) => settle('shown', (e as CustomEvent<{ layers?: readonly number[] } | null>).detail?.layers));
  viewer.addEventListener('void-error', (e) => {
    // The view comes back from this one by itself.
    const code = (e as CustomEvent<{ code: string }>).detail?.code;
    if (code !== 'CONTEXT_LOST') settle(code === 'TOO_LARGE' ? 'tooLarge' : 'failed');
  });
  (viewer as HTMLElement & { model: Blob | null }).model = bytes;
  return viewer;
}

export function Preview(props: { client: Client; file: Artifact; onClose: () => void }) {
  const { client, file } = props;
  const shape = previewOf(file);
  const [state, setState] = createSignal<'loading' | Outcome>('loading', { ownedWrite: true });
  const [url, setUrl] = createSignal('', { ownedWrite: true });
  const closed = new AbortController();
  onCleanup(() => closed.abort());
  const settle = (next: Outcome) => {
    if (!closed.signal.aborted) setState(next);
  };
  const attempt = (work: () => Promise<void>) => void work().catch(() => settle('failed'));

  const model = (place: HTMLElement) =>
    attempt(async () => {
      if (shape?.as !== 'model') return;
      const viewer = await modelViewer(client, file, shape.format, closed.signal, settle);
      if (!closed.signal.aborted) place.append(viewer);
    });
  if (shape && shape.as !== 'model') {
    attempt(async () => {
      const link = await client.downloadLink(file.artifactId, 'inline', closed.signal);
      if (!closed.signal.aborted) setUrl(link);
    });
  }

  return (
    <void-dialog size="lg" prop:open={true} ref={on('void-close', () => props.onClose())}>
      <void-dialog-title>{file.filename}</void-dialog-title>
      <void-dialog-body>
        <Show when={state() === 'loading' || state() === 'shown'} fallback={<Notice color="error">{failure(state() as Outcome)}</Notice>}>
          <Switch>
            <Match when={shape?.as === 'model'}>
              <Show when={state() === 'loading'}>
                <p role="status">{words.previewLoading}</p>
              </Show>
              <div hidden={state() === 'loading'} ref={model} />
            </Match>
            <Match when={!url()}>
              <void-skeleton aria-busy="true" />
            </Match>
            <Match when={shape?.as === 'image'}>
              <img src={url()} alt={file.filename} referrerpolicy="no-referrer" style={{ 'max-width': '100%' }} onError={() => settle('failed')} />
            </Match>
            <Match when={shape?.as === 'video'}>
              <video src={url()} aria-label={file.filename} controls playsinline style={{ 'max-width': '100%' }} onError={() => settle('failed')} />
            </Match>
          </Switch>
        </Show>
      </void-dialog-body>
      <void-dialog-actions>
        <Button onPress={() => props.onClose()}>{words.close}</Button>
      </void-dialog-actions>
    </void-dialog>
  );
}
