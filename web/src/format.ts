import type { Artifact, PrintProgress, TemperatureReading } from '@workfort/proto';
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

const degrees = (c: number) => `${new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 }).format(c)}°`;

/** "219.8°" and "220°C": what it is, and what it should be. A heater that is off has no target, and the unit goes to the last. */
export function temperature({ currentC, targetC }: TemperatureReading): { current: string; target?: string } {
  const current = degrees(currentC ?? 0);
  return targetC ? { current, target: `${degrees(targetC)}C` } : { current: `${current}C` };
}

export function percent(n: number): string {
  return new Intl.NumberFormat(undefined, { style: 'percent' }).format(n / 100);
}

/** "84 / 200", or as much of it as is known. */
export function layer(p: Pick<PrintProgress, 'currentLayer' | 'totalLayers'>): string {
  return [p.currentLayer, p.totalLayers].filter((n) => n !== undefined).join(' / ');
}

/** "1h 02m", and seconds only below a minute. */
export function duration(seconds: bigint): string {
  const s = Number(seconds);
  if (s < 60) return `${s}s`;
  const minutes = Math.floor(s / 60);
  return minutes < 60 ? `${minutes}m` : `${Math.floor(minutes / 60)}h ${String(minutes % 60).padStart(2, '0')}m`;
}
