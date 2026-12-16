// 本文件封装仿真 Worker 通信,主线程只接收纯数据快照,不执行仿真包代码。

import type {
  JsonObject,
  RuntimeSnapshot,
  SimEvent,
  SimInitParams,
  SimPackageDescriptor,
} from '../types';

import type { WorkerCommand, WorkerRequest, WorkerResponse } from './workerProtocol';

const COMMAND_TIMEOUT_MS = 2_000;
const WORKER_FAILURE = '仿真运行环境异常,请刷新后重试';

export interface SimWorkerClientOptions {
  /** 只装配平台内置包；扩展包在服务端隔离执行。 */
  builtinCode: string;
  initParams: SimInitParams;
  seed: number;
  onReady?: (descriptor: SimPackageDescriptor, snapshot: RuntimeSnapshot) => void;
  onSnapshot?: (snapshot: RuntimeSnapshot, event?: SimEvent) => void;
  onError?: (message: string) => void;
}

interface PendingRequest {
  resolve: (response: WorkerResponse) => void;
  reject: (error: Error) => void;
  timeoutId: ReturnType<typeof setTimeout>;
}

/** Worker 命令以响应确认并受超时约束；播放节奏由消费者按快照调度。 */
export class SimWorkerClient {
  private readonly worker: Worker;
  private readonly options: SimWorkerClientOptions;
  private readonly pending = new Map<number, PendingRequest>();
  private requestId = 1;
  private closed?: Error;

  constructor(options: SimWorkerClientOptions) {
    this.options = options;
    this.worker = new Worker(new URL('./sim.worker.ts', import.meta.url), { type: 'module' });
    this.worker.onmessage = (event: MessageEvent<WorkerResponse>) => this.handleMessage(event.data);
    this.worker.onerror = (event) => this.fail(WORKER_FAILURE, event.error);
    this.worker.onmessageerror = () => this.fail(WORKER_FAILURE);
  }

  /** 装配内置包并生成初始快照。 */
  async init(): Promise<void> {
    await this.post({
      type: 'init',
      builtinCode: this.options.builtinCode,
      initParams: this.options.initParams,
      seed: this.options.seed,
    });
  }

  /** 推进一个推演时刻。 */
  async step(): Promise<void> {
    await this.post({ type: 'step' });
  }

  /** 只返回已执行的用户事件，供调用方按其真实时刻记录。 */
  async inject(eventType: string, payload: JsonObject = {}, target?: string): Promise<SimEvent> {
    const response = await this.post({ type: 'inject', eventType, payload, target });
    if (response.type !== 'snapshot' || !response.event || response.event.source !== 'user') {
      throw this.fail('仿真操作未能确认,请重新进入后重试');
    }
    return response.event;
  }

  /** 回退最近一次事件。 */
  async back(): Promise<void> {
    await this.post({ type: 'back' });
  }

  /** 重置到初始状态。 */
  async reset(): Promise<void> {
    await this.post({ type: 'reset' });
  }

  /** 终止 Worker 并拒绝尚未完成的命令。 */
  destroy(): void {
    this.close(new Error('仿真运行环境已关闭'));
  }

  private post(command: WorkerCommand): Promise<WorkerResponse> {
    if (this.closed) return Promise.reject(this.closed);
    const request: WorkerRequest = { ...command, requestId: this.requestId++ };
    return new Promise((resolve, reject) => {
      const timeoutId = setTimeout(() => this.fail('仿真运行超时,请刷新后重试'), COMMAND_TIMEOUT_MS);
      this.pending.set(request.requestId, { timeoutId, resolve, reject });
      try {
        this.worker.postMessage(request);
      } catch (cause) {
        this.fail(WORKER_FAILURE, cause);
      }
    });
  }

  private handleMessage(response: WorkerResponse): void {
    const pending = this.pending.get(response.requestId);
    if (!pending) return;
    this.pending.delete(response.requestId);
    clearTimeout(pending.timeoutId);
    if (response.type === 'error') {
      pending.reject(new Error(response.message));
      this.options.onError?.(response.message);
      return;
    }
    pending.resolve(response);
    if (response.type === 'ready') {
      this.options.onReady?.(response.descriptor, response.snapshot);
    } else {
      this.options.onSnapshot?.(response.snapshot, response.event);
    }
  }

  private close(error: Error): void {
    if (this.closed) return;
    this.closed = error;
    this.worker.terminate();
    for (const pending of this.pending.values()) {
      clearTimeout(pending.timeoutId);
      pending.reject(error);
    }
    this.pending.clear();
  }

  private fail(message: string, cause?: unknown): Error {
    if (this.closed) return this.closed;
    const error = new Error(message);
    this.close(error);
    // 本地执行没有服务端报障编号，内部原因只进入诊断日志。
    console.error('sim_client_error', {
      operation: 'worker-command',
      reason: message,
      error: { kind: cause instanceof Error ? cause.name : typeof cause },
    });
    this.options.onError?.(message);
    return error;
  }
}
