// How much the stored files take up. Only what the service sent is shown: a
// count that it left out is not 0, and rows are never added up.
import type { StorageBucket, StorageUsage } from '@workfort/proto';
import { createSignal, For, Show } from 'solid-js';
import type { Client } from './client';
import { copy } from './copy';
import { on } from './events';
import { bytes, moment } from './format';
import { createList } from './query';
import { Button, Field, ListView, Notice } from './ui';

const words = copy.storage;

const size = (n: bigint | undefined) => (n === undefined ? copy.missing : bytes(n));

/** A kind that this build doesn't know is shown as it is. */
function bucketKind(kind: string): string {
  if (kind === 'printer') return words.kindPrinter;
  return kind === 'unassigned' ? words.kindUnassigned : kind;
}

export function Storage(props: { client: Client }) {
  const [usage, setUsage] = createSignal<StorageUsage | undefined>(undefined, { ownedWrite: true });
  let kind = '';
  const list = createList<StorageBucket>(
    (b) => `${b.kind}/${b.id}`,
    async (token, signal) => {
      const answer = await props.client.storageUsage(kind, token, signal);
      if (!signal.aborted) setUsage(answer);
      return { items: answer.buckets, next: answer.nextPageToken };
    },
  );
  const filter = on<{ value: string }>('void-change', ({ value }) => {
    kind = value;
    list.restart();
  });
  return (
    <void-section>
      <void-section-head>
        <h2>{words.heading}</h2>
        <void-actions>
          <void-select aria-label={words.filterLabel} ref={filter}>
            <select>
              <option value="">{words.filterAll}</option>
              <option value="printer">{words.filterPrinter}</option>
              <option value="unassigned">{words.filterUnassigned}</option>
            </select>
          </void-select>
          <Button onPress={list.refresh}>{words.refresh}</Button>
        </void-actions>
      </void-section-head>
      <Show when={usage()}>{(u) => <Totals usage={u()} />}</Show>
      <ListView list={list} words={words}>
        <void-card-grid style={{ '--void-card-grid-min': 'min(20rem, 100%)' }}>
          <For each={list.state().items ?? []} keyed={(b: StorageBucket) => `${b.kind}/${b.id}`}>
            {(bucket) => <Bucket bucket={bucket()} />}
          </For>
        </void-card-grid>
      </ListView>
    </void-section>
  );
}

function Totals(props: { usage: StorageUsage }) {
  const totals = () => (props.usage.fortTotalsWithheld ? undefined : props.usage.fortTotals);
  return (
    <void-stack>
      <void-description-list layout="grid" columns="4">
        <dl>
          <Field label={words.visibleTotal}>{size(props.usage.visibleLiveBytes)}</Field>
          <Show when={totals()}>
            {(t) => (
              <>
                <Field label={words.fortTotal}>{size(t().liveBytes)}</Field>
                <Field label={words.reclaimable}>{size(t().estimatedReclaimableBytes)}</Field>
                <Field label={words.pendingCleanup}>{size(t().pendingGcBytes)}</Field>
              </>
            )}
          </Show>
          <Field label={words.asOf}>{moment(props.usage.asOf)}</Field>
        </dl>
      </void-description-list>
      <Show when={props.usage.fortTotalsWithheld}>
        <Notice color="info" quiet>{words.totalsWithheld}</Notice>
      </Show>
    </void-stack>
  );
}

function Bucket(props: { bucket: StorageBucket }) {
  const b = () => props.bucket;
  return (
    <void-card variant="bordered" padding="sm">
      <void-card-header>
        <void-card-title>{b().name || (b().kind === 'unassigned' ? words.kindUnassigned : b().id)}</void-card-title>
      </void-card-header>
      <void-card-body>
        <void-description-list>
          <dl>
            <Field label={words.bucketKind}>{bucketKind(b().kind)}</Field>
            <Field label={words.used}>{size(b().liveBytes)}</Field>
            {/* Left out for a caller who may not know it: then nothing says that there is one. */}
            <Show when={b().estimatedReclaimableBytes !== undefined}>
              <Field label={words.reclaimable}>{size(b().estimatedReclaimableBytes)}</Field>
            </Show>
          </dl>
        </void-description-list>
      </void-card-body>
    </void-card>
  );
}
