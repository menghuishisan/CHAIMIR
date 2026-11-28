import { ApiClient, encodePathSegment } from '../client'
import { API_BASE_PATH } from '../constants/http'
import type { JudgeTaskState } from '../constants/judge'
import type { PaginatedResponse } from '../types/common'
import type {
  JudgeTask,
  JudgeManualScoreRequest,
  Judger,
  JudgerCatalog,
  JudgerRequest,
} from '../types/judge'

/**
 * JudgeApi 封装后端 M3 判题器、判题任务和人工评分接口。
 */
export class JudgeApi {
  /**
   * constructor 注入统一 API 客户端，确保判题模块复用同一错误处理和鉴权链路。
   */
  constructor(private client: ApiClient) {}

  /**
   * 查询判题方式目录（可编排的最小字段）。
   * 教师配置检查点用这一条 —— 判题器管理接口是平台面，会连带下发判题镜像与受控命令。
   */
  async getJudgerCatalog(): Promise<JudgerCatalog> {
    return this.client.get('/judge/catalog')
  }

  /**
   * 查询判题器列表。
   */
  async listJudgers(): Promise<Judger[]> {
    return this.client.get('/judge/judgers')
  }

  /**
   * 创建判题器配置。
   */
  async createJudger(data: JudgerRequest): Promise<Judger> {
    return this.client.post('/judge/judgers', data)
  }

  /**
   * 更新判题器配置。
   */
  async updateJudger(judgerId: string, data: JudgerRequest): Promise<Judger> {
    return this.client.patch(`/judge/judgers/${encodePathSegment(judgerId)}`, data)
  }

  /**
   * 触发判题器自测。
   */
  async runJudgerSelftest(judgerId: string): Promise<Judger> {
    // 判题器自检会真实创建组合沙箱、执行声明命令并回收资源,等待服务端返回最终状态。
    return this.client.postWithoutClientTimeout(`/judge/judgers/${encodePathSegment(judgerId)}/selftest`)
  }

  /**
   * 获取判题任务详情
   */
  async getTask(taskId: string): Promise<JudgeTask> {
    return this.client.get(`/judge/tasks/${encodePathSegment(taskId)}`)
  }

  /**
   * 获取判题进度 WebSocket URL
   */
  getProgressWsUrl(taskId: string): string {
    return this.client.wsURL(`${API_BASE_PATH}/judge/tasks/${encodePathSegment(taskId)}/progress`)
  }

  /**
   * 获取判题任务列表
   */
  async getTasks(params?: {
    source_ref?: string
    pending_manual?: boolean
    /** 运维分组:省略=不筛、active=排队与执行中、abnormal=判题失败。筛选与 total 同口径 */
    state?: JudgeTaskState
    page?: number
    size?: number
  }): Promise<PaginatedResponse<JudgeTask>> {
    return this.client.get('/judge/tasks', params)
  }

  /**
   * 按原始快照重判
   */
  async rejudgeTask(taskId: string): Promise<JudgeTask> {
    return this.client.post(`/judge/tasks/${encodePathSegment(taskId)}/rejudge`)
  }

  /**
   * 提交人工评分结果
   */
  async manualScore(taskId: string, data: JudgeManualScoreRequest): Promise<JudgeTask> {
    return this.client.post(`/judge/tasks/${encodePathSegment(taskId)}/manual-score`, data)
  }
}
