/**
 * A `ref` that listens to an event of a Void component. Only events of the
 * element itself count: some bubble.
 */
export function on<D = undefined>(type: `void-${string}`, handler: (detail: D, el: HTMLElement) => void) {
  return (el: HTMLElement) => {
    el.addEventListener(type, (e) => {
      if (e.target === el) handler((e as CustomEvent<D>).detail, el);
    });
  };
}
