// The contract's values in words. A value that this build doesn't know reads
// like UNSPECIFIED, and never as connected or current.
import { ArtifactKind, JobStatus, LinkPhase, ObservationFreshness, PrinterDriver, PrinterState } from '@workfort/proto';

// Not `default`: it is the accent, which may be green and look like all is well.
export type Color = 'error' | 'warning' | 'caution' | 'success' | 'info';
export interface Label {
  text: string;
  color: Color;
}

export function driverLabel(driver: PrinterDriver): string {
  switch (driver) {
    case PrinterDriver.ELEGOO_CC2:
      return 'Elegoo Centauri Carbon 2';
    case PrinterDriver.FAKE:
      return 'Simulated printer';
    default:
      return 'Unknown driver';
  }
}

export function linkLabel(phase: LinkPhase | undefined): Label {
  switch (phase) {
    case LinkPhase.UP:
      return { text: 'Connected', color: 'success' };
    case LinkPhase.CONNECTING:
      return { text: 'Connecting', color: 'info' };
    default:
      return { text: 'Disconnected', color: 'error' };
  }
}

export function freshnessLabel(freshness: ObservationFreshness): Label {
  switch (freshness) {
    case ObservationFreshness.FRESH:
      return { text: 'Live', color: 'success' };
    case ObservationFreshness.STALE:
      return { text: 'Stale', color: 'warning' };
    default:
      return { text: 'Unavailable', color: 'caution' };
  }
}

export function stateLabel(state: PrinterState): Label {
  switch (state) {
    case PrinterState.IDLE:
      return { text: 'Idle', color: 'info' };
    case PrinterState.PREPARING:
      return { text: 'Preparing', color: 'info' };
    case PrinterState.PRINTING:
      return { text: 'Printing', color: 'info' };
    case PrinterState.PAUSED:
      return { text: 'Paused', color: 'warning' };
    case PrinterState.COMPLETED:
      return { text: 'Completed', color: 'success' };
    case PrinterState.STOPPED:
      return { text: 'Stopped', color: 'caution' };
    case PrinterState.ERROR:
      return { text: 'Error', color: 'error' };
    case PrinterState.OFFLINE:
      return { text: 'Offline', color: 'error' };
    default:
      return { text: 'Unknown', color: 'caution' };
  }
}

export function jobLabel(status: JobStatus): Label {
  switch (status) {
    case JobStatus.QUEUED:
      return { text: 'Queued', color: 'info' };
    case JobStatus.AWAITING_CONFIRMATION:
      return { text: 'Waiting for bed check', color: 'warning' };
    case JobStatus.DISPATCHING:
      return { text: 'Starting', color: 'info' };
    case JobStatus.PRINTING:
      return { text: 'Printing', color: 'info' };
    case JobStatus.PAUSED:
      return { text: 'Paused', color: 'warning' };
    case JobStatus.COMPLETED:
      return { text: 'Completed', color: 'success' };
    case JobStatus.FAILED:
      return { text: 'Failed', color: 'error' };
    case JobStatus.CANCELLED:
      return { text: 'Cancelled', color: 'caution' };
    case JobStatus.DISPATCH_UNKNOWN:
      return { text: 'Needs check', color: 'warning' };
    default:
      return { text: 'Unknown', color: 'caution' };
  }
}

export function kindLabel(kind: ArtifactKind): string {
  switch (kind) {
    case ArtifactKind.MODEL_STL:
      return 'STL model';
    case ArtifactKind.MODEL_3MF:
      return '3MF model';
    case ArtifactKind.MODEL_STEP:
      return 'STEP model';
    case ArtifactKind.GCODE:
      return 'G-code';
    case ArtifactKind.TIMELAPSE:
      return 'Timelapse';
    case ArtifactKind.SNAPSHOT:
      return 'Snapshot';
    default:
      return 'File';
  }
}
