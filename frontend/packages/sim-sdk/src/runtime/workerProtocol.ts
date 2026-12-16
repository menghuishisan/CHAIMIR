import type { JsonObject, RuntimeSnapshot, SimEvent, SimInitParams, SimPackageDescriptor } from '../types';

export type WorkerCommand =
  | { type: 'init'; builtinCode: string; initParams: SimInitParams; seed: number }
  | { type: 'step' }
  | { type: 'inject'; eventType: string; payload: JsonObject; target?: string }
  | { type: 'back' }
  | { type: 'reset' };

export type WorkerRequest = WorkerCommand & { requestId: number };

export type WorkerResponse =
  | { type: 'ready'; requestId: number; descriptor: SimPackageDescriptor; snapshot: RuntimeSnapshot }
  | { type: 'snapshot'; requestId: number; snapshot: RuntimeSnapshot; event?: SimEvent }
  | { type: 'error'; requestId: number; message: string };
