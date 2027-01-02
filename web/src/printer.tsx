// The page of one printer: what it does now, what it has done, and its care.
// It has no control of a print.
import {
  LinkPhase,
  ObservationFreshness,
  PrinterControlAvailability,
  PrinterState,
  type DailyPrintTime,
  type MaintenanceItem,
  type PrinterDriver,
  type PrinterSpool,
  type PrinterStatsResponse,
  type PrinterStatus,
  type PrinterTopUsers,
} from '@workfort/proto';
import type { JSX } from '@solidjs/web';
import { createEffect, createMemo, createSignal, For, onCleanup, Show } from 'solid-js';
import { PrintTimeChart } from './chart';
import type { Client } from './client';
import { copy } from './copy';
import { AccessCodeDialog, askDesktop, codeKeeper } from './credentials';
import { day, degrees, efficiency, exactTime, grouped, hours, layerOf, percent, since, timeLeft, weight } from './format';
import { BackIcon, WarningIcon } from './icons';
import { driverLabel, stateLabel, unitLabel } from './labels';
import { createSources, Live, POLL } from './live';
import { createQuery } from './query';
import { Thumbnail, type Stills } from './thumbnail';
import { Alerts, Button, Link, Notice, State, type Go } from './ui';

const words = copy.printer;
/** How often the statistics are read: they change slowly. */
export const STATS_POLL = 60_000;
/** From here on a spool is almost empty, in grams. */
const LOW = 100;

const isActive = (s: PrinterStatus | undefined) => s?.state === PrinterState.PRINTING || s?.state === PrinterState.PAUSED;
/** Whether what the printer said last still holds. */
const isConnected = (s: PrinterStatus | undefined) => s?.link?.phase === LinkPhase.UP && s.state !== PrinterState.OFFLINE;

export function PrinterPage(props: { client: Client; stills: Stills; go: Go; id: string; live: boolean }) {
  const { client, id } = props;
  const status = createQuery(
    () => id,
    (signal) => client.status(id, signal),
    POLL,
  );
  const stats = createQuery(
    () => (props.live ? undefined : id),
    (signal) => client.stats(id, signal),
    STATS_POLL,
  );
  // The name stays when one answer is lost.
  const [last, setLast] = createSignal<PrinterStatus | undefined>(undefined, { ownedWrite: true });
  createEffect(
    () => status.answer().data,
    (s) => {
      if (s) setLast(s);
    },
  );
  const now = () => status.answer().data;
  const name = () => last()?.displayName || id;
  // Only while it prints is there something to look for.
  const sources = createSources(client, id, () => (isActive(now()) ? (now()?.progress?.jobName ?? '') : undefined));
  // So does what the user may do: a lost answer must not close a window with a code in it.
  const [mayConfigure, setMayConfigure] = createSignal(false, { ownedWrite: true });
  createEffect(
    () => stats.answer().data,
    (s) => {
      if (s) setMayConfigure(s.canConfigure);
    },
  );

  const [dialog, setDialog] = createSignal<'update' | 'again' | undefined>(undefined, { ownedWrite: true });
  // Said in place of the button, once WorkFort Desktop didn't answer.
  const [elsewhere, setElsewhere] = createSignal(false, { ownedWrite: true });
  const keeper = () => (mayConfigure() ? codeKeeper(last()?.managementMode) : undefined);
  const updateCode = () => {
    if (keeper() === 'page') setDialog('update');
    else if (keeper() === 'desktop' && !askDesktop(id)) setElsewhere(true);
  };
  const CodeButton = (button: { short?: boolean }) => (
    <Show
      when={keeper() === 'desktop' && elsewhere()}
      fallback={
        <Button label={copy.credentials.updateTitle} onPress={updateCode}>
          <span>
            {copy.credentials.update[0]}
            <span class={button.short ? 'rp-wide' : undefined}>{copy.credentials.update[1]}</span>
          </span>
        </Button>
      }
    >
      <p class="rp-muted" role="status">
        {copy.credentials.bridged}
      </p>
    </Show>
  );
  // A later answer may say that somebody else keeps the code, or that the user may no longer change it.
  const open = () => (keeper() === 'page' ? dialog() : undefined);
  const reason = () => now()?.link?.reason;

  return (
    <article class="rp-page" data-printer={id} aria-label={name()}>
      <header class="rp-head">
        <div>
          <div class="rp-crumbs rp-muted">
            <Show
              when={props.live}
              fallback={
                <Link go={props.go} to={{ view: 'printers' }} class="rp-back">
                  <BackIcon />
                  {copy.printers.heading}
                </Link>
              }
            >
              <Link go={props.go} to={{ view: 'printers', printer: id }} class="rp-back">
                <BackIcon />
                {name()}
              </Link>
            </Show>
          </div>
          <Show when={last()}>
            <div class="rp-title">
              <h1>{props.live ? words.liveView : name()}</h1>
              <Show when={!props.live}>
                <span class="rp-muted">{driverLabel(last()!.driver)}</span>
              </Show>
            </div>
          </Show>
        </div>
        <Show when={now()}>{(s) => <State label={stateLabel(s().state)} />}</Show>
      </header>
      <Show when={!now() && !status.answer().failed}>
        <void-skeleton aria-busy="true" />
      </Show>
      <Show when={status.answer().failed}>
        <Notice color="error" onRetry={status.reload}>
          {copy.printers.error}
        </Notice>
      </Show>
      <Show when={props.live}>
        <Show when={now()}>
          {(s) => (
            <Show when={isActive(s())} fallback={<p>{words.nothingPrinting}</p>}>
              <Live client={client} status={s()} sources={sources()} />
            </Show>
          )}
        </Show>
      </Show>
      <Show when={!props.live}>
        <Show when={reason() === 'unauthorized'}>
          <TopNotice color="error" title={words.refusedTitle} body={words.refusedBody}>
            <Show when={keeper()}>
              <CodeButton />
            </Show>
          </TopNotice>
        </Show>
        <Show when={reason() === 'serial_mismatch'}>
          <TopNotice color="error" title={words.mismatchTitle} body={words.mismatchBody}>
            <Show when={keeper() === 'page'}>
              <Button onPress={() => setDialog('again')}>{copy.credentials.again}</Button>
            </Show>
          </TopNotice>
        </Show>
        <Show when={now()?.controlAvailability === PrinterControlAvailability.DEVELOPER_MODE_OFF}>
          <TopNotice color="caution" title={words.watchTitle} body={words.watchBody}>
            <Button onPress={status.reload}>{copy.tryAgain}</Button>
          </TopNotice>
        </Show>
        <Show when={now()}>
          {(s) => (
            <>
              <Alerts codes={s().exceptionCodes} />
              <Current status={s()} client={client} stills={props.stills} sources={sources()} onLive={() => props.go.to({ view: 'printers', printer: id, live: true })} />
            </>
          )}
        </Show>
        <Show when={stats.answer().failed}>
          <Notice color="error" onRetry={stats.reload}>
            {words.statsError}
          </Notice>
        </Show>
        <Show when={stats.answer().data}>
          {(s) => (
            <>
              <Spools spools={s().spools} driver={last()?.driver} live={isConnected(now())} />
              <Cards stats={s()} />
              <div class="rp-charts" data-alone={s().topUsers ? undefined : ''}>
                <section class="rp-box">
                  <h2>{words.perDay}</h2>
                  <Show when={hasDays(s())} fallback={<p class="rp-muted">{s().printsTotal === 0n ? words.noPrints : words.notKnown}</p>}>
                    <PrintTimeChart days={s().dailyPrintTime} />
                  </Show>
                </section>
                {/* Absent: the caller may not know who prints, and isn't told that there is something to know. */}
                <Show when={s().topUsers}>{(top) => <People top={top()} prints={s().printsTotal} />}</Show>
              </div>
              <Show when={s().maintenance.length > 0 || keeper()}>
                <section class="rp-box rp-tasks">
                  <h2>{words.maintenance}</h2>
                  <ul>
                    <For each={s().maintenance} keyed={(t: MaintenanceItem) => t.taskId}>
                      {(task) => <Task client={client} printer={id} task={task()} mayDo={s().canConfigure} onDone={stats.reload} />}
                    </For>
                    <Show when={keeper()}>
                      <li data-access-code>
                        <div>
                          <div>{words.accessCode}</div>
                          <Show when={s().credentialsUpdatedAt}>
                            <div class="rp-muted">
                              {words.updated} {day(s().credentialsUpdatedAt)}
                            </div>
                          </Show>
                        </div>
                        <CodeButton short />
                      </li>
                    </Show>
                  </ul>
                </section>
              </Show>
            </>
          )}
        </Show>
      </Show>
      <Show when={open()} keyed>
        {(which) => (
          <AccessCodeDialog
            client={client}
            printer={{ id, name: name(), driver: last()!.driver }}
            again={which === 'again'}
            onClose={() => setDialog(undefined)}
            onDone={() => {
              setDialog(undefined);
              status.reload();
              stats.reload();
            }}
          />
        )}
      </Show>
    </article>
  );
}

function TopNotice(props: { color: 'error' | 'caution'; title: string; body: string; children?: JSX.Element }) {
  return (
    <void-alert class="rp-notice" color={props.color} hide-icon>
      <WarningIcon />
      <div>
        <void-alert-title>{props.title}</void-alert-title>
        <void-alert-description>{props.body}</void-alert-description>
      </div>
      <void-alert-actions>{props.children}</void-alert-actions>
    </void-alert>
  );
}

/** Whether there are days to draw. Without a print they are all empty. */
const hasDays = (s: { dailyPrintTime: DailyPrintTime[]; printsTotal?: bigint }) =>
  s.printsTotal === 0n ? s.dailyPrintTime.some((d) => d.durationS > 0n) : s.dailyPrintTime.length > 0;

/** What the printer does, in one line. */
function Current(props: { status: PrinterStatus; client: Client; stills: Stills; sources: ReturnType<ReturnType<typeof createSources>>; onLive: () => void }) {
  const s = () => props.status;
  const progress = () => (isActive(s()) ? s().progress : undefined);
  const facts = () => {
    const p = progress();
    if (!p) return '';
    return [layerOf(p), timeLeft(p.remainingSeconds)].filter(Boolean).join(' · ');
  };
  const title = () => {
    if (isActive(s())) return progress()?.jobName || props.sources?.[0]?.filename || stateLabel(s().state).text;
    // Of a printer that can't be reached nobody knows whether it prints.
    if (s().state !== PrinterState.OFFLINE) return words.nothingPrinting;
    return s().freshness === ObservationFreshness.STALE ? words.offlineNotice : words.unavailableNotice;
  };
  const heat = () =>
    [
      { name: words.nozzle, c: s().nozzleTemp?.currentC },
      { name: words.bed, c: s().bedTemp?.currentC },
      { name: words.chamber, c: s().chamberTemp?.currentC },
    ].filter((t) => t.c !== undefined);
  return (
    <section class="rp-box rp-current" data-current>
      {/* The model shows the part better than the G-code, which comes first for the large view. */}
      <Show when={isActive(s()) && props.sources?.at(-1)}>
        {(file) => (
          <div class="rp-picture">
            <Thumbnail client={props.client} stills={props.stills} file={file()} seen />
          </div>
        )}
      </Show>
      <div class="rp-doing">
        <div class="rp-line">
          <h2>{title()}</h2>
          <Show when={facts()}>
            <span class="rp-muted">{facts()}</span>
          </Show>
        </div>
        <Show when={progress()?.percent !== undefined}>
          <div class="rp-bar">
            <span>{percent(progress()!.percent!)}</span>
            <void-progress aria-label={copy.live.progress} color={s().state === PrinterState.PAUSED ? 'caution' : 'info'} prop:value={progress()!.percent!} />
          </div>
        </Show>
      </div>
      <Show when={heat().length > 0}>
        <div class="rp-heat">
          <For each={heat()} keyed={(t) => t.name}>
            {(t) => (
              <div data-heat>
                <span class="rp-muted">{t().name}</span> <strong>{degrees(t().c!)}</strong>
              </div>
            )}
          </For>
        </div>
      </Show>
      {/* No printer's camera is in the API yet, so without a model there is nothing to open. */}
      <Show when={isActive(s()) && props.sources}>
        <Button onPress={() => props.onLive()}>{words.liveView}</Button>
      </Show>
    </section>
  );
}

/** A colour that can be nothing else. */
const colorOf = (color: string) => (/^(#[0-9a-f]{3,8}|[a-z]{3,30})$/i.test(color) ? color : undefined);

/** What a slot says of its spool. */
export function spoolView(s: Pick<PrinterSpool, 'name' | 'material' | 'brand' | 'capacityG' | 'usedG' | 'finished'>) {
  const known = s.name !== '' || s.material !== '';
  const left = s.capacityG > 0 ? Math.max(0, s.capacityG - s.usedG) : undefined;
  const bar = !known ? undefined : s.finished ? 0 : left === undefined ? undefined : Math.min(100, (100 * left) / s.capacityG);
  return {
    name: s.name || s.material || words.unknownFilament,
    // The material isn't said twice when it stands in for the name.
    of: [s.brand, s.name ? s.material : ''].filter(Boolean).join(' '),
    bar,
    amount: s.finished ? words.usedUp : known && left !== undefined ? `${words.about} ${Math.round(left)} g ${words.left}` : '',
    low: s.finished || (left !== undefined && left <= LOW),
  };
}

/** `live`: the printer is connected, so the slot in use is known. */
function Spools(props: { spools: PrinterSpool[]; driver: PrinterDriver | undefined; live: boolean }) {
  const units = createMemo(() => {
    const all = new Map<number, PrinterSpool[]>();
    for (const s of props.spools) all.set(s.unitId, [...(all.get(s.unitId) ?? []), s]);
    return [...all].map(([id, slots]) => ({ id, name: slots[0]!.unitName || unitLabel(props.driver, id), slots }));
  });
  return (
    <Show when={props.spools.length > 0}>
      <section class="rp-box rp-spools">
        <h2>{words.spools}</h2>
        <For each={units()} keyed={(u) => u.id}>
          {(unit) => (
            <>
              <Show when={units().length > 1}>
                <h3 class="rp-muted">{unit().name}</h3>
              </Show>
              <ul class="rp-slots">
                <For each={unit().slots} keyed={(s: PrinterSpool) => s.slotNumber}>
                  {(slot) => <Slot slot={slot()} live={props.live} />}
                </For>
              </ul>
            </>
          )}
        </For>
      </section>
    </Show>
  );
}

function Slot(props: { slot: PrinterSpool; live: boolean }) {
  const s = () => props.slot;
  const inUse = () => props.live && s().present && s().inUse;
  const view = () => spoolView(s());
  return (
    <li class="rp-slot" data-used={inUse() ? '' : undefined}>
      <div class="rp-line">
        <span class="rp-muted">
          {words.slot} {s().slotNumber}
        </span>
        <Show when={inUse()}>
          <State label={{ text: words.inUse, color: 'info' }} />
        </Show>
      </div>
      <Show when={s().present} fallback={<div class="rp-muted">{words.empty}</div>}>
        <div class="rp-filament">
          <span class="rp-swatch" aria-hidden="true" style={{ 'background-color': colorOf(s().color) }} />
          <div>
            <div data-filament>{view().name}</div>
            <div class="rp-muted">{view().of}</div>
          </div>
        </div>
        <Show when={view().bar !== undefined}>
          <void-progress aria-label={view().name} color={view().low ? 'caution' : undefined} prop:value={view().bar!} />
        </Show>
        <Show when={view().amount}>
          <div class={view().low ? 'rp-warn' : 'rp-muted'}>{view().amount}</div>
        </Show>
      </Show>
    </li>
  );
}

function Cards(props: { stats: PrinterStatsResponse }) {
  const s = () => props.stats;
  const lost = () => s().filamentEfficiency;
  const share = () => efficiency(lost());
  /** No prints used no filament, also when the printer has no number for it. */
  const filament = () => s().filamentTotalG ?? (s().printsTotal === 0n ? 0 : undefined);
  return (
    <div class="rp-cards">
      <Card label={words.printTime} value={s().printTimeTotalS === undefined ? undefined : exactTime(s().printTimeTotalS!)}>
        <Show when={s().printTimeCountedSince} fallback={<Show when={s().printTime30dS !== undefined}><Recent seconds={s().printTime30dS!} /></Show>}>
          {since(s().printTimeCountedSince)}
        </Show>
      </Card>
      <Card label={words.prints} value={s().printsTotal === undefined ? undefined : grouped(s().printsTotal!)}>
        {since(s().printsCountedSince)}
      </Card>
      <Card label={words.efficiency} value={share() === undefined ? undefined : percent(share()!)}>
        <div class="rp-lost">
          <span>
            {weight(lost()!.failedG)} {words.failed}
          </span>
          <span class="rp-wide"> · </span>
          <span>
            {weight(lost()!.supportsG)} {words.supports}
          </span>
          <Show when={lost()!.purgeG > 0}>
            <span class="rp-change">
              {weight(lost()!.purgeG)} {words.colorChanges}
            </span>
          </Show>
        </div>
      </Card>
      <Card label={words.filamentPrinted} value={filament() === undefined ? undefined : weight(filament()!)}>
        {since(s().filamentCountedSince)}
      </Card>
    </div>
  );
}

/** "140 h in the last 30 days", and shorter on a phone. */
function Recent(props: { seconds: bigint }) {
  const [before, middle, after] = words.in30Days;
  return (
    <>
      {hours(props.seconds)} {before}
      <span class="rp-wide">{middle}</span>
      {after}
    </>
  );
}

/** One number. What isn't known is said so, and never as 0; then there is nothing more to say. */
function Card(props: { label: string; value: string | undefined; children: JSX.Element }) {
  return (
    <section class="rp-box rp-card" data-card={props.label}>
      <span class="rp-muted">{props.label}</span>
      <Show when={props.value !== undefined} fallback={<span class="rp-unknown">{words.notKnown}</span>}>
        <strong>{props.value}</strong>
        <div class="rp-muted">{props.children}</div>
      </Show>
    </section>
  );
}

const HUES = 6;
/** A colour for each name, by the name, and the next one that is free when two would get the same. */
export function huesOf(names: string[]): number[] {
  const taken = new Set<number>();
  return names.map((name) => {
    let hue = [...name].reduce((sum, c) => (sum * 31 + c.codePointAt(0)!) % 9973, 7) % HUES;
    while (taken.has(hue) && taken.size < HUES) hue = (hue + 1) % HUES;
    taken.add(hue);
    return hue;
  });
}

/** `prints`: how many there were, with those that nobody is known for; undefined if that is unknown. */
function People(props: { top: PrinterTopUsers; prints: bigint | undefined }) {
  const people = () => props.top.entries.slice(0, 5);
  const hues = () => huesOf(people().map((p) => p.displayName));
  const nobody = () => (props.prints === undefined ? words.notKnown : props.prints > 0n ? words.notKnownWho : words.noPrints);
  const most = () => people().reduce((max, p) => Math.max(max, Number(p.durationS)), 1);
  return (
    <section class="rp-box" data-people>
      <div>
        <h2>{words.topUsers}</h2>
        <Show when={people().length > 0 && props.top.countedSince}>
          <p class="rp-muted">{since(props.top.countedSince)}</p>
        </Show>
      </div>
      <Show when={people().length > 0} fallback={<p class="rp-muted">{nobody()}</p>}>
        <ul class="rp-people">
          {/* Two people may have one name, so a place in the list is what tells them apart. */}
          <For each={people()} keyed={false}>
            {(person, i) => (
              <li>
                <void-avatar aria-hidden="true" initials={[...person().displayName][0]?.toUpperCase() ?? ''} data-hue={hues()[i]} />
                <span class="rp-person" title={person().displayName}>
                  {person().displayName}
                </span>
                <void-progress aria-hidden="true" prop:value={(100 * Number(person().durationS)) / most()} />
                <span>{hours(person().durationS)}</span>
              </li>
            )}
          </For>
        </ul>
      </Show>
    </section>
  );
}

function Task(props: { client: Client; printer: string; task: MaintenanceItem; mayDo: boolean; onDone: () => void }) {
  const t = () => props.task;
  const [state, setState] = createSignal<'ready' | 'busy' | 'failed'>('ready', { ownedWrite: true });
  let gone = false;
  onCleanup(() => {
    gone = true;
  });
  const done = async () => {
    if (state() === 'busy') return;
    setState('busy');
    try {
      await props.client.maintenanceDone(props.printer, t().taskId);
      if (gone) return;
      setState('ready');
      props.onDone();
    } catch {
      if (!gone) setState('failed');
    }
  };
  const due = () => {
    const left = t().dueInHours;
    return left === undefined ? '' : `${words.dueIn} ${grouped(left)} ${left === 1n ? words.printHour : words.printHours}`;
  };
  return (
    <li data-task={t().taskId}>
      <div>
        <div>{t().label}</div>
        <Show when={t().dueNow} fallback={<Show when={due()}><div class="rp-muted">{due()}</div></Show>}>
          <div class="rp-warn">{words.dueNow}</div>
        </Show>
      </div>
      <Show when={props.mayDo}>
        {/* After a failure the button itself says what to do. */}
        <Button color={state() === 'failed' ? 'error' : undefined} disabled={state() === 'busy'} label={`${state() === 'failed' ? copy.tryAgain : words.markDone}: ${t().label}`} onPress={() => void done()}>
          {state() === 'failed' ? copy.tryAgain : words.markDone}
        </Button>
      </Show>
    </li>
  );
}
