// How far a print is, in one line.
import type { PrintProgress } from '@workfort/proto';
import { Show } from 'solid-js';
import { copy } from './copy';
import { duration, exactTime, layer, layerOf, percent, timeLeft } from './format';

const words = copy.live;

/** How far a print is, with only what the printer reports. `apart`: the percentage by its bar, and not among the facts. `large`: the percentage leads. `exact`: in the words of the printer's page. */
export function Progress(props: { progress: PrintProgress | undefined; paused?: boolean; apart?: boolean; large?: boolean; exact?: boolean }) {
  const p = () => props.progress;
  const facts = () => {
    const now = p();
    if (!now) return [];
    const share = !props.apart && now.percent !== undefined && percent(now.percent);
    if (props.exact) {
      const elapsed = now.elapsedSeconds !== undefined && `${exactTime(now.elapsedSeconds)} ${words.elapsedShort}`;
      return [layerOf(now), share, elapsed, timeLeft(now.remainingSeconds)].filter((fact) => typeof fact === 'string' && fact !== '');
    }
    const layers = layer(now);
    return [
      layers && `${words.layerShort} ${layers}`,
      share,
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
