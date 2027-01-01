import type { Artifact, FilamentEfficiency, PrintProgress } from '@workfort/proto';
import { copy } from './copy';

const UNITS = ['byte', 'kilobyte', 'megabyte', 'gigabyte', 'terabyte'] as const;

export function bytes(n: bigint): string {
  let v = Number(n);
  let unit = 0;
  while (v >= 1000 && unit < UNITS.length - 1) {
    v /= 1000;
    unit++;
  }
  return new Intl.NumberFormat(undefined, { style: 'unit', unit: UNITS[unit], maximumFractionDigits: v < 10 ? 1 : 0 }).format(v);
}

export function moment(at: Artifact['createdAt'], timeStyle: 'medium' | 'short' = 'medium'): string {
  if (!at) return copy.missing;
  return new Date(Number(at.seconds) * 1000).toLocaleString(undefined, { dateStyle: 'medium', timeStyle });
}

/** "220°" */
export const degrees = (c: number): string => `${Math.round(c)}°`;

export function percent(n: number): string {
  return new Intl.NumberFormat(undefined, { style: 'percent' }).format(n / 100);
}

/** "84 / 200", or as much of it as is known. */
export function layer(p: Pick<PrintProgress, 'currentLayer' | 'totalLayers'>): string {
  return [p.currentLayer, p.totalLayers].filter((n) => n !== undefined).join(' / ');
}

/** "Layer 63 of 150", or as much of it as is known. */
export function layerOf({ currentLayer: at, totalLayers: all }: Pick<PrintProgress, 'currentLayer' | 'totalLayers'>): string {
  return at === undefined ? '' : `${copy.printer.layer} ${at}${all ? ` ${copy.printer.of} ${all}` : ''}`;
}

/** "1 h 23 min left" */
export const timeLeft = (seconds: bigint | undefined): string => (seconds === undefined ? '' : `${exactTime(seconds)} ${copy.printer.left}`);

/** "1h 02m", and seconds only below a minute. */
export function duration(seconds: bigint): string {
  const s = Number(seconds);
  if (s < 60) return `${s}s`;
  const minutes = Math.floor(s / 60);
  return minutes < 60 ? `${minutes}m` : `${Math.floor(minutes / 60)}h ${String(minutes % 60).padStart(2, '0')}m`;
}

/** "Dec 3, 2026", or "" for no date. */
export function day(at: Artifact['createdAt']): string {
  return at ? new Date(Number(at.seconds) * 1000).toLocaleDateString(undefined, { dateStyle: 'medium' }) : '';
}

/** "Since Dec 3, 2026", or "" when that isn't known. */
export const since = (at: Artifact['createdAt']): string => (at ? `${copy.printer.since} ${day(at)}` : '');

/** "420 h 50 min", "2 h 05 min", "143 h" and "18 min". */
export function exactTime(seconds: bigint): string {
  const minutes = Math.floor(Number(seconds) / 60);
  if (minutes < 60) return seconds > 0n && minutes === 0 ? `${seconds} s` : `${minutes} min`;
  const rest = minutes % 60;
  return `${grouped(Math.floor(minutes / 60))} h${rest ? ` ${String(rest).padStart(2, '0')} min` : ''}`;
}

/** "420 h": whole hours, and minutes only below one. */
export const hours = (seconds: bigint): string => (seconds > 0n && seconds < 3600n ? exactTime(seconds) : `${grouped(Number(seconds / 3600n))} h`);

/** "84 g", and from 1000 g on "1.2 kg". */
export function weight(grams: number): string {
  const whole = Math.round(grams);
  return whole < 1000 ? `${whole} g` : `${new Intl.NumberFormat(undefined, { minimumFractionDigits: 1, maximumFractionDigits: 1 }).format(grams / 1000)} kg`;
}

export const grouped = (n: number | bigint): string => new Intl.NumberFormat().format(n);

/** How much of the filament became part of a finished print, in percent: undefined when nothing is known. */
export function efficiency(f: Pick<FilamentEfficiency, 'partG' | 'supportsG' | 'failedG' | 'purgeG'> | undefined): number | undefined {
  if (!f) return undefined;
  const all = f.partG + f.supportsG + f.failedG + f.purgeG;
  return all > 0 ? Math.round((100 * f.partG) / all) : undefined;
}
