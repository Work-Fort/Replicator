import { create, type DescMessage, type MessageShape } from '@bufbuild/protobuf';
import {
  ArtifactKind,
  ArtifactResponseSchema,
  ConfirmationChallengeResponseSchema,
  ConfirmStartRequestSchema,
  ConfirmStartResponseSchema,
  CreateDownloadLinkRequestSchema,
  DispatchReconciliationOutcome,
  DownloadLinkResponseSchema,
  EnqueueJobRequestSchema,
  fromWireJson,
  JobStatus,
  ListArtifactsResponseSchema,
  ListPrintersResponseSchema,
  MarkMaintenanceDoneResponseSchema,
  PrinterStatsResponseSchema,
  PrinterStatusResponseSchema,
  PrintJobResponseSchema,
  ReconcileDispatchUnknownRequestSchema,
  ReconcileDispatchUnknownResponseSchema,
  ReorderQueueRequestSchema,
  ReplicatorListJobsResponseSchema,
  ResumeJobRequestSchema,
  StorageUsageSchema,
  toWireJson,
  UpdatePrinterCredentialsRequestSchema,
  UpdatePrinterCredentialsResponseSchema,
  type Artifact,
  type ConfirmationChallenge,
  type PrinterStatsResponse,
  type PrinterStatus,
  type PrinterSummary,
  type PrintJob,
  type StorageUsage,
} from '@workfort/proto';

/**
 * An answer that isn't the one asked for, with status 0 when none came, and the
 * service's code for the reason if it gave one. It says nothing else on purpose:
 * a message could hold a signed link.
 */
export class RequestError extends Error {
  constructor(
    readonly status: number,
    readonly code = '',
  ) {
    super(`request failed (${status})`);
    this.name = 'RequestError';
  }
}

export interface Page<T> {
  items: T[];
  /** The token of the next page, "" on the last one. */
  next: string;
}

export const JOBS_PAGE = 50;
export const FILES_PAGE = 50;
export const BUCKETS_PAGE = 50;
/** The most that the service gives at once. */
const LARGEST_PAGE = 200;
/** Longer than an answer takes; a request that hangs is a lost connection. */
const TIMEOUT = 15_000;
/** The service tries a new access code at the printer first, for up to 50 seconds. */
const CREDENTIALS_TIMEOUT = 60_000;
/** How many requests go out at once when every printer is asked. */
const ASKED = 8;

export type Client = ReturnType<typeof createClient>;

/** What a file is stored as. */
export interface Upload {
  file: File;
  kind: ArtifactKind;
  /** "" for none. */
  printer: string;
}

/** A job to add to a queue. */
export interface NewJob {
  printable: string;
  /** "" for none. */
  source: string;
  bedType: string;
  bedLeveling: boolean;
  timelapse: boolean;
}

/** A printer, and what it does now. */
export interface FleetPrinter {
  summary: PrinterSummary;
  status: PrinterStatus | undefined;
}

/** The jobs that wait, in their order, and the version of the queue that has them so. */
export interface Waiting {
  version: bigint;
  jobs: PrintJob[];
}

/** Whether nothing was started for a job yet. */
export const isWaiting = (job: PrintJob) => job.status === JobStatus.QUEUED || job.status === JobStatus.AWAITING_CONFIRMATION;

/**
 * Replicator's API below `apiBase`, which Scope gives. What changes a queue or
 * a printer is sent once and never again by itself, and leaving the page
 * doesn't take it back.
 */
export function createClient(apiBase: string) {
  const base = `${apiBase.replace(/\/+$/, '')}/v1`;

  /** `read` takes what is needed from a good answer. A body is JSON, unless it is a form. */
  async function send<T>(method: string, path: string, read: (r: Response) => T | Promise<T>, signal: AbortSignal, body?: unknown): Promise<T> {
    const json = body !== undefined && !(body instanceof FormData);
    let status = 0;
    let code = '';
    try {
      const response = await fetch(base + path, {
        method,
        // The browser itself writes the type of a form, which has its boundary.
        headers: { Accept: 'application/json', ...(json ? { 'Content-Type': 'application/json' } : {}) },
        body: json ? JSON.stringify(body) : (body as FormData | undefined),
        credentials: 'same-origin', // Scope's proxy signs the user in
        cache: 'no-store',
        signal,
      });
      status = response.status;
      if (response.ok) return await read(response);
      code = problemCode(await response.json());
    } catch {
      // The reason may quote the answer, so it goes no further.
    }
    throw new RequestError(status, code);
  }

  const within = (signal?: AbortSignal) => {
    const limit = AbortSignal.timeout(TIMEOUT);
    return signal ? AbortSignal.any([signal, limit]) : limit;
  };

  const call = <D extends DescMessage>(schema: D, path: string, signal?: AbortSignal, body?: unknown): Promise<MessageShape<D>> =>
    send(body === undefined ? 'GET' : 'POST', path, async (r) => fromWireJson(schema, (await r.json()) as never), within(signal), body);

  const paged = (path: string, size: number, token: string, more: Record<string, string> = {}) => {
    const q = new URLSearchParams({ page_size: String(size), ...more });
    if (token) q.set('page_token', token);
    return `${path}?${q}`;
  };

  async function status(printer: string, signal?: AbortSignal): Promise<PrinterStatus> {
    const answer = await call(PrinterStatusResponseSchema, `/printers/${encodeURIComponent(printer)}/status`, signal);
    if (!answer.status) throw new RequestError(502);
    return answer.status;
  }

  const jobPath = (id: string, action: string) => `/jobs/${encodeURIComponent(id)}/${action}`;

  function jobsPage(printer: string, size: number, token: string, signal: AbortSignal) {
    // Without the prefix it is another service's message of the same name.
    return call(ReplicatorListJobsResponseSchema, paged(`/printers/${encodeURIComponent(printer)}/jobs`, size, token), signal);
  }

  // Few printers are behind a page of files, and each is asked for once.
  const names = new Map<string, Promise<string>>();
  // The same few files are behind many jobs.
  const files = new Map<string, Promise<Artifact | undefined>>();

  async function artifact(id: string, signal?: AbortSignal): Promise<Artifact> {
    const answer = await call(ArtifactResponseSchema, `/artifacts/${encodeURIComponent(id)}`, signal);
    if (!answer.artifact) throw new RequestError(502);
    return answer.artifact;
  }

  async function allPrinters(signal: AbortSignal): Promise<PrinterSummary[]> {
    const all: PrinterSummary[] = [];
    let token = '';
    do {
      const m = await call(ListPrintersResponseSchema, paged('/printers', LARGEST_PAGE, token), signal);
      all.push(...m.printers);
      // The same page again and again would never end.
      if (m.nextPageToken && m.nextPageToken === token) throw new RequestError(0);
      token = m.nextPageToken;
    } while (token);
    return all;
  }

  /** Every job of a printer that waits: a new order has to name them all. */
  async function waiting(printer: string, signal: AbortSignal): Promise<Waiting> {
    const jobs: PrintJob[] = [];
    let version: bigint | undefined;
    let token = '';
    do {
      const m = await jobsPage(printer, LARGEST_PAGE, token, signal);
      for (const job of m.jobs) {
        // Between two pages the queue may have changed.
        if (job.queueVersion !== (version ??= job.queueVersion)) throw new RequestError(409);
        if (isWaiting(job)) jobs.push(job);
      }
      // Those that ended come after the queue.
      token = m.jobs.at(-1)?.position ? m.nextPageToken : '';
    } while (token);
    return { version: version ?? 0n, jobs };
  }

  return {
    /** Every printer that the caller may read, to choose one from. */
    allPrinters,
    /** Every printer with what it does now, which is undefined where that can't be read. */
    async fleet(signal: AbortSignal): Promise<FleetPrinter[]> {
      const all = await allPrinters(signal);
      return each(all, async (summary) => ({ summary, status: await status(summary.printerId, signal).catch(() => undefined) }));
    },
    /** How many jobs wait at these printers together, or undefined when no queue can be read. */
    async waitingAt(printers: PrinterSummary[], signal: AbortSignal): Promise<number | undefined> {
      const counts = await each(printers, (p) => waiting(p.printerId, signal).then((w) => w.jobs.length, () => undefined));
      const known = counts.filter((n) => n !== undefined);
      return known.length > 0 ? known.reduce((sum, n) => sum + n, 0) : undefined;
    },
    status,
    /** What a printer has done, by the days of the viewer's time zone. */
    stats(printer: string, signal?: AbortSignal): Promise<PrinterStatsResponse> {
      const q = new URLSearchParams({ tz: Intl.DateTimeFormat().resolvedOptions().timeZone });
      return call(PrinterStatsResponseSchema, `/printers/${encodeURIComponent(printer)}/stats?${q}`, signal);
    },
    async maintenanceDone(printer: string, task: string): Promise<void> {
      await call(MarkMaintenanceDoneResponseSchema, `/printers/${encodeURIComponent(printer)}/maintenance/${encodeURIComponent(task)}/done`, undefined, {});
    },
    /**
     * Changes the access code of a printer that Replicator itself connects to, and
     * of no other. The code is secret: never log it. `force` saves it also when
     * the printer is unreachable.
     */
    async updateAccessCode(printer: string, accessCode: string, force: boolean): Promise<void> {
      const body = toWireJson(UpdatePrinterCredentialsRequestSchema, create(UpdatePrinterCredentialsRequestSchema, { accessCode, force }));
      const read = async (r: Response) => void fromWireJson(UpdatePrinterCredentialsResponseSchema, (await r.json()) as never);
      await send('POST', `/printers/${encodeURIComponent(printer)}/credentials`, read, AbortSignal.timeout(CREDENTIALS_TIMEOUT), body);
    },
    /** The jobs of a printer: its queue, then those that ended. */
    async jobs(printer: string, token: string, signal: AbortSignal): Promise<Page<PrintJob>> {
      const m = await jobsPage(printer, JOBS_PAGE, token, signal);
      return { items: m.jobs, next: m.nextPageToken };
    },
    async job(id: string, signal: AbortSignal): Promise<PrintJob> {
      const { job } = await call(PrintJobResponseSchema, `/jobs/${encodeURIComponent(id)}`, signal);
      if (!job) throw new RequestError(502);
      return job;
    },
    waiting,
    async enqueue(printer: string, { printable, source, bedType, bedLeveling, timelapse }: NewJob): Promise<void> {
      const job = create(EnqueueJobRequestSchema, {
        printableArtifactId: printable,
        sourceArtifactId: source || undefined,
        options: { bedType, bedLeveling, timelapse },
      });
      await call(PrintJobResponseSchema, `/printers/${encodeURIComponent(printer)}/jobs`, undefined, toWireJson(EnqueueJobRequestSchema, job));
    },
    async reorder(printer: string, version: bigint, jobIds: string[]): Promise<void> {
      const order = create(ReorderQueueRequestSchema, { expectedQueueVersion: version, jobIds });
      await call(ReplicatorListJobsResponseSchema, `/printers/${encodeURIComponent(printer)}/queue/reorder`, undefined, toWireJson(ReorderQueueRequestSchema, order));
    },
    /** What a person is to confirm before a start. Its token is secret: never log or show it. */
    async challenge(job: string, signal: AbortSignal): Promise<ConfirmationChallenge> {
      const { challenge } = await call(ConfirmationChallengeResponseSchema, jobPath(job, 'confirmation-challenge'), signal, {});
      if (!challenge) throw new RequestError(502);
      return challenge;
    },
    /**
     * Starts a print. Call it only when a person said, for this challenge, that
     * the bed is clear. The printer itself can still refuse the job that it returns.
     */
    async confirmStart(c: ConfirmationChallenge): Promise<PrintJob | undefined> {
      const start = create(ConfirmStartRequestSchema, {
        confirmationToken: c.confirmationToken,
        bedClearConfirmed: true,
        expectedQueueVersion: c.queueVersion,
        expectedConnectionGeneration: c.connectionGeneration,
        expectedPrintableSha256: c.printableSha256,
        expectedOptionsHash: c.optionsHash,
      });
      return (await call(ConfirmStartResponseSchema, jobPath(c.jobId, 'confirm-start'), undefined, toWireJson(ConfirmStartRequestSchema, start))).job;
    },
    async pause(job: string): Promise<void> {
      await call(PrintJobResponseSchema, jobPath(job, 'pause'), undefined, {});
    },
    /** Resumes the pause that the person was shown, and no later one. */
    async resume({ jobId, pause }: PrintJob): Promise<void> {
      const resume = create(ResumeJobRequestSchema, {
        expectedPauseGeneration: pause?.pauseGeneration,
        expectedConnectionGeneration: pause?.connectionGeneration,
      });
      await call(PrintJobResponseSchema, jobPath(jobId, 'resume'), undefined, toWireJson(ResumeJobRequestSchema, resume));
    },
    async cancel(job: string): Promise<void> {
      await call(PrintJobResponseSchema, jobPath(job, 'cancel'), undefined, {});
    },
    /** Says what a person found at the printer. */
    async reconcile({ jobId, printerId }: PrintJob, running: boolean, note: string): Promise<void> {
      const { RUNNING_ON_PRINTER, NOT_RUNNING_CLEAR_FENCE } = DispatchReconciliationOutcome;
      const found = create(ReconcileDispatchUnknownRequestSchema, { printerId, outcome: running ? RUNNING_ON_PRINTER : NOT_RUNNING_CLEAR_FENCE, note });
      await call(ReconcileDispatchUnknownResponseSchema, jobPath(jobId, 'reconcile-dispatch'), undefined, toWireJson(ReconcileDispatchUnknownRequestSchema, found));
    },
    async emergencyStop(printer: string): Promise<void> {
      await send('POST', `/printers/${encodeURIComponent(printer)}/emergency-stop`, () => undefined, within(), {});
    },
    async artifacts(token: string, signal: AbortSignal): Promise<Page<Artifact>> {
      const m = await call(ListArtifactsResponseSchema, paged('/artifacts', FILES_PAGE, token), signal);
      return { items: m.artifacts, next: m.nextPageToken };
    },
    /** Every file that the caller may read, to choose from. */
    async allArtifacts(signal: AbortSignal): Promise<Artifact[]> {
      const all: Artifact[] = [];
      let token = '';
      do {
        const m = await call(ListArtifactsResponseSchema, paged('/artifacts', LARGEST_PAGE, token), signal);
        all.push(...m.artifacts);
        token = m.nextPageToken;
      } while (token);
      return all;
    },
    artifact,
    /** The file of a job, or undefined if it is gone or the caller may not read it: a job gives no right to its files. */
    jobFile(id: string): Promise<Artifact | undefined> {
      let file = files.get(id);
      if (!file) {
        file = artifact(id).catch(() => {
          files.delete(id);
          return undefined;
        });
        files.set(id, file);
      }
      return file;
    },
    /** Stores a file. It may be large, so only `signal` ends it early. */
    async upload({ file, kind, printer }: Upload, signal: AbortSignal): Promise<void> {
      // The service reads the parts in this order, and the file has to be the last.
      const form = new FormData();
      form.append('kind', `ARTIFACT_KIND_${ArtifactKind[kind]}`);
      if (printer) form.append('printer_id', printer);
      form.append('file', file, file.name);
      await send('POST', '/artifacts', () => undefined, signal, form);
    },
    async deleteArtifact(id: string): Promise<void> {
      await send('DELETE', `/artifacts/${encodeURIComponent(id)}`, () => undefined, within());
    },
    /** What is stored, with a page of its buckets: those of `kind`, or all for "". */
    storageUsage(kind: string, token: string, signal: AbortSignal): Promise<StorageUsage> {
      return call(StorageUsageSchema, paged('/storage/usage', BUCKETS_PAGE, token, kind ? { bucket_kind: kind } : {}), signal);
    },
    /** A direct link to the bytes of a file. All of it is secret: never log or show it. */
    async downloadLink(artifact: string, disposition: 'inline' | 'attachment', signal?: AbortSignal): Promise<string> {
      const body = toWireJson(CreateDownloadLinkRequestSchema, create(CreateDownloadLinkRequestSchema, { disposition }));
      const { url } = await call(DownloadLinkResponseSchema, `/artifacts/${encodeURIComponent(artifact)}/download-link`, signal, body);
      if (!/^https?:\/\//i.test(url)) throw new RequestError(502);
      return url;
    },
    /** The name of a printer, or its ID if the caller may not read it or it has none. */
    printerName(printer: string): Promise<string> {
      let name = names.get(printer);
      if (!name) {
        name = status(printer).then(
          (s) => s.displayName || printer,
          () => {
            names.delete(printer);
            return printer;
          },
        );
        names.set(printer, name);
      }
      return name;
    },
  };
}

/** The code of a problem, and nothing that isn't one. */
function problemCode(problem: unknown): string {
  const code = (problem as { code?: unknown } | null)?.code;
  return typeof code === 'string' && /^[a-z][a-z0-9_]{0,63}$/.test(code) ? code : '';
}

/** Does `work` for each item, a few at once, and keeps their order. */
async function each<T, R>(items: T[], work: (item: T) => Promise<R>): Promise<R[]> {
  const done = new Array<R>(items.length);
  let next = 0;
  const run = async () => {
    for (let i = next++; i < items.length; i = next++) done[i] = await work(items[i]!);
  };
  await Promise.all(Array.from({ length: Math.min(ASKED, items.length) }, run));
  return done;
}

/** Reads a file directly from the storage, without anything that says who asks. */
export async function readFile(url: string, signal: AbortSignal): Promise<Blob> {
  let status = 0;
  try {
    const response = await fetch(url, { credentials: 'omit', referrerPolicy: 'no-referrer', cache: 'no-store', signal });
    status = response.status;
    if (response.ok) return await response.blob();
  } catch {
    // The reason may quote the link, so it goes no further.
  }
  throw new RequestError(status);
}
