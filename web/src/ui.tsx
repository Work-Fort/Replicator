import type { PrinterSummary } from '@workfort/proto';
import type { JSX } from '@solidjs/web';
import { createSignal, For, onCleanup, Show } from 'solid-js';
import { copy } from './copy';
import { on } from './events';
import type { Color, Label } from './labels';
import type { List } from './query';
import type { Place } from './route';

/** How a page leads to another. */
export interface Go {
  href: (to: Place) => string;
  to: (to: Place) => void;
}

/** A real address, so that it opens in a new tab too. */
export function Link(props: { go: Go; to: Place; class?: string; current?: boolean; children: JSX.Element }) {
  return (
    <a
      class={props.class}
      href={props.go.href(props.to)}
      aria-current={props.current ? 'page' : undefined}
      onClick={(e: MouseEvent) => {
        if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
        e.preventDefault();
        props.go.to(props.to);
      }}
    >
      {props.children}
    </a>
  );
}

export function Button(props: {
  onPress: () => void;
  variant?: 'outline' | 'filled' | 'ghost';
  color?: 'error' | 'caution';
  size?: 'sm' | 'md';
  /** What a screen reader says, where the text alone doesn't tell which one it is. */
  label?: string;
  disabled?: boolean;
  children: JSX.Element;
}) {
  return (
    <void-button
      variant={props.variant ?? 'outline'}
      size={props.size ?? 'md'}
      color={props.color}
      aria-label={props.label}
      prop:disabled={props.disabled ?? false}
      ref={on('void-click', () => {
        if (!props.disabled) props.onPress();
      })}
    >
      {props.children}
    </void-button>
  );
}

/** A state of a printer or a job: a dot in its colour, and the word. */
export function State(props: { label: Label }) {
  return <void-state color={props.label.color}>{props.label.text}</void-state>;
}

/** Something to know. A `quiet` one is part of the page; others are announced when they come. */
export function Notice(props: { color: Color; quiet?: boolean; children: string; onRetry?: () => void }) {
  return (
    <void-alert color={props.color} role={props.quiet ? 'note' : undefined}>
      <void-alert-description>{props.children}</void-alert-description>
      <Show when={props.onRetry}>
        <void-alert-actions>
          <Button size="sm" onPress={() => props.onRetry?.()}>
            {copy.tryAgain}
          </Button>
        </void-alert-actions>
      </Show>
    </void-alert>
  );
}

/** The codes of the problems that a printer reports. */
export function Alerts(props: { codes: number[] }) {
  return (
    <Show when={props.codes.length > 0}>
      <Notice color="error" quiet>{`${copy.printer.alerts}: ${props.codes.join(', ')}`}</Notice>
    </Show>
  );
}

/** Which printer a view is about. */
export function PrinterSelect(props: { printers: PrinterSummary[]; chosen: string; onChoose: (id: string) => void }) {
  return (
    <void-select aria-label={copy.queue.printerLabel} ref={on<{ value: string }>('void-change', ({ value }) => props.onChoose(value))}>
      <select>
        <For each={props.printers} keyed={(p: PrinterSummary) => p.printerId}>
          {(p) => (
            <option value={p().printerId} selected={p().printerId === props.chosen}>
              {p().displayName || p().printerId}
            </option>
          )}
        </For>
      </select>
    </void-select>
  );
}

/** A label and its value, in a `<dl>`. */
export function Field(props: { label: string; children: JSX.Element }) {
  return (
    <div>
      <dt>{props.label}</dt>
      <dd>{props.children}</dd>
    </div>
  );
}

/** A list in each of its states: loading, failed, empty, or its `children`, with more to load. */
export function ListView<T>(props: {
  list: List<T>;
  words: { loading: string; error: string; emptyHeading: string; emptyBody: string };
  children: JSX.Element;
}) {
  const state = () => props.list.state();
  const items = () => state().items ?? [];
  return (
    <void-stack>
      <Show when={!state().items && state().loading}>
        <p role="status">{props.words.loading}</p>
      </Show>
      <Show when={state().items && items().length === 0 && !state().failed}>
        <void-empty bordered>
          <h3>{props.words.emptyHeading}</h3>
          <p>{props.words.emptyBody}</p>
        </void-empty>
      </Show>
      <Show when={items().length > 0}>{props.children}</Show>
      <Show when={state().failed}>
        <Notice color="error" onRetry={props.list.retry}>
          {props.words.error}
        </Notice>
      </Show>
      <Show when={state().next && !state().failed}>
        <void-actions>
          <Button disabled={state().loading} onPress={props.list.more}>
            {copy.loadMore}
          </Button>
        </void-actions>
      </Show>
    </void-stack>
  );
}

export interface MenuItem {
  text: string;
  onSelect: () => void;
  disabled?: boolean;
  destructive?: boolean;
}

/** The actions that have no place on their line, behind one button. */
export function Menu(props: { items: MenuItem[]; size?: 'sm' | 'md'; /** What the actions are for. */ of: string }) {
  return (
    <void-dropdown-menu align="end">
      <void-dropdown-menu-trigger>
        <void-button variant="outline" size={props.size ?? 'md'} aria-label={`${copy.moreActions} ${props.of}`}>
          ⋯
        </void-button>
      </void-dropdown-menu-trigger>
      <void-dropdown-menu-content>
        <For each={props.items} keyed={(i: MenuItem) => i.text}>
          {(item) => (
            <void-dropdown-menu-item
              value={item().text}
              destructive={item().destructive}
              prop:disabled={item().disabled ?? false}
              ref={on('void-select', () => {
                if (!item().disabled) item().onSelect();
              })}
            >
              {item().text}
            </void-dropdown-menu-item>
          )}
        </For>
      </void-dropdown-menu-content>
    </void-dropdown-menu>
  );
}

/** One fact in a small tile: what it is, and below it the value. */
export function Fact(props: { label: string; children: JSX.Element }) {
  return (
    <div data-fact style={{ display: 'grid', 'align-content': 'start', gap: 'var(--void-space-1)', 'min-inline-size': '0', padding: 'var(--void-space-3)', 'border-radius': 'var(--void-control-radius)', background: 'var(--void-color-bg-hover)' }}>
      <span style={{ color: 'var(--void-color-text-muted)', 'font-size': 'var(--void-text-xs)' }}>{props.label}</span>
      <span style={{ 'font-weight': '600', 'font-size': 'var(--void-text-sm)', 'overflow-wrap': 'anywhere' }}>{props.children}</span>
    </div>
  );
}

export function Facts(props: { children: JSX.Element }) {
  return <div style={{ display: 'grid', 'grid-template-columns': 'repeat(auto-fit, minmax(8rem, 1fr))', gap: 'var(--void-space-3)' }}>{props.children}</div>;
}

/**
 * A dialog that does one thing, once, when its button is pressed. While that
 * is under way it can't be closed: closing would look like taking it back.
 */
export function ActionDialog(props: {
  title: string;
  description?: string;
  submit: string;
  busy: string;
  /** What is said when it fails. */
  error: string | ((failure: unknown) => string);
  size?: 'sm' | 'md';
  color?: 'error';
  /** Closes the dialog, where "Cancel" could be taken for something else. */
  dismiss?: string;
  disabled?: boolean;
  run: () => Promise<void>;
  /** Called when it failed, too: what is shown may be out of date. */
  onSettled: () => void;
  onClose: () => void;
  /** Starts over after a failure. Without it the button can be pressed again. */
  onRetry?: () => void;
  children?: JSX.Element;
}) {
  const [busy, setBusy] = createSignal(false, { ownedWrite: true });
  const [failure, setFailure] = createSignal('', { ownedWrite: true });
  let running = false;
  let gone = false;
  onCleanup(() => {
    gone = true;
  });
  const blocked = () => props.disabled || (failure() !== '' && props.onRetry !== undefined);
  const run = async () => {
    // Two presses in a row must not send it twice.
    if (running) return;
    running = true;
    setBusy(true);
    setFailure('');
    const { onSettled, onClose, error } = props;
    try {
      await props.run();
      if (!gone) onClose();
    } catch (e) {
      if (!gone) setFailure(typeof error === 'string' ? error : error(e));
    } finally {
      running = false;
      if (!gone) setBusy(false);
      onSettled();
    }
  };
  return (
    <void-dialog size={props.size ?? 'md'} prop:open={true} prop:hideClose={busy()} ref={on('void-close', () => props.onClose())}>
      <void-dialog-title>{props.title}</void-dialog-title>
      <Show when={props.description}>
        <void-dialog-description>{props.description}</void-dialog-description>
      </Show>
      <void-dialog-body>
        <void-stack>
          {props.children}
          <Show when={failure()}>
            <Notice
              color="error"
              onRetry={
                props.onRetry &&
                (() => {
                  setFailure('');
                  props.onRetry!();
                })
              }
            >
              {failure()}
            </Notice>
          </Show>
        </void-stack>
      </void-dialog-body>
      <void-dialog-actions>
        <Button disabled={busy()} onPress={() => props.onClose()}>
          {props.dismiss ?? copy.cancel}
        </Button>
        <Button variant="filled" color={props.color} disabled={blocked() || busy()} onPress={() => void run()}>
          {busy() ? props.busy : props.submit}
        </Button>
      </void-dialog-actions>
    </void-dialog>
  );
}
