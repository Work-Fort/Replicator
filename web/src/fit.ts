// Brings the camera of a model view as near as the part allows. The view by
// itself leaves room for the part to turn, which makes a flat part small.

interface Point {
  x: number;
  y: number;
  z: number;
}
export interface Camera {
  position: Point;
  target: Point;
  up: Point;
  /** Vertical, in degrees. */
  fov: number;
}

/** The room around the part. */
const MARGIN = 1.08;

const dot = (a: Point, b: Point) => a.x * b.x + a.y * b.y + a.z * b.z;
const along = (a: Point, b: Point, k: number): Point => ({ x: a.x + b.x * k, y: a.y + b.y * k, z: a.z + b.z * k });
const unit = (a: Point): Point => along({ x: 0, y: 0, z: 0 }, a, 1 / Math.hypot(a.x, a.y, a.z));
const cross = (a: Point, b: Point): Point => ({ x: a.y * b.z - a.z * b.y, y: a.z * b.x - a.x * b.z, z: a.x * b.y - a.y * b.x });

/**
 * The camera that looks from the same side as `now` at a box of this `size`
 * around `now.target`, with the box as large as a view of this `aspect` holds.
 */
export function fit(now: Camera, size: Point, aspect: number): Camera {
  const back = unit(along(now.position, now.target, -1));
  const right = unit(cross(now.up, back));
  const up = cross(back, right);
  const tall = MARGIN / Math.tan((now.fov * Math.PI) / 360);
  const wide = tall / aspect;
  // How far away the camera must be for each edge of the view to clear every corner.
  let [top, bottom, side] = [-Infinity, -Infinity, -Infinity];
  for (const x of [-0.5, 0.5]) {
    for (const y of [-0.5, 0.5]) {
      for (const z of [-0.5, 0.5]) {
        const corner = { x: x * size.x, y: y * size.y, z: z * size.z };
        const near = dot(corner, back);
        top = Math.max(top, dot(corner, up) * tall + near);
        bottom = Math.max(bottom, -dot(corner, up) * tall + near);
        side = Math.max(side, Math.abs(dot(corner, right)) * wide + near);
      }
    }
  }
  // Nearer things look larger, so the middle of the box is not the middle of its picture.
  const target = along(now.target, up, (top - bottom) / (2 * tall));
  return { ...now, target, position: along(target, back, Math.max((top + bottom) / 2, side)), up };
}

/** Keeps the part of a `<void-model-viewer>` large, until the user moves it. */
export function keepFitted(viewer: HTMLElement, signal: AbortSignal): void {
  const view = viewer as HTMLElement & { camera?: Camera | null };
  let home: Camera | undefined;
  let size: Point | undefined;
  let moved = false;
  const place = () => {
    const { clientWidth, clientHeight } = viewer.querySelector('canvas') ?? viewer;
    if (home && size && !moved && clientWidth && clientHeight) view.camera = fit(home, size, clientWidth / clientHeight);
  };
  viewer.addEventListener('void-camera-change', () => {
    // The view tells of its own first framing, too.
    if (home) moved = true;
  });
  viewer.addEventListener('void-load', (e) => {
    size = (e as CustomEvent<{ size?: Point } | null>).detail?.size;
    home ??= view.camera ?? undefined;
    place();
  });
  if (typeof ResizeObserver === 'undefined') return;
  const resized = new ResizeObserver(place);
  resized.observe(viewer);
  signal.addEventListener('abort', () => resized.disconnect());
}
