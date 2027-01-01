// What the queue and its dialogs share about a job.
import { JobStatus, type Artifact, type PrintJob } from '@workfort/proto';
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

/** What a person has to know before they do anything with the job. */
export function JobNotice(props: { status: JobStatus }) {
  return (
    <>
      <Show when={props.status === JobStatus.AWAITING_CONFIRMATION}>
        <Notice color="warning" quiet>{words.awaitingNotice}</Notice>
      </Show>
      <Show when={props.status === JobStatus.DISPATCH_UNKNOWN}>
        <Notice color="error" quiet>{words.fenceNotice}</Notice>
      </Show>
    </>
  );
}
