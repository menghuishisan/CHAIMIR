import { ApiClient, encodePathSegment } from '../client'
import type { AttachmentResponse } from '../client'
import type { PaginatedResponse } from '../types/common'
import type { TransferChannel, TransferStatus } from '../constants/transfer'
import type { TransferTask } from '../types/transfer'
import type { StorageApi } from './storage'

/**
 * TransferApi 提供通用任务查询和产物下载。
 */
export class TransferApi {
  /**
   * constructor 注入统一 API 客户端与统一文件服务入口。
   * 取件不在此重复实现:transfer 只负责签发任务产物授权,消费统一走 storage。
   */
  constructor(
    private client: ApiClient,
    private storage: StorageApi,
  ) {}

  /**
   * listTasks 查询当前账号可见的导入导出任务。
   */
  async listTasks(params?: {
    channel?: TransferChannel
    status?: TransferStatus
    page?: number
    size?: number
  }): Promise<PaginatedResponse<TransferTask>> {
    return this.client.get('/transfer/tasks', params)
  }

  /**
   * getTask 读取当前账号可见的单个导入导出任务。
   */
  async getTask(taskId: string): Promise<TransferTask> {
    return this.client.get(`/transfer/tasks/${encodePathSegment(taskId)}`)
  }

  /**
   * downloadArtifact 签发并立即消费一次性授权，返回可由浏览器保存的文件内容。
   * 取件经统一文件服务，文件名取自其响应头(后端已做单段化)，与全站其他下载同一条通道。
   */
  async downloadArtifact(taskId: string): Promise<AttachmentResponse> {
    const { token } = await this.client.post<{ token: string }>(`/transfer/tasks/${encodePathSegment(taskId)}/download-grant`)
    return this.storage.consumeGrant(token)
  }
}
