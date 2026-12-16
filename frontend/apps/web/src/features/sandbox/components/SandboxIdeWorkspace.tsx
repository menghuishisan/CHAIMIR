// 实验与竞赛共用的沙箱状态装配；面板管理各自的输入与外部资源。
import { useCallback, useImperativeHandle, useLayoutEffect, useRef, useState, type ReactNode, type Ref } from 'react'
import {
  FileCode, FolderOpen, Link2, RefreshCw, SquareTerminal, TriangleAlert, Wrench,
} from 'lucide-react'
import type { LucideIcon } from 'lucide-react'
import {
  SandboxStatus, SandboxToolKind,
} from '@chaimir/api-client'
import { Button, ChainProgress, Tabs, TabsContent, TabsList, TabsTrigger } from '@chaimir/ui'
import { startResourceReads } from '../../../hooks/resourceReads'
import { useTicketedWebSocket } from '../../../hooks/useTicketedWebSocket'
import { useVisiblePolling } from '../../../hooks/useVisiblePolling'
import { sandboxPhaseLabel } from '../../../utils/labels/sandbox'
import { traceHintText, userFacingErrorMessage } from '../../../utils/userFacingError'
import { SANDBOX_PHASES } from '../options'
import { isSandboxReadyForOperation, sandboxAvailability, type SandboxAvailability } from '../rules'
import { parseProgress, sandboxDetailPollingDelay, type SandboxProgress } from '../progress'
import { FilesPanel } from './workspace/FilesPanel'
import { TerminalPanel } from './workspace/TerminalPanel'
import { ChainPanel, type WorkspaceChainResult } from './workspace/ChainPanel'
import { CommandPanel, WebToolPanel } from './workspace/ToolsPanel'
import type { SandboxWorkspaceApi, SandboxWorkspaceHandle, SandboxWorkspaceInstance } from './workspace/types'
export type { SandboxWorkspaceApi, SandboxWorkspaceHandle } from './workspace/types'

export interface SandboxIdeWorkspaceProps {
  sandboxId: string
  ref?: Ref<SandboxWorkspaceHandle>
  /** 上层业务页面重读实例摘要后递增,用于让工作台同步重读沙箱详情。 */
  refreshKey?: number
  /** 当前授权详情的可操作性与失败投影。 */
  onAvailabilityChange?: (sandboxId: string, availability: SandboxAvailability) => void
  workspaceApi: SandboxWorkspaceApi
  /** 来源页面提供受控重建入口，工作台不自行创建或重放初始化。 */
  onRebuild?: () => void
  rebuilding?: boolean
}

/** 按服务端能力装配工作台；切换沙箱时释放全部面板和连接。 */
export function SandboxIdeWorkspace(props: SandboxIdeWorkspaceProps) {
  return <SandboxIdeWorkspaceSession key={props.sandboxId} {...props} />
}

function SandboxIdeWorkspaceSession({
  sandboxId,
  ref,
  refreshKey = 0,
  onAvailabilityChange,
  workspaceApi: workspace,
  onRebuild,
  rebuilding,
}: SandboxIdeWorkspaceProps) {
  const [{ instance, loadError }, setDetails] = useState<{
    instance?: SandboxWorkspaceInstance
    loadError?: string
  }>({})
  const [progress, setProgress] = useState<SandboxProgress>()
  const [lastChainResult, setLastChainResult] = useState<WorkspaceChainResult>()
  const detailReads = useRef<ReturnType<typeof startResourceReads<SandboxWorkspaceInstance>>>(undefined)
  const handledRefresh = useRef(refreshKey)
  const filesRef = useRef<SandboxWorkspaceHandle>(null)

  const loadInstance = useCallback(() => detailReads.current?.refresh(), [])

  useLayoutEffect(() => {
    const reads = startResourceReads(
      () => workspace.getInstance(sandboxId),
      (current) => setDetails({ instance: current }),
      (error) => setDetails((current) => ({
        ...current,
        loadError: userFacingErrorMessage(error, '暂时读不到环境状态，请稍后重试。'),
      })),
    )
    detailReads.current = reads
    return () => {
      detailReads.current = undefined
      reads.dispose()
    }
  }, [sandboxId, workspace])

  useLayoutEffect(() => {
    if (handledRefresh.current === refreshKey) return
    handledRefresh.current = refreshKey
    void loadInstance()
  }, [loadInstance, refreshKey])

  const availability = sandboxAvailability(instance, loadError !== undefined)
  const ready = availability === 'ready'
  useImperativeHandle(ref, () => ({
    save: (archive) => filesRef.current?.save(archive) ?? Promise.resolve(true),
    // oxlint-disable-next-line react/exhaustive-deps -- availability changes retire pending saves even when the sandbox ID stays the same.
  }), [availability])
  useLayoutEffect(() => {
    onAvailabilityChange?.(sandboxId, availability)
  }, [onAvailabilityChange, sandboxId, availability])

  // 持续订阅生命周期变化,就绪后回收或暂停也必须及时关闭工作面。
  // 已回收的沙箱是终态,不能把旧 phase 当成“正在释放”继续展示,也不应再建立进度连接。
  const pollDelay = sandboxDetailPollingDelay(instance, loadError !== undefined)
  const terminal = pollDelay === undefined
  // 当前实例阶段是服务端权威状态;进度 WebSocket 只补充同一阶段的说明,不能提前开放工作面。
  const notReady = instance !== undefined && !terminal && !isSandboxReadyForOperation(instance)
  // 进度消息只补充服务端当前 phase/status 的说明,旧消息不能覆盖失败或终态文案。
  const matchingProgress =
    instance !== undefined &&
    progress?.phase === instance.phase &&
    progress.status === instance.status
      ? progress
      : undefined
  const progressUrl =
    instance !== undefined && !terminal ? workspace.getProgressWsUrl(sandboxId) : undefined

  const progressSocket = useTicketedWebSocket({
    url: progressUrl,
    onOpen: loadInstance,
    onEnd: loadInstance,
    onMessage: (data) => {
      const message = parseProgress(data)
      if (!message) return
      setProgress(message)
      // 推送只触发重读,能力和生命周期仍以 HTTP 详情为准。
      void loadInstance()
    },
  })

  // 推送可能丢失；连接已打开和一次就绪均不能代替当前授权详情。
  useVisiblePolling(!terminal, loadInstance, pollDelay ?? 0)

  if (loadError && !isSandboxReadyForOperation(instance)) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-3 p-6 text-center">
        <TriangleAlert aria-hidden="true" className="size-6 text-on-dark-danger" />
        <p className="text-sm text-on-dark-sub">{loadError}</p>
        <Button
          variant="on-dark"
          size="sm"
          leftIcon={RefreshCw}
          onClick={loadInstance}
        >
          重新读取
        </Button>
      </div>
    )
  }

  if (!instance) {
    return (
      <div className="flex h-full items-center justify-center p-6">
        <p className="text-sm text-on-dark-sub">正在连接环境…</p>
      </div>
    )
  }

  if (instance.status === SandboxStatus.FAILED) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-3 p-6 text-center">
        <TriangleAlert aria-hidden="true" className="size-6 text-on-dark-danger" />
        <p className="text-base text-on-dark">环境没能准备好</p>
        <p className="max-w-md text-sm text-on-dark-sub">
          {matchingProgress?.message ?? '环境准备失败，请重新准备环境后继续。'}
        </p>
        {matchingProgress?.trace_id ? (
          <p className="font-mono text-xs text-on-dark-faint">
            {traceHintText(matchingProgress.trace_id)}
          </p>
        ) : null}
        {onRebuild ? (
          <Button variant="primary" size="sm" loading={rebuilding} onClick={onRebuild}>
            重新准备环境
          </Button>
        ) : null}
        <Button
          variant="on-dark"
          size="sm"
          leftIcon={RefreshCw}
          onClick={loadInstance}
        >
          重新读取状态
        </Button>
      </div>
    )
  }

  if (instance.status === SandboxStatus.DESTROYED) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-3 p-6 text-center">
        <p className="text-base text-on-dark">环境已回收</p>
        <p className="max-w-md text-sm text-on-dark-sub">
          已保存的工作区内容仍然保留。请返回详情页后重新进入。
        </p>
        <Button
          variant="on-dark"
          size="sm"
          leftIcon={RefreshCw}
          onClick={loadInstance}
        >
          重新读取状态
        </Button>
      </div>
    )
  }

  if (instance.status === SandboxStatus.PAUSED || instance.status === SandboxStatus.RECYCLING) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-3 p-6 text-center">
        <p className="text-base text-on-dark">
          {instance.status === SandboxStatus.PAUSED ? '环境已暂停' : '环境正在释放'}
        </p>
        <p className="max-w-md text-sm text-on-dark-sub">
          已保存的工作区内容仍然保留，当前环境暂时无法操作。
        </p>
      </div>
    )
  }

  if (notReady) {
    const phase = instance.phase
    return (
      <div className="flex h-full flex-col items-center justify-center gap-3 p-6 text-center">
        <p className="text-base text-on-dark">
          {matchingProgress?.message ?? sandboxPhaseLabel(phase)}
        </p>
        <ChainProgress
          onDark
          size="md"
          label="环境准备进度"
          total={SANDBOX_PHASES.length}
          done={SANDBOX_PHASES.indexOf(phase) + 1}
        />
        <p className="max-w-md text-sm text-on-dark-sub">
          环境就绪后，可用工具会自动显示。
        </p>
        {progressSocket.status === 'error' || progressSocket.status === 'closed' ? (
          <div className="flex items-center gap-2">
            <span className="text-xs text-on-dark-sub">进度连接断了,可以手动刷新状态。</span>
            <Button
              variant="on-dark"
              size="sm"
              leftIcon={RefreshCw}
              onClick={loadInstance}
            >
              刷新状态
            </Button>
          </div>
        ) : null}
      </div>
    )
  }

  const { capabilities, tool_access: tools } = instance
  const panels: WorkspacePanel[] = []
  if (capabilities.file_workspace) {
    panels.push({
      id: 'files',
      label: '代码',
      icon: FileCode,
      content: <FilesPanel ref={filesRef} sandboxId={sandboxId} workspaceApi={workspace} available={ready} />,
    })
  }
  if (capabilities.terminal) {
    panels.push({
      id: 'terminal',
      label: '终端',
      icon: SquareTerminal,
      content: <TerminalPanel sandboxId={sandboxId} workspaceApi={workspace} available={ready} />,
    })
  }
  if (Object.keys(capabilities.chain_operations).length > 0) {
    panels.push({
      id: 'chain',
      label: '链操作',
      icon: Link2,
      content: (
        <ChainPanel
          sandboxId={sandboxId}
          workspaceApi={workspace}
          operations={capabilities.chain_operations}
          onResult={setLastChainResult}
        />
      ),
    })
  }
  const commandTools = tools.filter((tool) => tool.kind === SandboxToolKind.COMMAND)
  if (capabilities.command_tools && commandTools.length > 0) {
    panels.push({
      id: 'commands',
      label: '工具命令',
      icon: Wrench,
      content: (
        <CommandPanel
          sandboxId={sandboxId}
          workspaceApi={workspace}
          tools={commandTools}
          lastChainResult={lastChainResult}
          available={ready}
          onReload={loadInstance}
        />
      ),
    })
  }
  for (const tool of tools) {
    if (tool.kind !== SandboxToolKind.WEB_EMBED) continue
    const status = ready ? tool.status : undefined
    panels.push({
      id: `web:${tool.tool_code}`,
      label: tool.tool_code,
      icon: FolderOpen,
      content: (
        <WebToolPanel
          key={status}
          sandboxId={sandboxId}
          workspaceApi={workspace}
          toolCode={tool.tool_code}
          status={status}
          onReload={loadInstance}
        />
      ),
    })
  }

  if (panels.length === 0) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-2 p-6 text-center">
        <p className="text-base text-on-dark">这个环境没有可交互的工作面</p>
        <p className="max-w-sm text-sm text-on-dark-sub">
          此环境只在后台运行，无需在工作台操作。
        </p>
      </div>
    )
  }

  return (
    <div className="flex h-full min-h-0 flex-col">
      {instance.resource_usage === null ? (
        <p className="shrink-0 px-3 py-2 text-xs text-on-dark-sub">
          资源用量暂时无法读取，环境功能可继续使用。
        </p>
      ) : null}
      {loadError ? (
        <div
          role="alert"
          className="flex shrink-0 items-center gap-3 px-3 py-2 text-sm text-on-dark-danger"
        >
          <p className="flex-1">{loadError}</p>
          <Button
            variant="on-dark"
            size="sm"
            leftIcon={RefreshCw}
            onClick={loadInstance}
          >
            重新读取状态
          </Button>
        </div>
      ) : null}
      <WorkspaceTabs panels={panels} unavailable={!ready} />
    </div>
  )
}

interface WorkspacePanel {
  id: string
  label: string
  icon: LucideIcon
  content: ReactNode
}

function WorkspaceTabs({ panels, unavailable }: { panels: WorkspacePanel[]; unavailable: boolean }) {
  const [selection, setSelection] = useState(() => ({
    active: panels[0].id,
    visited: new Set([panels[0].id]),
  }))
  const availableIds = new Set(panels.map(({ id }) => id))
  const active = availableIds.has(selection.active) ? selection.active : panels[0].id
  const visited = [...selection.visited].filter((id) => availableIds.has(id))
  if (active !== selection.active || visited.length !== selection.visited.size) {
    setSelection({ active, visited: new Set([...visited, active]) })
  }

  return (
    <Tabs
      inert={unavailable}
      value={active}
      onValueChange={(id) => setSelection({ active: id, visited: new Set([...selection.visited, id]) })}
      activationMode="manual"
      className="flex min-h-0 flex-1 flex-col"
    >
      <TabsList onDark aria-label="环境工具" className="shrink-0">
        {panels.map(({ id, label, icon }) => (
          <TabsTrigger key={id} value={id} icon={icon}>{label}</TabsTrigger>
        ))}
      </TabsList>
      {panels.map(({ id, content }) => (
        <TabsContent
          key={id}
          value={id}
          forceMount={selection.visited.has(id) ? true : undefined}
          className="min-h-0 flex-1 data-[state=inactive]:hidden"
        >
          {content}
        </TabsContent>
      ))}
    </Tabs>
  )
}
