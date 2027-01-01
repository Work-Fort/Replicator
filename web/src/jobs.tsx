// What the queue and its dialogs share about a job.
import { JobStatus, PrinterControlAvailability, PrinterDriver, type Artifact, type PrinterStatus, type PrintJob } from '@workfort/proto';
import { createEffect, createSignal, onCleanup, Show } from 'solid-js';
import type { Client } from './client';
import { copy } from './copy';
import { isModel } from './preview';
import { Notice } from './ui';

const words = copy.queue;

/**
 * The files of a job: undefined until they are read, null if there is none to
 * see. Their IDs stand in for names that the caller may not read. Nothing is
 * read while `asks` says no.
 */
export function createFiles(client: Client, job: () => PrintJob | undefined, asks: () => boolean = () => true) {
  const [printable, setPrintable] = createSignal<Artifact | null | undefined>(undefined, { ownedWrite: true });
  const [source, setSource] = createSignal<Artifact | null | undefined>(undefined, { ownedWrite: true });
  let gone = false;
  onCleanup(() => {
    gone = true;
  });
  const read = async (id: string | undefined, set: (file: Artifact | null) => void) => {
    const file = id ? await client.jobFile(id) : undefined;
    if (!gone) set(file ?? null);
  };
  createEffect(() => (asks() ? job() : undefined), (j) => {
    if (!j) return;
    void read(j.printableArtifactId, (file) => setPrintable(file));
    void read(j.sourceArtifactId, (file) => setSource(file));
  });
  /** What shows the shape of the part: the source, or else the G-code. */
  const model = () => {
    for (const file of [source(), printable()]) {
      if (file === undefined) return undefined;
      if (file && isModel(file)) return file;
    }
    return null;
  };
  const name = () => printable()?.filename || job()?.printableArtifactId || '';
  return { name, source, model };
}

/**
 * Whether Developer Mode can be why a printer starts nothing. A Bambu Lab
 * printer either says that it is off, or doesn't say: then it is unavailable.
 */
export const needsDeveloperMode = (s: PrinterStatus | undefined) =>
  s?.driver === PrinterDriver.BAMBU_LAN &&
  (s.controlAvailability === PrinterControlAvailability.DEVELOPER_MODE_OFF || s.controlAvailability === PrinterControlAvailability.UNAVAILABLE);

/** What a person has to know before they do anything with the job. `refused`: its start was, for want of Developer Mode. */
export function JobNotice(props: { status: JobStatus; refused?: boolean }) {
  return (
    <>
      <Show when={props.refused}>
        <Notice color="error">{words.confirmDeveloperMode}</Notice>
      </Show>
      <Show when={props.status === JobStatus.AWAITING_CONFIRMATION}>
        <Notice color="warning" quiet>{words.awaitingNotice}</Notice>
      </Show>
      <Show when={props.status === JobStatus.DISPATCH_UNKNOWN}>
        <Notice color="error" quiet>{words.fenceNotice}</Notice>
      </Show>
    </>
  );
}
