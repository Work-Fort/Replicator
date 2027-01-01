// What a printer is making, as large as the page allows: its model in 3D, or a
// drawing of how far it is when there is no model to show. A print grows
// upward, so the layers are gone through on an upright slider at its edge.
import type { Artifact } from '@workfort/proto';
import { createEffect, createSignal, For, onCleanup, Show } from 'solid-js';
import type { Client } from './client';
import { copy } from './copy';
import { on } from './events';
import { keepFitted } from './fit';
import { layerOf, percent } from './format';
import { failure, modelViewer, previewOf, type Outcome } from './preview';
import { Button } from './ui';

const words = copy.live;
/** Most of the window, but on a phone no taller than wide. */
const HEIGHT = 'clamp(20rem, min(57vh, 100vw), 52rem)';
const SLABS = 28;
/** What is built, in the colour of the state. */
const TONE = 'var(--stage-tone)';

export interface StageProgress {
  /** 0 to 100. */
  progress?: number;
  currentLayer?: number;
  totalLayers?: number;
}

/** The heights that can be looked at: layers, or percent when the number of layers is unknown. */
const topOf = (p: StageProgress) => p.totalLayers || 100;
const bottomOf = (p: StageProgress) => (p.totalLayers ? 1 : 0);

/** How high the print is now, on the same scale. */
function liveOf(p: StageProgress): number {
  const top = topOf(p);
  // Without a layer to go by, the time is the only guess at where the slider stands.
  const now = p.totalLayers ? (p.currentLayer ?? ((p.progress ?? 0) / 100) * top) : (p.progress ?? 0);
  return Math.min(top, Math.max(0, Math.round(now)));
}

/**
 * How much of a model is built once `layer` is done, as `built-height` takes it:
 * the exact height if the file has layers, or else the share of the layers. It
 * is undefined if that is unknown: how far the time is says nothing of the height.
 */
function builtHeight(layer: number | undefined, total: number | undefined, layers: readonly number[] | undefined): string | undefined {
  if (layer === undefined) return undefined;
  if (layers) return layer < 1 ? '0' : String(layers[Math.min(layer, layers.length) - 1]);
  return total ? `${(100 * Math.min(layer, total)) / total}%` : undefined;
}

/**
 * `sources` are the files that can show the print, the best first: undefined
 * while they are looked up, null if there is none. `print` tells one print from the next.
 */
export function Stage(props: StageProgress & { client: Client; sources: Artifact[] | null | undefined; print: string; paused?: boolean }) {
  // The files of these sources that could not be shown: the next one takes their place.
  const [lost, setLost] = createSignal<{ of?: Artifact[] | null; files: Artifact[]; how: Outcome }>({ files: [], how: 'failed' }, { ownedWrite: true });
  const skipped = () => (lost().of === props.sources ? lost().files : []);
  const file = () => props.sources?.find((f) => !skipped().includes(f));
  const lose = (f: Artifact, how: Outcome) => {
    const of = props.sources;
    setLost((now) => ({ of, files: now.of === of ? [...now.files, f] : [f], how }));
  };
  // The heights of the layers, of the file that has them.
  const [read, setRead] = createSignal<{ file: Artifact; layers?: readonly number[] } | undefined>(undefined, { ownedWrite: true });
  const layers = () => {
    const now = read();
    return now && now.file === file() && now.layers?.length ? now.layers : undefined;
  };
  /** What the printer says, with the number of layers from the file if it doesn't say that. */
  const at = (): StageProgress => ({ progress: props.progress, currentLayer: props.currentLayer, totalLayers: props.totalLayers || layers()?.length });
  // The height that the user looks at, or undefined to follow the print.
  const [chosen, setChosen] = createSignal<number | undefined>(undefined, { ownedWrite: true });
  // Each answer of the printer comes by here, also when the print is the same.
  let last: string | undefined;
  createEffect(
    () => props.print,
    (print) => {
      if (print !== last) setChosen(undefined);
      last = print;
    },
  );
  const shown = () => Math.min(topOf(at()), chosen() ?? liveOf(at()));
  /** How much of the height is shown as built, from 0 to 1. */
  const built = () => shown() / topOf(at());
  const height = () => builtHeight(chosen() ?? props.currentLayer, at().totalLayers, layers());
  const readout = () => {
    const { totalLayers } = at();
    // A layer that the printer didn't name is not said to be the one.
    const known = chosen() !== undefined || props.currentLayer !== undefined;
    return totalLayers && known ? layerOf({ currentLayer: shown(), totalLayers }) : percent(totalLayers ? (props.progress ?? 0) : shown());
  };
  const show = (f: Artifact, layers?: readonly number[]) => {
    // The slider goes from percent to layers, where a height that was picked before means another one.
    if (!props.totalLayers && layers?.length && !read()) setChosen(undefined);
    setRead({ file: f, layers });
  };
  // A job that waits has no height yet.
  const started = () => props.progress !== undefined || props.currentLayer !== undefined;
  return (
    <div style={{ '--stage-tone': props.paused ? 'var(--void-color-warning)' : 'var(--void-color-info)', position: 'relative', 'min-inline-size': '0' }}>
      <div
        data-stage
        style={{
          position: 'relative',
          display: 'grid',
          'min-block-size': props.sources === null ? undefined : HEIGHT,
          'min-inline-size': '0',
          overflow: 'hidden',
          'border-radius': 'var(--void-container-radius)',
          background: 'radial-gradient(closest-side, var(--void-color-bg-hover), transparent)',
        }}
      >
        <Show when={props.sources !== undefined} fallback={<Loading />}>
          <Show when={file()} keyed fallback={<Layers progress={props.progress} built={built()} note={props.sources ? failure(lost().how) : words.noPreview} />}>
            {(f) => <Model client={props.client} file={f} height={height()} onShown={(layers) => show(f, layers)} onLost={(how) => lose(f, how)} />}
          </Show>
        </Show>
      </div>
      <Show when={started()}>
        <Scrubber
          following={chosen() === undefined}
          value={shown()}
          live={liveOf(at())}
          min={bottomOf(at())}
          max={topOf(at())}
          readout={readout()}
          onFollow={() => setChosen(undefined)}
          onScrub={setChosen}
        />
      </Show>
    </div>
  );
}

/** Half of the handle of the slider, which stops at both ends of its track. */
const HANDLE = '0.5rem';

/**
 * The height of the print, from the bed up. It follows the print until the
 * user moves it; then it marks where the print is, and offers the way back.
 */
function Scrubber(props: {
  following: boolean;
  value: number;
  live: number;
  min: number;
  max: number;
  readout: string;
  onFollow: () => void;
  onScrub: (value: number) => void;
}) {
  const scrub = ({ value }: { value: number }) => props.onScrub(value);
  const input = on<{ value: number }>('void-input', scrub);
  const change = on<{ value: number }>('void-change', scrub);
  /** Where the middle of the handle is for a value, from the bottom of the track. */
  const at = (value: number) => {
    const part = props.max > props.min ? (Math.max(props.min, value) - props.min) / (props.max - props.min) : 1;
    return `calc(${HANDLE} + (100% - 2 * ${HANDLE}) * ${part})`;
  };
  let slider!: HTMLElement;
  // A browser takes a finger that goes up for one that scrolls, not for one that
  // moves a slider, however it is turned. So the pointer is read here; keys are the slider's own.
  const pointer = (el: HTMLElement) => {
    let held = false;
    // The layout shows the readout on a phone only while the slider is used: while it
    // is held, or from a key until the focus goes. :focus-visible would also match after a drag.
    const use = (now: boolean) => el.toggleAttribute('data-used', now);
    const hold = (now: boolean) => {
      held = now;
      use(now);
    };
    const go = (e: PointerEvent) => {
      const { bottom, height } = el.getBoundingClientRect();
      const half = parseFloat(getComputedStyle(document.documentElement).fontSize) / 2 || 8;
      const part = Math.min(1, Math.max(0, (bottom - half - e.clientY) / (height - 2 * half)));
      props.onScrub(Math.round(props.min + part * (props.max - props.min)));
    };
    el.addEventListener('pointerdown', (e) => {
      if (e.button !== 0) return;
      // Or the page takes the focus back from the slider.
      e.preventDefault();
      hold(true);
      el.setPointerCapture?.(e.pointerId);
      slider.querySelector('input')?.focus({ preventScroll: true });
      go(e);
    });
    el.addEventListener('pointermove', (e) => {
      if (held) go(e);
    });
    for (const end of ['pointerup', 'pointercancel', 'lostpointercapture']) el.addEventListener(end, () => hold(false));
    el.addEventListener('keydown', () => use(true));
    el.addEventListener('focusout', () => use(held));
  };
  return (
    <>
      <div
        data-scrubber
        class="rp-scrubber"
        ref={pointer}
        style={{
          position: 'absolute',
          'inset-block': 'var(--void-space-5)',
          'inset-inline-end': '0',
          'inline-size': '2.75rem',
          'container-type': 'size',
          // A finger that moves the handle doesn't scroll the page.
          'touch-action': 'none',
          cursor: 'ns-resize',
        }}
      >
        <Show when={!props.following}>
          <div
            data-live={props.live}
            aria-hidden="true"
            style={{ position: 'absolute', 'inset-block-end': at(props.live), 'inset-inline': '0.75rem', 'block-size': '3px', transform: 'translateY(50%)', 'border-radius': 'var(--void-radius-full)', background: 'var(--void-color-text)' }}
          />
        </Show>
        <void-slider
          dir="ltr"
          aria-label={words.layerScrub}
          prop:min={props.min}
          prop:max={props.max}
          prop:value={Math.max(props.min, props.value)}
          ref={(el: HTMLElement) => {
            slider = el;
            input(el);
            change(el);
          }}
          style={{
            '--void-color-accent': TONE,
            position: 'absolute',
            top: '50%',
            left: '50%',
            // As long as its box is high, and stood on its end.
            'inline-size': '100cqb',
            transform: 'translate(-50%, -50%) rotate(-90deg)',
            'pointer-events': 'none',
          }}
        />
        <output
          style={{
            position: 'absolute',
            'inset-block-end': at(props.value),
            'inset-inline-end': '2.5rem',
            transform: 'translateY(50%)',
            padding: '0 var(--void-space-2)',
            'line-height': '1.75rem',
            'font-size': 'var(--void-text-base)',
            'font-weight': '600',
            'font-variant-numeric': 'tabular-nums',
            'white-space': 'nowrap',
            'border-radius': 'var(--void-control-radius)',
            background: 'color-mix(in srgb, var(--void-color-bg) 80%, transparent)',
            'pointer-events': 'none',
          }}
        >
          {props.readout}
        </output>
      </div>
      <Show when={!props.following}>
        <div style={{ position: 'absolute', 'inset-block-end': 'var(--void-space-3)', 'inset-inline-start': '50%', transform: 'translateX(-50%)', 'border-radius': 'var(--void-control-radius)', background: 'var(--void-color-bg)' }}>
          <Button
            size="sm"
            onPress={() => {
              // The button goes away, and the keyboard goes on from the slider.
              slider.querySelector('input')?.focus({ preventScroll: true });
              props.onFollow();
            }}
          >
            {words.currentProgress}
          </Button>
        </div>
      </Show>
    </>
  );
}

function Loading() {
  return (
    <p role="status" style={{ position: 'absolute', inset: '0', display: 'grid', 'place-content': 'center', color: 'var(--void-color-text-muted)', 'font-size': 'var(--void-text-sm)' }}>
      {words.loadingPreview}
    </p>
  );
}

/** `height` is how far the model is built, as `built-height` takes it. A model without one is solid. */
function Model(props: { client: Client; file: Artifact; height?: string; onShown: (layers?: readonly number[]) => void; onLost: (how: Outcome) => void }) {
  const { client, file } = props;
  const [loading, setLoading] = createSignal(true, { ownedWrite: true });
  const [viewer, setViewer] = createSignal<HTMLElement | undefined>(undefined, { ownedWrite: true });
  const closed = new AbortController();
  onCleanup(() => closed.abort());
  const settle = (how: Outcome, layers?: readonly number[]) => {
    if (closed.signal.aborted) return;
    if (how !== 'shown') return props.onLost(how);
    props.onShown(layers);
    setLoading(false);
  };
  // The view stays as it is, with its camera: only the cut through the model moves.
  createEffect(
    () => ({ view: viewer(), height: props.height }),
    ({ view, height }) => {
      if (height === undefined) view?.removeAttribute('built-height');
      else view?.setAttribute('built-height', height);
    },
  );
  const place = (el: HTMLElement) => {
    const shape = previewOf(file);
    if (shape?.as !== 'model') return settle('failed');
    modelViewer(client, file, shape.format, closed.signal, settle).then(
      (view) => {
        if (closed.signal.aborted) return;
        // Many printers may print at once, and a browser draws few views.
        view.setAttribute('loading', 'lazy');
        view.setAttribute('hide-dimensions', '');
        keepFitted(view, closed.signal);
        el.append(view);
        setViewer(view);
      },
      () => settle('failed'),
    );
  };
  return (
    <>
      {/* Never hidden: a lazy view that is out of sight does not load. */}
      <div
        ref={place}
        style={{
          'min-inline-size': '0',
          // The bed may reach past the stage: it fades out instead of ending in a line.
          'mask-image': 'linear-gradient(to top, transparent 0.5rem, black 3.5rem)',
          '--void-model-viewer-height': HEIGHT,
          '--void-model-viewer-surface': 'transparent',
          '--void-model-viewer-border': 'transparent',
          '--void-model-viewer-body-surface': 'color-mix(in srgb, var(--void-color-info) 72%, var(--void-color-bg))',
        }}
      />
      <Show when={loading()}>
        <Loading />
      </Show>
    </>
  );
}

/** A print as a stack of layers, as far as it is built. */
function Layers(props: { progress?: number; built: number; note: string }) {
  // From the top down, as they are drawn.
  const slabs = Array.from({ length: SLABS }, (_, i) => SLABS - i);
  return (
    <div style={{ display: 'grid', 'grid-template-rows': '1fr auto', gap: 'var(--void-space-4)', padding: 'var(--void-space-6)', 'min-inline-size': '0' }}>
      <div style={{ display: 'flex', 'align-items': 'center', 'justify-content': 'center', gap: 'clamp(1.25rem, 5vw, 4rem)' }}>
        <Show when={props.progress !== undefined}>
          <strong style={{ 'font-size': 'clamp(3.25rem, 8vw, 6.5rem)', 'line-height': '1', 'font-weight': '600', 'letter-spacing': '-0.04em', 'font-variant-numeric': 'tabular-nums' }}>
            {percent(props.progress!)}
          </strong>
        </Show>
        <div aria-hidden="true" style={{ display: 'grid', gap: '3px', 'inline-size': 'clamp(6rem, 18vw, 13rem)' }}>
          <For each={slabs}>
            {(n) => (
              <div
                style={{
                  'block-size': 'clamp(3px, 0.45vw, 6px)',
                  'border-radius': '2px',
                  background: n <= Math.round(props.built * SLABS) ? TONE : 'var(--void-color-bg-active)',
                }}
              />
            )}
          </For>
        </div>
      </div>
      <p style={{ 'text-align': 'center', color: 'var(--void-color-text-muted)', 'font-size': 'var(--void-text-sm)' }}>{props.note}</p>
    </div>
  );
}
