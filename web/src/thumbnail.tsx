// A picture of the model of a job, on the build plate. A browser draws few 3D
// views at once and a queue is long, so a view is on the page only until it is
// drawn: a still picture then takes its place.
import type { Artifact } from '@workfort/proto';
import { createEffect, createSignal, onCleanup, Show } from 'solid-js';
import type { Client } from './client';
import { copy } from './copy';
import { fit, type Camera } from './fit';
import { failure, modelViewer, previewOf, type Outcome } from './preview';

/** How many 3D views may draw thumbnails at once, of the about 16 that a browser has. */
export const VIEWS = 2;
/** The longest that one of them may take: others wait for its place. */
const LIMIT = 60_000;
/** The size of a picture, sharp on a dense screen. */
const PICTURE = { width: 720, height: 450 };
/** The shape of a thumbnail. */
const SHAPE = PICTURE.width / PICTURE.height;

/** The pictures that were made, and the places to make more. */
export function createStills() {
  const made = new Map<string, string>();
  /** What is drawn now, or waits for its turn. */
  const busy = new Map<string, Promise<void>>();
  const waiting: (() => void)[] = [];
  let free = VIEWS;
  // A picture has the colours of the theme it was made in.
  const [theme, setTheme] = createSignal(0, { ownedWrite: true });
  const themed = () => setTheme((n) => n + 1);
  const observer = new MutationObserver(themed);
  for (const root of [document.documentElement, document.body]) observer.observe(root, { attributes: true, attributeFilter: ['data-theme', 'data-void-theme', 'class'] });
  const scheme = window.matchMedia?.('(prefers-color-scheme: dark)');
  scheme?.addEventListener('change', themed);
  onCleanup(() => {
    observer.disconnect();
    scheme?.removeEventListener('change', themed);
    for (const url of made.values()) URL.revokeObjectURL(url);
    made.clear();
  });
  return {
    theme,
    get: (key: string) => made.get(key),
    /** The address of the picture that `draw` makes when it is its turn, or that another row made of the same model. */
    async make(key: string, signal: AbortSignal, draw: () => Promise<Blob>): Promise<string> {
      for (let other = busy.get(key); other; other = busy.get(key)) await other;
      signal.throwIfAborted();
      const before = made.get(key);
      if (before) return before;
      let done!: () => void;
      busy.set(key, new Promise((resolve) => (done = resolve)));
      if (free > 0) free--;
      else await new Promise<void>((resolve) => waiting.push(resolve));
      try {
        signal.throwIfAborted();
        const picture = await draw();
        signal.throwIfAborted();
        const url = URL.createObjectURL(picture);
        made.set(key, url);
        return url;
      } finally {
        busy.delete(key);
        done();
        const next = waiting.shift();
        if (next) next();
        else free++;
      }
    },
  };
}
export type Stills = ReturnType<typeof createStills>;

/** Why there is no picture. */
class NotShown extends Error {
  constructor(readonly how: Outcome) {
    super(how);
  }
}

/** Draws the model in `place`, and takes the picture. The view is gone afterwards, however it ends. */
async function draw(client: Client, file: Artifact, place: HTMLElement, signal: AbortSignal): Promise<Blob> {
  const shape = previewOf(file);
  if (shape?.as !== 'model') throw new Error('not a model');
  let view: (HTMLElement & { camera?: Camera | null; toBlob?: (options: object) => Promise<Blob> }) | undefined;
  let size: Camera['up'] | undefined;
  try {
    let settle!: (how: Outcome) => void;
    const drawn = new Promise<void>((resolve, reject) => {
      // The view learns its own shape in the frame after it is on the page.
      settle = (how) => (how === 'shown' ? requestAnimationFrame(() => requestAnimationFrame(() => resolve())) : reject(new NotShown(how)));
      signal.addEventListener('abort', () => reject(new Error('stopped')));
    });
    // It may end while the file is still read.
    drawn.catch(() => undefined);
    view = await modelViewer(client, file, shape.format, signal, settle);
    signal.throwIfAborted();
    view.setAttribute('hide-dimensions', '');
    view.addEventListener('void-load', (e) => {
      size = (e as CustomEvent<{ size?: Camera['up'] } | null>).detail?.size;
    });
    place.append(view);
    await drawn;
    if (size && view.camera) view.camera = fit(view.camera, size, SHAPE);
    return await view.toBlob!({ ...PICTURE, background: 'transparent' });
  } finally {
    view?.remove();
  }
}

/** `file` is the model: undefined while it is looked up, null if there is none. Nothing is drawn while it is out of sight. */
export function Thumbnail(props: { client: Client; stills: Stills; file: Artifact | null | undefined; seen: boolean }) {
  const { client, stills } = props;
  const [picture, setPicture] = createSignal<string | undefined>(undefined, { ownedWrite: true });
  const [failed, setFailed] = createSignal<Outcome | undefined>(undefined, { ownedWrite: true });
  let frame!: HTMLElement;
  let place!: HTMLElement;
  let shown = '';
  createEffect(
    () => ({ file: props.file, seen: props.seen, theme: stills.theme() }),
    ({ file, seen }) => {
      if (!file) {
        shown = '';
        setPicture(undefined);
        return;
      }
      const key = `${file.artifactId} ${getComputedStyle(frame).color}`;
      if (key === shown) return;
      const show = (url: string) => {
        shown = key;
        setFailed(undefined);
        setPicture(url);
      };
      const before = stills.get(key);
      if (before) return void show(before);
      if (!seen) return;
      const left = new AbortController();
      const signal = AbortSignal.any([left.signal, AbortSignal.timeout(LIMIT)]);
      stills.make(key, left.signal, () => draw(client, file, place, signal)).then(show, (e: unknown) => {
        if (!left.signal.aborted) setFailed(e instanceof NotShown ? e.how : 'failed');
      });
      return () => left.abort();
    },
  );
  const note = () => (props.file === null ? copy.printers.noPreview : failed() && !picture() ? failure(failed()!) : undefined);
  return (
    <div
      data-thumbnail
      ref={(el: HTMLElement) => (frame = el)}
      style={{
        position: 'relative',
        'inline-size': '100%',
        'aspect-ratio': String(SHAPE),
        overflow: 'hidden',
        'border-radius': 'var(--void-container-radius)',
        // The theme of a picture is told by this colour.
        color: 'var(--void-color-text-muted)',
        background: 'radial-gradient(closest-side, var(--void-color-bg-active), var(--void-color-bg-hover))',
      }}
    >
      <Show when={picture()} fallback={<Plate raised={note() !== undefined} />}>
        <img src={picture()} alt={props.file?.filename ?? ''} style={{ position: 'absolute', inset: '0', 'inline-size': '100%', 'block-size': '100%', 'object-fit': 'contain' }} />
      </Show>
      {/* Where a view stands, unseen, until its picture is taken. It has the shape of the picture in a row of any
          width: from a view of another shape the part would come out small. */}
      <div
        ref={(el: HTMLElement) => {
          place = el;
          el.inert = true;
        }}
        aria-hidden="true"
        style={{
          position: 'absolute',
          'inset-block-start': '0',
          'inset-inline-start': '0',
          'inline-size': `${PICTURE.width / 2}px`,
          opacity: '0',
          '--void-model-viewer-height': `${PICTURE.height / 2}px`,
          '--void-model-viewer-surface': 'transparent',
          '--void-model-viewer-border': 'transparent',
          '--void-model-viewer-body-surface': 'color-mix(in srgb, var(--void-color-info) 72%, var(--void-color-bg))',
        }}
      />
      <Show when={note()}>
        <p style={{ position: 'absolute', 'inset-inline': 'var(--void-space-2)', 'inset-block-end': 'var(--void-space-2)', 'text-align': 'center', 'font-size': 'var(--void-text-xs)', 'line-height': '1.3' }}>{note()}</p>
      </Show>
    </div>
  );
}

/** Lines on the empty build plate, from the side that the 3D view looks from. */
const PLATE = (() => {
  const CELLS = 10;
  const at = (x: number, y: number): string => {
    // A camera at (200, -350, 215) that looks at the middle of the plate.
    const long = Math.hypot(200, 350, 215);
    const flat = Math.hypot(200, 350);
    const right = (x * 350 + y * 200) / flat;
    const into = (-x * 200 + y * 350) / flat;
    const depth = long + (into * flat) / long;
    const scale = 330 / depth;
    return `${(160 + right * scale).toFixed(1)} ${(96 - ((into * 215) / long) * scale).toFixed(1)}`;
  };
  const lines: string[] = [];
  for (let i = 0; i <= CELLS; i++) {
    const c = -90 + (180 * i) / CELLS;
    lines.push(`M${at(c, -90)}L${at(c, 90)}`, `M${at(-90, c)}L${at(90, c)}`);
  }
  return lines.join('');
})();

/** `raised` leaves room for a line below it. */
function Plate(props: { raised: boolean }) {
  return (
    <svg aria-hidden="true" viewBox="0 0 320 200" style={{ position: 'absolute', inset: '0', 'inline-size': '100%', 'block-size': '100%', transform: props.raised ? 'translateY(-14%)' : undefined }}>
      <path d={PLATE} fill="none" stroke="currentColor" stroke-width="1" opacity="0.35" />
    </svg>
  );
}
