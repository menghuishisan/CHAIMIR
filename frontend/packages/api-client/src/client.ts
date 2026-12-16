import axios, { type AxiosRequestConfig, type AxiosResponse } from 'axios'
import {
  API_BASE_PATH,
  API_ERROR_CODES,
  API_SUCCESS_CODE,
  API_TRANSPORT_ERROR_MESSAGES,
} from './constants'
import { sandboxToolOrigin } from './toolProxyUrl'

const transportOptions = {
  timeout: 30_000,
  withCredentials: true,
  validateStatus: () => true,
} satisfies AxiosRequestConfig

export interface ApiSession {
  getAccessToken: () => string | null
  setAccessToken: (token: string) => void
  expire: () => void
}

interface ApiEnvelope {
  code: string
  message: string
  data?: unknown
  trace_id?: string
}

type Outcome<T> = { value: T } | { error: ApiEnvelope }
type Decode<T> = (response: AxiosResponse<unknown>) => Outcome<T> | Promise<Outcome<T>>

/**
 * ApiError 是 API 客户端唯一对外抛出的错误类型。
 * 用具体类而不是结构化对象，是为了让调用方能用 instanceof 精确区分
 * 「本客户端产出的用户向错误」与「组件内的运行时异常」——
 * 后者的 message 是开发向文本，不允许展示给用户（§8 错误暴露分层）。
 */
export class ApiError extends Error {
  /** 后端业务码，页面据此决定交互（跳转/重试/提示）；传输层失败没有业务码 */
  readonly code?: string
  /** 后端签发的报障编号，前端不生成替代值 */
  readonly traceId?: string

  constructor(message: string, code?: string, traceId?: string) {
    super(message)
    this.name = 'ApiError'
    this.code = code
    this.traceId = traceId
  }
}

export class ApiClient {
  private readonly client = axios.create({
    ...transportOptions,
    baseURL: API_BASE_PATH,
    allowAbsoluteUrls: false,
  })
  private refreshing?: { from: string | null; result: Promise<string | undefined> }
  private rotation?: { from: string | null; to: string }

  constructor(private readonly session?: ApiSession) {}

  private async request<T>(config: AxiosRequestConfig, decode: Decode<T> = readJSON<T>): Promise<T> {
    const send = async (token: string | null) => decode(await receive(this.client.request<unknown>({
      ...config,
      headers: token ? { Authorization: `Bearer ${token}` } : undefined,
    })))

    const session = this.session
    let token = session?.getAccessToken() ?? null
    let outcome = await send(token)
    if ('error' in outcome && session && outcome.error.code === API_ERROR_CODES.UNAUTHORIZED) {
      const renewed = await this.refreshFor(session, token)
      if (renewed && renewed === session.getAccessToken()) {
        token = renewed
        outcome = await send(token)
      }
    }

    if ('value' in outcome) return outcome.value
    if (session && session.getAccessToken() === token && requiresReauthentication(outcome.error.code)) {
      session.expire()
    }
    throw toApiError(outcome.error)
  }

  private refreshFor(session: ApiSession, from: string | null) {
    const current = session.getAccessToken()
    if (current !== from) {
      // 旧响应可能迟于轮转完成；只能重用由该令牌轮转得到的当前凭据。
      return this.rotation?.from === from && this.rotation.to === current ? current : undefined
    }
    if (this.refreshing) return this.refreshing.from === from ? this.refreshing.result : undefined
    const result = this.rotateAccessToken(session, from).finally(() => {
      this.refreshing = undefined
    })
    this.refreshing = { from, result }
    return result
  }

  private async rotateAccessToken(session: ApiSession, from: string | null): Promise<string | undefined> {
    const response = await receive(axios.post<unknown>(
      `${API_BASE_PATH}/auth/refresh`,
      {},
      { ...transportOptions, headers: { 'X-Chaimir-Refresh': '1' } }
    ))
    const outcome = readJSON<unknown>(response)
    if ('error' in outcome) {
      if (session.getAccessToken() === from && requiresReauthentication(outcome.error.code)) session.expire()
      throw toApiError(outcome.error)
    }
    const data = outcome.value
    const token = data && typeof data === 'object' && 'access_token' in data ? data.access_token : undefined
    if (typeof token !== 'string' || !token.trim()) throw malformedResponse()
    if (session.getAccessToken() !== from) return undefined
    session.setAccessToken(token)
    this.rotation = { from, to: token }
    return token
  }

  get<T = unknown>(url: string, params?: object): Promise<T> {
    return this.request({ method: 'GET', url, params })
  }

  post<T = unknown>(url: string, data?: unknown): Promise<T> {
    return this.request({ method: 'POST', url, data })
  }

  /** 仅用于服务端已有执行时限的操作，避免普通客户端超时提前中断请求。 */
  postWithoutClientTimeout<T = unknown>(url: string, data?: unknown): Promise<T> {
    return this.request({ method: 'POST', url, data, timeout: 0 })
  }

  put<T = unknown>(url: string, data?: unknown): Promise<T> {
    return this.request({ method: 'PUT', url, data })
  }

  patch<T = unknown>(url: string, data?: unknown): Promise<T> {
    return this.request({ method: 'PATCH', url, data })
  }

  delete<T = unknown>(url: string): Promise<T> {
    return this.request({ method: 'DELETE', url })
  }

  // === URL 构造 ===

  /** 模块流和全局事件均连接当前平台；调用方只声明契约路径。 */
  public wsURL(path: `/${string}`, query?: Record<string, string | undefined>): string {
    const { protocol, host } = window.location
    const scheme = protocol === 'https:' ? 'wss:' : 'ws:'
    return `${scheme}//${host}${path}${queryString(query)}`
  }

  /** 浏览器原生请求使用同源文件投放地址，凭据由投放授权提供。 */
  public browserPath(path: string, query?: Record<string, string | undefined>): string {
    return `${API_BASE_PATH}${normalizePath(path)}${queryString(query)}`
  }

  /** 由模块提供已编码的工具代理路径，票据由同一模块按前缀换取。 */
  browserURLAtOrigin(origin: string, path: `/${string}`): URL {
    return new URL(sandboxToolOrigin(origin, window.location.origin) + path)
  }

  // === 文件上传 ===

  /** 后端单文件上传协议使用 file 字段。 */
  upload<T = unknown>(
    url: string,
    file: File,
    onProgress?: (progress: number) => void,
    signal?: AbortSignal
  ): Promise<T> {
    const formData = new FormData()
    formData.append('file', file)
    return this.sendFormData('POST', url, formData, onProgress, signal)
  }

  sendFormData<T = unknown>(
    method: 'POST' | 'PATCH',
    url: string,
    data: FormData,
    onProgress?: (progress: number) => void,
    signal?: AbortSignal
  ): Promise<T> {
    return this.request({
      method,
      url,
      data,
      signal,
      onUploadProgress: onProgress && (({ loaded, total }) => {
        if (total) onProgress(Math.round((loaded * 100) / total))
      }),
    })
  }

  /**
   * 获取附件响应:返回文件内容与后端在 Content-Disposition 中声明的保存文件名。
   * 全站所有文件下载共用这一条 —— 文件名的单一来源是后端响应头
   * (`httpx.WriteAttachment*` 经单段化后使用标准 MIME 序列化),
   * 客户端不自造名字、不按多个业务字段依次取值。
   */
  getAttachment(url: string, params?: object): Promise<AttachmentResponse> {
    return this.request({ method: 'GET', url, params, responseType: 'blob' }, readAttachment)
  }
}

/** encodePathSegment 将业务标识编码为单一路径段，避免标识中的斜杠或查询分隔符改变 API 路由。 */
export function encodePathSegment(value: string): string {
  return encodeURIComponent(value)
}

/**
 * AttachmentResponse 是附件下载的对外结果。
 */
export interface AttachmentResponse {
  blob: Blob
  fileName: string
}

/**
 * attachmentFileName 从 Content-Disposition 解析保存文件名。
 * 只接收统一出口经安全文件名处理后的标准库序列化形式，UTF-8 扩展值使用原生解码。
 * 缺失或畸形声明按传输层失败处理，不编造文件名。
 */
function attachmentFileName(disposition: unknown): string {
  const matched = typeof disposition === 'string'
    ? /^attachment; filename(?:\*=utf-8''([^;]+)|="([^"]+)"|=([^;\s"]+))$/.exec(disposition)
    : null
  if (!matched) {
    throw malformedResponse()
  }
  try {
    return matched[1] ? decodeURIComponent(matched[1]) : matched[2] ?? matched[3]
  } catch {
    throw malformedResponse()
  }
}

/** requiresReauthentication 统一识别需要结束本地受保护会话的服务端错误码。 */
function requiresReauthentication(code: string): boolean {
  return (
    code === API_ERROR_CODES.UNAUTHORIZED ||
    code === API_ERROR_CODES.IDENTITY_SESSION_INVALID ||
    code === API_ERROR_CODES.IDENTITY_SESSION_CONTEXT_MISSING
  )
}

function isEnvelope(data: unknown): data is ApiEnvelope {
  return typeof data === 'object' && data !== null &&
    'code' in data && typeof data.code === 'string' &&
    'message' in data && typeof data.message === 'string' &&
    (!('trace_id' in data) || typeof data.trace_id === 'string')
}

function isSuccessfulHTTP(status: number): boolean {
  return status >= 200 && status < 300
}

function readJSON<T>({ data, status }: AxiosResponse<unknown>): Outcome<T> {
  if (!isSuccessfulHTTP(status) || !isEnvelope(data)) throw malformedResponse()
  return data.code === API_SUCCESS_CODE ? { value: data.data as T } : { error: data }
}

async function readAttachment({ data, headers, status }: AxiosResponse<unknown>): Promise<Outcome<AttachmentResponse>> {
  if (!(data instanceof Blob)) throw malformedResponse()
  const disposition = headers['content-disposition']
  if (isSuccessfulHTTP(status) && typeof disposition === 'string' && disposition.trim()) {
    return { value: { blob: data, fileName: attachmentFileName(disposition) } }
  }

  const text = await data.text()
  let body: unknown
  try {
    body = JSON.parse(text)
  } catch {
    throw malformedResponse()
  }
  if (isEnvelope(body) && body.code !== API_SUCCESS_CODE) return { error: body }
  throw malformedResponse()
}

/** Axios 负责 HTTP、超时和取消；读取成功后再按平台契约解包。 */
function receive(request: Promise<AxiosResponse<unknown>>): Promise<AxiosResponse<unknown>> {
  return request.catch(() => {
    throw new ApiError(API_TRANSPORT_ERROR_MESSAGES.NETWORK)
  })
}

function malformedResponse(): ApiError {
  return new ApiError(API_TRANSPORT_ERROR_MESSAGES.MALFORMED_RESPONSE)
}

function toApiError(response: ApiEnvelope): ApiError {
  return new ApiError(response.message, response.code, response.trace_id)
}

/**
 * normalizePath 确保路径以单个斜杠开头。
 */
function normalizePath(path: string): string {
  const trimmed = path.trim()
  if (!trimmed) {
    return ''
  }
  return trimmed.startsWith('/') ? trimmed : `/${trimmed}`
}

/**
 * queryString 把调用方显式传入的查询参数拼接到 URL,不自动携带登录凭证。
 */
function queryString(extra?: Record<string, string | undefined>): string {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(extra || {})) {
    if (value) {
      params.set(key, value)
    }
  }
  const query = params.toString()
  return query ? `?${query}` : ''
}
