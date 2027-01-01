// The access code of a printer. Only Replicator's own printers get one from
// here: that of a printer behind WorkFort Desktop never passes through this page.
import { PrinterDriver, PrinterManagementMode } from '@workfort/proto';
import { createSignal, onCleanup, Show } from 'solid-js';
import { RequestError, type Client } from './client';
import { copy } from './copy';
import { on } from './events';
import { Button } from './ui';

const words = copy.credentials;

/** What WorkFort Desktop listens to, to change a code by itself. It gets the printer's ID and no more. */
export const OPEN_CREDENTIALS = 'workfort:open-printer-credentials';

/** Who changes the access code. A mode that this build doesn't know is nobody, and never this page. */
export function codeKeeper(mode: PrinterManagementMode | undefined): 'page' | 'desktop' | undefined {
  switch (mode) {
    case PrinterManagementMode.DIRECT:
      return 'page';
    case PrinterManagementMode.BRIDGED:
      return 'desktop';
    default:
      return undefined;
  }
}

/** Asks WorkFort Desktop to open its own window, and says whether it did. */
export function askDesktop(printerId: string): boolean {
  const event = new CustomEvent(OPEN_CREDENTIALS, { detail: { printerId }, cancelable: true });
  window.dispatchEvent(event);
  return event.defaultPrevented;
}

function help(driver: PrinterDriver): string | undefined {
  switch (driver) {
    case PrinterDriver.ELEGOO_CC2:
      return words.helpCC2;
    case PrinterDriver.BAMBU_LAN:
      return words.helpBambu;
    default:
      return undefined;
  }
}

/** What to know before connecting again. A Bambu Lab printer that was replaced has to be added anew. */
const againBody = (driver: PrinterDriver) => (driver === PrinterDriver.BAMBU_LAN ? words.againBodyBambu : words.againBody);

/** Why the code was not taken. `other` has no words of its own: the button says to try again. */
type Failure = 'auth_failed' | 'serial_mismatch' | 'sealing_key_unconfigured' | 'unreachable' | 'managed_by_bridge' | 'other';
const KNOWN: readonly string[] = ['auth_failed', 'serial_mismatch', 'sealing_key_unconfigured', 'unreachable', 'managed_by_bridge'] satisfies Failure[];
const failureOf = (e: unknown): Failure => (e instanceof RequestError && KNOWN.includes(e.code) ? (e.code as Failure) : 'other');

/**
 * The window for a new access code, or with `again` for connecting to a printer
 * whose identity changed. What is typed is gone when it closes.
 */
export function AccessCodeDialog(props: {
  client: Client;
  printer: { id: string; name: string; driver: PrinterDriver };
  again?: boolean;
  onClose: () => void;
  onDone: () => void;
}) {
  const [code, setCode] = createSignal('', { ownedWrite: true });
  const [busy, setBusy] = createSignal(false, { ownedWrite: true });
  const [failure, setFailure] = createSignal<Failure | undefined>(undefined, { ownedWrite: true });
  let running = false;
  let gone = false;
  onCleanup(() => {
    gone = true;
  });
  const submit = async (force = false) => {
    const accessCode = code().trim();
    if (running || !accessCode) return;
    running = true;
    setBusy(true);
    setFailure(undefined);
    const { onDone } = props;
    try {
      await props.client.updateAccessCode(props.printer.id, accessCode, force);
      onDone();
    } catch (e) {
      if (!gone) setFailure(failureOf(e));
    } finally {
      running = false;
      if (!gone) setBusy(false);
    }
  };
  const off = () => failure() === 'unreachable';
  const error = () => {
    switch (failure()) {
      case 'auth_failed':
        return words.refused;
      case 'serial_mismatch':
        return words.mismatch;
      case 'sealing_key_unconfigured':
        return words.noKey;
      case 'managed_by_bridge':
        return words.bridged;
      default:
        return undefined;
    }
  };
  const label = () => {
    if (busy()) return words.connecting;
    if (off() || failure() === 'other') return copy.tryAgain;
    return props.again ? words.again : words.submit;
  };
  const type = on<{ value: string }>('void-input', ({ value }) => setCode(value));
  return (
    <void-dialog class="rp-code" size="sm" prop:open={true} ref={on('void-close', () => props.onClose())}>
      <void-dialog-title>{props.again ? words.againTitle : words.updateTitle}</void-dialog-title>
      <void-dialog-description style={{ 'overflow-wrap': 'anywhere' }}>{props.printer.name}</void-dialog-description>
      <void-dialog-body>
        <void-stack>
          <Show when={props.again}>
            <p>{againBody(props.printer.driver)}</p>
          </Show>
          <void-field label={props.again ? words.code : words.newCode} prop:error={error() ?? ''}>
            <void-input
              autofocus
              autocomplete="off"
              autocapitalize="off"
              autocorrect="off"
              spellcheck="false"
              prop:readonly={busy()}
              ref={(el: HTMLElement) => {
                type(el);
                el.addEventListener('keydown', (e) => {
                  if (e.key === 'Enter' && !e.isComposing) void submit();
                });
              }}
            />
            <Show when={off() || help(props.printer.driver)}>
              <void-field-helper class={off() ? 'rp-code-warn' : undefined} role={off() ? 'alert' : undefined}>
                {off() ? (props.again ? words.unreachableAgain : words.unreachable) : help(props.printer.driver)}
              </void-field-helper>
            </Show>
          </void-field>
        </void-stack>
      </void-dialog-body>
      <void-dialog-actions>
        <Button onPress={() => props.onClose()}>{copy.cancel}</Button>
        <Show when={off() && !props.again}>
          <Button disabled={busy() || !code().trim()} onPress={() => void submit(true)}>
            {words.saveAnyway}
          </Button>
        </Show>
        <Button variant="filled" color={props.again ? 'caution' : undefined} disabled={busy() || !code().trim()} onPress={() => void submit()}>
          {label()}
        </Button>
      </void-dialog-actions>
    </void-dialog>
  );
}
