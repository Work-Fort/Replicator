// The stored files. Their bytes come directly from the storage, by a link that
// is asked for when it is needed and kept nowhere.
import { ArtifactKind, type Artifact } from '@workfort/proto';
import { createSignal, For, onCleanup, Show } from 'solid-js';
import type { Client } from './client';
import { copy } from './copy';
import { on } from './events';
import { bytes, moment } from './format';
import { kindLabel } from './labels';
import { DeleteDialog, DetailsDialog, UploadDialog } from './manage';
import { Preview, previewOf } from './preview';
import { createList } from './query';
import { Button, Field, ListView, Notice } from './ui';

const words = copy.files;

export function Files(props: { client: Client }) {
  const list = createList<Artifact>(
    (a) => a.artifactId,
    (token, signal) => props.client.artifacts(token, signal),
  );
  const [shown, setShown] = createSignal<Artifact | undefined>(undefined, { ownedWrite: true });
  const [uploading, setUploading] = createSignal(false, { ownedWrite: true });
  let heading!: HTMLHeadingElement;
  const drop = (id: string) => {
    list.drop(id);
    // The focus was in the card, which is gone. The heading takes none until the dialog has closed.
    setTimeout(() => heading.focus());
  };
  return (
    <void-section>
      <void-section-head>
        <h2 tabindex="-1" ref={heading}>
          {words.heading}
        </h2>
        <void-actions>
          <Button variant="filled" onPress={() => setUploading(true)}>
            {words.upload}
          </Button>
          <Button onPress={list.refresh}>{words.refresh}</Button>
        </void-actions>
      </void-section-head>
      <ListView list={list} words={words}>
        <For each={list.state().items ?? []} keyed={(a: Artifact) => a.artifactId}>
          {(file) => <FileCard client={props.client} file={file()} onPreview={() => setShown(file())} onDeleted={() => drop(file().artifactId)} />}
        </For>
      </ListView>
      <Show when={shown()} keyed>
        {(file) => <Preview client={props.client} file={file} onClose={() => setShown(undefined)} />}
      </Show>
      <Show when={uploading()}>
        <UploadDialog
          client={props.client}
          onClose={() => setUploading(false)}
          onDone={() => {
            setUploading(false);
            list.refresh();
          }}
        />
      </Show>
    </void-section>
  );
}

function FileCard(props: { client: Client; file: Artifact; onPreview: () => void; onDeleted: () => void }) {
  const [failed, setFailed] = createSignal(false, { ownedWrite: true });
  const [busy, setBusy] = createSignal(false, { ownedWrite: true });
  const [printer, setPrinter] = createSignal(props.file.printerId ?? copy.missing, { ownedWrite: true });
  const [dialog, setDialog] = createSignal<'details' | 'delete' | undefined>(undefined, { ownedWrite: true });
  let gone = false;
  onCleanup(() => {
    gone = true;
  });
  if (props.file.printerId) {
    void props.client.printerName(props.file.printerId).then((name) => {
      if (!gone) setPrinter(name);
    });
  }
  const download = async () => {
    setBusy(true);
    setFailed(false);
    try {
      const url = await props.client.downloadLink(props.file.artifactId, 'attachment');
      if (!gone) save(url);
    } catch {
      if (!gone) setFailed(true);
    } finally {
      if (!gone) setBusy(false);
    }
  };
  return (
    <void-card variant="bordered" padding="sm">
      <void-card-header>
        <void-card-title>{props.file.filename}</void-card-title>
        <void-actions>
          <Show when={previewOf(props.file)}>
            <Button size="sm" label={`${words.preview} ${props.file.filename}`} onPress={props.onPreview}>
              {words.preview}
            </Button>
          </Show>
          <Button size="sm" label={`${words.download} ${props.file.filename}`} disabled={busy()} onPress={() => void download()}>
            {words.download}
          </Button>
          <void-dropdown-menu align="end">
            <void-dropdown-menu-trigger>
              <void-button variant="outline" size="sm" aria-label={`${copy.moreActions} ${props.file.filename}`}>
                ⋯
              </void-button>
            </void-dropdown-menu-trigger>
            <void-dropdown-menu-content>
              <void-dropdown-menu-item value="details" ref={on('void-select', () => setDialog('details'))}>
                {words.details}
              </void-dropdown-menu-item>
              <void-dropdown-menu-item value="delete" destructive ref={on('void-select', () => setDialog('delete'))}>
                {words.delete}
              </void-dropdown-menu-item>
            </void-dropdown-menu-content>
          </void-dropdown-menu>
        </void-actions>
      </void-card-header>
      <void-card-body>
        <void-stack>
          <void-description-list layout="grid" columns="4">
            <dl>
              <Field label={words.type}>{kindLabel(props.file.kind ?? ArtifactKind.UNSPECIFIED)}</Field>
              <Field label={words.size}>{bytes(props.file.sizeBytes)}</Field>
              <Field label={words.uploaded}>{moment(props.file.createdAt)}</Field>
              <Field label={words.printer}>{printer()}</Field>
            </dl>
          </void-description-list>
          <Show when={failed()}>
            <Notice color="error">{words.downloadError}</Notice>
          </Show>
          <Show when={dialog() === 'details'}>
            <DetailsDialog client={props.client} file={props.file} printer={printer()} onClose={() => setDialog(undefined)} />
          </Show>
          <Show when={dialog() === 'delete'}>
            <DeleteDialog client={props.client} file={props.file} onClose={() => setDialog(undefined)} onDone={props.onDeleted} />
          </Show>
        </void-stack>
      </void-card-body>
    </void-card>
  );
}

/** Has the browser save what an attachment link gives. In a tab of its own, so that a refusal by the storage doesn't replace the page. */
function save(url: string): void {
  const a = document.createElement('a');
  a.href = url;
  a.target = '_blank';
  a.rel = 'noopener noreferrer';
  a.click();
}
