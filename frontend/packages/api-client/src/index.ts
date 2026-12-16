// @chaimir/api-client 主入口：集中导出后端模块 API、共享类型和统一客户端工厂。

export { ApiClient, ApiError } from './client'
export { sandboxToolOrigin } from './toolProxyUrl'
export type { ApiSession, AttachmentResponse } from './client'
export * from './constants'

// 类型导出
export type * from './types'

// API 工厂：创建完整的 API 实例
import { ApiClient, type ApiSession } from './client'
import { IdentityApi } from './modules/identity'
import { ContentApi } from './modules/content'
import { TeachingApi } from './modules/teaching'
import { SandboxApi } from './modules/sandbox'
import { JudgeApi } from './modules/judge'
import { ExperimentApi } from './modules/experiment'
import { ContestApi } from './modules/contest'
import { AdminApi } from './modules/admin'
import { NotifyApi } from './modules/notify'
import { GradeApi } from './modules/grade'
import { SimApi } from './modules/sim'
import { StorageApi } from './modules/storage'
import { TransferApi } from './modules/transfer'

/**
 * createApi 使用同一个 ApiClient 实例装配所有前端可调用的后端模块。
 */
export function createApi(session?: ApiSession) {
  const client = new ApiClient(session)
  const identity = new IdentityApi(client)
  const storage = new StorageApi(client)

  return {
    identity,
    content: new ContentApi(client),
    teaching: new TeachingApi(client),
    sandbox: new SandboxApi(client, identity),
    judge: new JudgeApi(client),
    experiment: new ExperimentApi(client),
    contest: new ContestApi(client, identity),
    admin: new AdminApi(client),
    notify: new NotifyApi(client),
    grade: new GradeApi(client),
    sim: new SimApi(client),
    storage,
    transfer: new TransferApi(client, storage),
    eventWebSocketUrl: () => client.wsURL('/api/ws'),
    webSocketTicketProvider: async (url: string): Promise<string | null> => {
      const response = await identity.issueWebSocketTicket(new URL(url).pathname)
      return response.ticket
    },
  }
}
