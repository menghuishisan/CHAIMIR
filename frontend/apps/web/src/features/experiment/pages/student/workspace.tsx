import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useParams, useSearchParams } from 'react-router'
import { useFormValidation } from '../../../../hooks/useFormValidation'
import {
  FlaskConical,
  FileUp,
  Gavel,
  LoaderCircle,
  MoreHorizontal,
  Pause,
  Play,
  RefreshCw,
  Send,
  SquareCheckBig,
  TriangleAlert,
} from 'lucide-react'
import {
  API_ERROR_CODES,
  ApiError,
  EXPERIMENT_INSTANCE_ERROR_CODES,
  EXPERIMENT_STAGE_STATUS,
  ExperimentInstanceStatus,
  EXPERIMENT_REPORT_ERROR_CODES,
  ExperimentReportStatus,
  SandboxPhase,
  SandboxStatus,
  type ExperimentInstance,
  type SandboxInstance,
  type StudentReportDTO,
  type SandboxRef,
  type SimSessionRef,
  type StudentExperiment,
} from '@chaimir/api-client'
import {
  Badge,
  Button,
  Callout,
  ChainProgress,
  FormField,
  IconButton,
  Menu,
  MenuContent,
  MenuItem,
  MenuTrigger,
  Modal,
  ModalBody,
  ModalContent,
  ModalDescription,
  ModalFooter,
  ModalHeader,
  ModalTitle,
  WorkbenchShell,
  WorkbenchTopbar,
  type WorkbenchShortcut,
  toast,
} from '@chaimir/ui'
import { api } from '../../../../app/api'
import { AppStatusScreen } from '../../../../components/AppStatusScreen'
import { SandboxIdeWorkspace } from '../../../sandbox/components/SandboxIdeWorkspace'
import { useWorkspaceActions } from '../../../sandbox/components/workspace/useWorkspaceActions'
import { isSandboxReadyForOperation } from '../../../sandbox/rules'
import { useAsyncResource } from '../../../../hooks'
import { useEventSubscription } from '../../../notify/useEventSubscription'
import { useImmersive } from '../../../../layouts/immersive/context'
import {
  experimentInstanceStatusLabel,
  experimentReportStatusLabel,
} from '../../../../utils/labels/experiment'
import { userFacingErrorMessage } from '../../../../utils/userFacingError'
import { formatDateTime, formatFileSize } from '../../../../utils/formatters'
import { BlockIncubator } from './block-incubator'

/** 查询参数名:实例编号随进入时写进地址,刷新与深链据此回到同一现场。 */
const INSTANCE_PARAM = 'instance'

export default function StudentExperimentWorkspacePage() {
  const { experimentId = '' } = useParams<{ experimentId: string }>()
  const [searchParams, setSearchParams] = useSearchParams()
  const { title, exit } = useImmersive()

  const [experiment, setExperiment] = useState<StudentExperiment>()
  const [instance, setInstance] = useState<ExperimentInstance>()
  const [instanceRefreshKey, setInstanceRefreshKey] = useState(0)
  const [fatalError, setFatalError] = useState<string>()
  const workspaceRequestRef = useRef(0)

  const instanceId = searchParams.get(INSTANCE_PARAM) ?? ''

  // 无实例编号时由幂等接口取回活跃实例，并把编号写入地址供刷新恢复。
  const openWorkspace = useCallback(async () => {
    const request = ++workspaceRequestRef.current
    setFatalError(undefined)
    setExperiment(undefined)
    setInstance(undefined)
    try {
      const definition = await api.experiment.getPublishedExperiment(experimentId)
      if (request !== workspaceRequestRef.current) return
      setExperiment(definition)

      if (instanceId) {
        const current = await api.experiment.getInstance(instanceId)
        if (request !== workspaceRequestRef.current) return
        setInstance(current)
        return
      }
      const created = await api.experiment.createInstance(experimentId, {
        group_id: definition.my_group_id,
      })
      if (request !== workspaceRequestRef.current) return
      setInstance(created)
      setSearchParams(
        (current) => {
          const next = new URLSearchParams(current)
          next.set(INSTANCE_PARAM, created.instance_id)
          return next
        },
        { replace: true }
      )
    } catch (error) {
      if (request !== workspaceRequestRef.current) return
      setFatalError(userFacingErrorMessage(error, '实验环境没能打开,请退出后重试。'))
    }
  }, [experimentId, instanceId, setSearchParams])

  useEffect(() => {
    // eslint-disable-next-line react-hooks/set-state-in-effect -- effect starts an external request; state updates belong to its async callbacks
    void openWorkspace()
    return () => {
      workspaceRequestRef.current += 1
    }
  }, [openWorkspace])

  /** reloadInstance 只重读实例:实验定义不会在会话中途变化。 */
  const reloadInstance = useCallback(async () => {
    if (!instanceId) return
    const request = ++workspaceRequestRef.current
    try {
      const current = await api.experiment.getInstance(instanceId)
      if (request !== workspaceRequestRef.current) return
      setInstance(current)
      setInstanceRefreshKey((current) => current + 1)
    } catch (error) {
      if (request !== workspaceRequestRef.current) return
      if (error instanceof ApiError && error.code === API_ERROR_CODES.UNAUTHORIZED) {
        setInstance(undefined)
        setFatalError(userFacingErrorMessage(error, '登录状态已失效,请重新登录后再进入实验。'))
        return
      }
      if (
        error instanceof ApiError &&
        (error.code === EXPERIMENT_INSTANCE_ERROR_CODES.ACCESS_DENIED ||
          error.code === API_ERROR_CODES.RESOURCE_NOT_FOUND)
      ) {
        setInstance(undefined)
        setFatalError(
          userFacingErrorMessage(error, '当前账号无法继续访问这个实验,请返回实验列表。')
        )
        return
      }
      // 重读失败不该把已经打开的工作台清空:提示后保留现场,由用户决定是否重试
      toast.error(userFacingErrorMessage(error, '实验状态刷新失败,稍后可以再试一次。'))
    }
  }, [instanceId])

  if (fatalError) {
    return (
      <AppStatusScreen
        icon={TriangleAlert}
        tone="danger"
        title="实验环境没能打开"
        description={fatalError}
        fullScreen={false}
        actions={
          <>
            <Button variant="on-dark" leftIcon={RefreshCw} onClick={() => void openWorkspace()}>
              重试
            </Button>
            <Button variant="on-dark" onClick={exit}>
              退出实验
            </Button>
          </>
        }
      />
    )
  }

  if (!experiment || !instance) {
    return (
      <AppStatusScreen
        icon={LoaderCircle}
        spinning
        title="正在准备实验环境"
        description="第一次进入需要启动环境,通常十几秒。"
        fullScreen={false}
      />
    )
  }

  return (
    <ExperimentWorkbench
      key={instance.instance_id}
      title={title}
      experiment={experiment}
      instance={instance}
      instanceRefreshKey={instanceRefreshKey}
      onExit={exit}
      onReload={reloadInstance}
    />
  )
}

interface ExperimentWorkbenchProps {
  title: string
  experiment: StudentExperiment
  instance: ExperimentInstance
  instanceRefreshKey: number
  onExit: () => void
  onReload: () => void
}

function ExperimentWorkbench({
  title,
  experiment,
  instance,
  instanceRefreshKey,
  onExit,
  onReload,
}: ExperimentWorkbenchProps) {
  const navigate = useNavigate()
  const [activeSandboxId, setActiveSandboxId] = useState<string>()
  const [reportOpen, setReportOpen] = useState(false)
  const [report, setReport] = useState<StudentReportDTO>()
  const [sandboxStates, setSandboxStates] = useState<
    Record<string, { instance?: SandboxInstance; error?: string }>
  >({})
  const [workspaceReadiness, setWorkspaceReadiness] = useState<{
    sandboxId: string
    ready: boolean
  }>()
  const { workspaceRef, busy, actionError, setActionError, perform } = useWorkspaceActions()
  const [judgingId, setJudgingId] = useState<string>()
  const sandboxStateRequestRef = useRef(0)
  const reportRequestRef = useRef(0)

  // 三处可选字段各自定住引用:直接写 `instance.stages ?? []` 会每次渲染换一个新数组,
  // 把下面按阶段过滤的 useMemo 变成每帧重算
  const stages = useMemo(() => instance.stages ?? [], [instance.stages])
  const results = useMemo(() => instance.checkpoints ?? [], [instance.checkpoints])
  const checkpoints = experiment.components.checkpoints

  /** refreshReport 只读取当前学生的安全报告投影,缺少报告不是工作台错误。 */
  const refreshReport = useCallback(async () => {
    if (!experiment.require_report) return
    const request = ++reportRequestRef.current
    try {
      const current = await api.experiment.getStudentReport(instance.instance_id)
      if (request === reportRequestRef.current) setReport(current)
    } catch (error) {
      if (request !== reportRequestRef.current) return
      if (error instanceof ApiError && error.code === EXPERIMENT_REPORT_ERROR_CODES.NOT_FOUND) {
        setReport(undefined)
        return
      }
      setActionError(userFacingErrorMessage(error, '报告批改结果暂时读不到,稍后可以刷新。'))
    }
  }, [experiment.require_report, instance.instance_id, setActionError])

  useEffect(() => {
    void refreshReport()
    return () => { reportRequestRef.current += 1 }
  }, [refreshReport])

  // 当前阶段:后端把活跃阶段标成 active;没有分阶段的实验就只有一组资源
  const activeStage = useMemo(
    () => stages.find((stage) => stage.status === EXPERIMENT_STAGE_STATUS.ACTIVE)?.stage,
    [stages]
  )

  // 只呈现当前阶段的资源:老师按阶段编排环境,把全部阶段的沙箱一起摊出来会让人点错
  const sandboxes = useMemo(
    () => filterByStage(instance.sandboxes, activeStage),
    [activeStage, instance.sandboxes]
  )
  const sims = useMemo(
    () => filterByStage(instance.sims, activeStage),
    [activeStage, instance.sims]
  )

  const currentSandbox = useMemo(
    () => sandboxes.find((item) => item.sandbox_id === activeSandboxId) ?? sandboxes[0],
    [activeSandboxId, sandboxes]
  )
  const currentSandboxId = currentSandbox?.sandbox_id

  /** refreshSandboxStates 读取实例全部 M2 沙箱的实时状态,供生命周期操作门禁使用。 */
  const refreshSandboxStates = useCallback(async (refs: SandboxRef[]) => {
    const request = ++sandboxStateRequestRef.current
    let pending = false
    await Promise.all(
      refs.map(async (ref) => {
        try {
          const liveInstance = await api.sandbox.getInstance(ref.sandbox_id)
          if (request !== sandboxStateRequestRef.current) return
          setSandboxStates((current) => ({
            ...current,
            [ref.sandbox_id]: { instance: liveInstance },
          }))
          const phaseReady =
            liveInstance.phase === SandboxPhase.READY ||
            liveInstance.phase === SandboxPhase.FULLY_READY
          const terminal =
            liveInstance.status === SandboxStatus.FAILED ||
            liveInstance.status === SandboxStatus.DESTROYED
          pending ||= !phaseReady && !terminal
        } catch (error) {
          if (request !== sandboxStateRequestRef.current) return
          pending = true
          setSandboxStates((current) => ({
            ...current,
            [ref.sandbox_id]: {
              error: userFacingErrorMessage(error, '实验环境状态暂时读不到。'),
            },
          }))
        }
      })
    )
    return pending
  }, [])

  useEffect(() => {
    if (
      (instance.status !== ExperimentInstanceStatus.RUNNING &&
        instance.status !== ExperimentInstanceStatus.PAUSED) ||
      instance.sandboxes.length === 0
    ) {
      return
    }
    let disposed = false
    let timer: number | undefined
    const refreshUntilSettled = async () => {
      const pending = await refreshSandboxStates(instance.sandboxes)
      if (!disposed && pending) {
        timer = window.setTimeout(() => void refreshUntilSettled(), 3000)
      }
    }
    void refreshUntilSettled()
    return () => {
      disposed = true
      sandboxStateRequestRef.current += 1
      if (timer !== undefined) window.clearTimeout(timer)
    }
  }, [instance.sandboxes, instance.status, refreshSandboxStates])

  const handleWorkspaceReadiness = useCallback(
    (ready: boolean) => {
      setWorkspaceReadiness(currentSandboxId ? { sandboxId: currentSandboxId, ready } : undefined)
    },
    [currentSandboxId]
  )

  /** openSimulation 打开实例已经授权的仿真会话,退出后回到当前实验实例。 */
  const openSimulation = useCallback(
    (sim: SimSessionRef) => {
      const query = new URLSearchParams({
        version: sim.version,
        session: sim.session_id,
        return_experiment: experiment.id,
        return_instance: instance.instance_id,
      })
      navigate(
        `/student/simulations/${encodeURIComponent(sim.package_code)}/workspace?${query.toString()}`
      )
    },
    [experiment.id, instance.instance_id, navigate]
  )

  const progress = useAsyncResource(
    () => api.experiment.getProgress(instance.instance_id),
    [instance.instance_id]
  )
  const refreshProgress = useCallback(() => {
    onReload()
    void refreshReport()
  }, [onReload, refreshReport])
  const progressTopic = progress.data?.topic
  const progressFeed = useEventSubscription(
    progressTopic ? { kind: 'topic', topic: progressTopic } : undefined,
    refreshProgress
  )
  const progressError = progressFeed.error ??
    (progress.status === 'error' ? '实验进度暂时无法自动更新。' : undefined)

  function control(action: 'pause' | 'resume' | 'finish') {
    return perform(async () => {
      if (action === 'pause') await api.experiment.pauseInstance(instance.instance_id)
      if (action === 'resume') await api.experiment.resumeInstance(instance.instance_id)
      if (action === 'finish') await api.experiment.finishInstance(instance.instance_id)
      toast.success(action === 'pause' ? '实验已暂停,环境保留' : action === 'resume' ? '实验已恢复' : '实验已完成')
      onReload()
    }, action !== 'resume')
  }

  function activateStage(stage: number) {
    return perform(async () => {
      await api.experiment.activateStage(instance.instance_id, stage)
      setActiveSandboxId(undefined)
      toast.success(`已进入第 ${stage} 阶段`)
      onReload()
    }, true)
  }

  function judge(checkpointId: string) {
    return perform(async () => {
      setJudgingId(checkpointId)
      try {
        const result = await api.experiment.judgeCheckpoint(instance.instance_id, checkpointId, {})
        toast.success(result.passed ? '判分通过,区块已铸成' : '已提交判分,请稍后查看结果')
        onReload()
      } finally {
        setJudgingId(undefined)
      }
    })
  }

  const paused = instance.status === ExperimentInstanceStatus.PAUSED
  const released = instance.status === ExperimentInstanceStatus.RELEASED
  const failed = instance.status === ExperimentInstanceStatus.ERROR
  const resumable = paused || released || failed
  const finished =
    instance.status === ExperimentInstanceStatus.FINISHED ||
    instance.status === ExperimentInstanceStatus.RECYCLED
  const recycled = instance.status === ExperimentInstanceStatus.RECYCLED
  const currentWorkspaceReady =
    !currentSandboxId ||
    (workspaceReadiness?.sandboxId === currentSandboxId && workspaceReadiness.ready)
  const environmentPreparing = instance.sandboxes.some(
    (sandbox) => !isSandboxReadyForOperation(sandboxStates[sandbox.sandbox_id]?.instance)
  )
  const environmentFailed = instance.sandboxes.some(
    (sandbox) =>
      sandboxStates[sandbox.sandbox_id]?.instance?.status === SandboxStatus.FAILED ||
      sandboxStates[sandbox.sandbox_id]?.error !== undefined
  )
  const canPause =
    !busy &&
    instance.status === ExperimentInstanceStatus.RUNNING &&
    currentWorkspaceReady &&
    instance.sandboxes.every((sandbox) =>
      isSandboxReadyForOperation(sandboxStates[sandbox.sandbox_id]?.instance)
    )
  const canJudge =
    !busy &&
    (instance.status === ExperimentInstanceStatus.RUNNING ||
      instance.status === ExperimentInstanceStatus.PAUSED) &&
    currentWorkspaceReady &&
    sandboxes.every((sandbox) =>
      isSandboxReadyForOperation(sandboxStates[sandbox.sandbox_id]?.instance)
    )

  const mintedCount = results.filter((result) => result.passed).length
  const judging = { judgingId, judge }
  // 顶栏主操作按状态(设计 §7.2):有未通过的检查点 → 判分当前检查点(顺序第一个未通过的);
  // 全部通过且需交报告而未交 → 提交报告;否则 → 完成实验。实验已完成时不再给主操作。
  const passedIds = new Set(results.filter((result) => result.passed).map((result) => result.id))
  const pendingCheckpoint = checkpoints.find((checkpoint) => !passedIds.has(checkpoint.id))
  const pendingIndex = pendingCheckpoint ? checkpoints.indexOf(pendingCheckpoint) : -1
  const reportSubmitted = report !== undefined
  // 主操作的快捷键只覆盖判分(设计 §7.3):提交报告要先在弹窗里选文件;
  // 「完成实验」结束整个实验、收不回,只能点按钮
  const judgeShortcuts: WorkbenchShortcut[] =
    !finished && pendingCheckpoint
      ? [
          {
            key: 'Enter',
            mod: true,
            description: `判分第 ${pendingIndex + 1} 个检查点`,
            disabled: !canJudge || judging.judgingId !== undefined,
            run: () => void judging.judge(pendingCheckpoint.id),
          },
        ]
      : []

  return (
    <>
      <WorkbenchShell
        workbench="experiment"
        topbar={
          <WorkbenchTopbar
            onExit={() => void perform(onExit, true)}
            exitLabel="保存并退出"
            shortcuts={judgeShortcuts}
            title={title}
            subtitle={experiment.name}
            progress={
              checkpoints.length > 0 ? (
                <ChainProgress
                  onDark
                  size="sm"
                  label="已铸区块"
                  total={checkpoints.length}
                  done={mintedCount}
                />
              ) : undefined
            }
            cta={
              <div className="flex items-center gap-2">
                {finished ? null : pendingCheckpoint ? (
                  <Button
                    variant="seal"
                    size="sm"
                    leftIcon={Gavel}
                    loading={judging.judgingId === pendingCheckpoint.id}
                    disabled={!canJudge || judging.judgingId !== undefined}
                    onClick={() => void judging.judge(pendingCheckpoint.id)}
                  >
                    判分第 {pendingIndex + 1} 个检查点
                  </Button>
                ) : experiment.require_report && !reportSubmitted ? (
                  <Button
                    variant="seal"
                    size="sm"
                    leftIcon={Send}
                    disabled={busy || failed}
                    onClick={() => setReportOpen(true)}
                  >
                    提交报告
                  </Button>
                ) : (
                  <Button
                    variant="seal"
                    size="sm"
                    leftIcon={SquareCheckBig}
                    loading={busy}
                    disabled={failed}
                    onClick={() => void control('finish')}
                  >
                    完成实验
                  </Button>
                )}
                <Menu>
                  <MenuTrigger asChild>
                    <IconButton
                      variant="on-dark"
                      size="sm"
                      icon={MoreHorizontal}
                      aria-label="更多操作"
                    />
                  </MenuTrigger>
                  <MenuContent align="end">
                    {resumable ? (
                      <MenuItem icon={Play} disabled={busy} onSelect={() => void control('resume')}>
                        {released || failed ? '重建实验环境' : '恢复实验'}
                      </MenuItem>
                    ) : (
                      <MenuItem
                        icon={Pause}
                        disabled={busy || !canPause}
                        onSelect={() => void control('pause')}
                      >
                        暂停实验
                      </MenuItem>
                    )}
                    {experiment.require_report && reportSubmitted && !finished ? (
                      <MenuItem
                        icon={Send}
                        disabled={busy || failed}
                        onSelect={() => setReportOpen(true)}
                      >
                        重新提交报告
                      </MenuItem>
                    ) : null}
                    <MenuItem icon={RefreshCw} onSelect={refreshProgress}>
                      刷新状态
                    </MenuItem>
                  </MenuContent>
                </Menu>
              </div>
            }
          />
        }
        left={
          <ExperimentBrief
            experiment={experiment}
            instance={instance}
            activeStage={activeStage}
            sandboxes={sandboxes}
            sims={sims}
            currentSandboxId={currentSandbox?.sandbox_id}
            onPickSandbox={(id) => {
              if (id !== currentSandboxId) void perform(() => setActiveSandboxId(id), true)
            }}
            onOpenSimulation={(sim) => void perform(() => openSimulation(sim), true)}
          />
        }
        leftLabel="实验说明"
        stage={
          released ? (
            <ReleasedEnvironmentStage />
          ) : recycled ? (
            <RecycledEnvironmentStage />
          ) : failed ? (
            <FailedEnvironmentStage />
          ) : currentSandbox ? (
            <SandboxIdeWorkspace
              ref={workspaceRef}
              sandboxId={currentSandbox.sandbox_id}
              workspaceApi={api.sandbox}
              refreshKey={instanceRefreshKey}
              onReadinessChange={handleWorkspaceReadiness}
            />
          ) : (
            <NoEnvironmentStage sims={sims} />
          )
        }
        right={
          <div className="flex h-full min-h-0 flex-col overflow-y-auto">
            <BlockIncubator
              checkpoints={checkpoints}
              results={results}
              stages={stages}
              busy={busy}
              instanceStatus={instance.status}
              canJudge={canJudge}
              judging={judging}
              onActivateStage={(stage) => void activateStage(stage)}
            />
            {experiment.require_report ? <StudentReportPanel report={report} /> : null}
          </div>
        }
        rightLabel="进度与判分"
        footer={
          <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 px-4 py-2">
            <div className="flex min-w-0 flex-col">
              <span className="flex flex-wrap items-center gap-2 text-xs text-on-dark-sub">
                <Badge
                  onDark
                  tone={failed ? 'danger' : paused ? 'warning' : finished ? 'neutral' : 'jade'}
                >
                  {experimentInstanceStatusLabel(instance.status)}
                </Badge>
                <span className="font-mono tabular-nums">当前得分 {instance.score}</span>
                {progressFeed.live ? <span>进度已连接</span> : null}
              </span>
              {actionError ? (
                <span className="mt-0.5 text-xs text-on-dark-danger">{actionError}</span>
              ) : null}
              {progressError ? (
                <div role="status" className="mt-0.5 flex flex-wrap items-center gap-2 text-xs text-on-dark-sub">
                  <span>{progressError}</span>
                  <Button variant="on-dark" size="sm" leftIcon={RefreshCw} onClick={progress.data ? progressFeed.reconnect : progress.reload}>
                    重新连接
                  </Button>
                </div>
              ) : null}
            </div>
            {!resumable && !finished && !canPause && (environmentFailed || environmentPreparing) ? (
              <span className="max-w-xs text-right text-xs text-on-dark-sub">
                {environmentFailed
                  ? '环境状态异常或暂时读不到,请在右上角「更多操作」里刷新状态后重试。'
                  : '环境准备好后才能判分或暂停。'}
              </span>
            ) : null}
          </div>
        }
      />

      {reportOpen ? (
        <ReportModal
          instanceId={instance.instance_id}
          onClose={() => setReportOpen(false)}
          onSubmitted={() => {
            setReportOpen(false)
            refreshProgress()
          }}
        />
      ) : null}
    </>
  )
}

function StudentReportPanel({ report }: { report?: StudentReportDTO }) {
  return (
    <section className="flex flex-col gap-2 border-t border-dark-line p-4">
      <div className="flex items-center justify-between gap-2">
        <h2 className="text-sm font-medium text-on-dark">实验报告</h2>
        {report ? (
          <Badge
            onDark
            tone={report.status === ExperimentReportStatus.GRADED ? 'success' : 'warning'}
          >
            {experimentReportStatusLabel(report.status)}
          </Badge>
        ) : null}
      </div>
      {report ? (
        <div className="flex flex-col gap-1 rounded-md border border-dark-line bg-dark-surface p-3 text-xs text-on-dark-sub">
          <span>提交时间：{formatDateTime(report.submitted_at)}</span>
          {report.status === ExperimentReportStatus.GRADED ? (
            <span className="font-mono tabular-nums text-on-dark">
              报告得分：{report.manual_score}
            </span>
          ) : (
            <span>报告已提交,等待老师批改。</span>
          )}
          {report.comment ? (
            <p className="whitespace-pre-wrap leading-relaxed">老师评语：{report.comment}</p>
          ) : null}
        </div>
      ) : (
        <p className="text-xs text-on-dark-sub">提交报告后,批改结果会显示在这里。</p>
      )}
    </section>
  )
}

interface ExperimentBriefProps {
  experiment: StudentExperiment
  instance: ExperimentInstance
  activeStage?: number
  sandboxes: SandboxRef[]
  sims: SimSessionRef[]
  currentSandboxId?: string
  onPickSandbox: (sandboxId: string) => void
  onOpenSimulation: (sim: SimSessionRef) => void
}

function ExperimentBrief({
  experiment,
  instance,
  activeStage,
  sandboxes,
  sims,
  currentSandboxId,
  onPickSandbox,
  onOpenSimulation,
}: ExperimentBriefProps) {
  return (
    <div className="flex h-full min-h-0 flex-col gap-4 overflow-y-auto p-4">
      {activeStage !== undefined ? (
        <section className="sticky top-0 z-base -mx-4 shrink-0 bg-dark-bg px-4 pb-2 pt-1">
          <h3 className="text-xs font-medium text-on-dark-sub">当前阶段</h3>
          <p className="text-sm text-on-dark">
            第 {activeStage} 阶段 ·{' '}
            {(instance.stages ?? []).find((stage) => stage.stage === activeStage)?.title ?? ''}
          </p>
        </section>
      ) : null}

      {sandboxes.length > 0 ? (
        <section className="flex flex-col gap-2">
          <h3 className="text-xs font-medium text-on-dark-sub">实验环境</h3>
          <ul className="flex flex-col gap-1">
            {sandboxes.map((sandbox) => (
              <li key={sandbox.sandbox_id}>
                <button
                  type="button"
                  onClick={() => onPickSandbox(sandbox.sandbox_id)}
                  aria-pressed={sandbox.sandbox_id === currentSandboxId}
                  className={
                    'hit-target relative flex w-full flex-col rounded-md border px-3 py-2 text-left focus-visible:outline-2 focus-visible:outline-accent focus-visible:-outline-offset-2 ' +
                    (sandbox.sandbox_id === currentSandboxId
                      ? 'border-accent bg-dark-elevated shadow-sm'
                      : 'border-dark-line bg-dark-surface hover:bg-dark-elevated')
                  }
                >
                  <span className="truncate text-sm text-on-dark">{sandbox.component_id}</span>
                  <span className="truncate font-mono text-xs text-on-dark-sub">
                    {sandbox.runtime_code}
                  </span>
                </button>
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      {sims.length > 0 ? (
        <section className="flex flex-col gap-2">
          <h3 className="text-xs font-medium text-on-dark-sub">仿真场景</h3>
          <ul className="flex flex-col gap-1">
            {sims.map((sim) => (
              <li key={sim.session_id}>
                <button
                  type="button"
                  onClick={() => onOpenSimulation(sim)}
                  className="hit-target flex w-full flex-col rounded-md border border-dark-line bg-dark-surface px-3 py-2 text-left hover:bg-dark-elevated focus-visible:outline-2 focus-visible:outline-accent focus-visible:-outline-offset-2"
                >
                  <span className="truncate text-sm text-on-dark">{sim.component_id}</span>
                  <span className="truncate font-mono text-xs text-on-dark-sub">
                    {sim.package_code} · {sim.version}
                  </span>
                </button>
              </li>
            ))}
          </ul>
          <p className="text-xs text-on-dark-faint">
            仿真场景在仿真工作台推演,推演结论回到这里做判分。
          </p>
        </section>
      ) : null}

      <section className="flex shrink-0 flex-col gap-2">
        <div className="flex items-center gap-2">
          <FlaskConical aria-hidden="true" className="size-4 text-accent" />
          <h2 className="text-sm font-medium text-on-dark">实验说明</h2>
        </div>
        <p className="whitespace-pre-wrap text-xs leading-relaxed text-on-dark-sub">
          {experiment.description || '老师没有写额外说明,按阶段任务推进即可。'}
        </p>
      </section>
    </div>
  )
}

function NoEnvironmentStage({ sims }: { sims: SimSessionRef[] }) {
  return (
    <div className="flex h-full flex-col items-center justify-center gap-2 p-6 text-center">
      <p className="text-base text-on-dark">这个阶段没有代码环境</p>
      <p className="max-w-md text-sm text-on-dark-sub">
        {sims.length > 0
          ? '本阶段用仿真场景推演。去仿真实验室打开对应场景,推演完回到右栏判分。'
          : '本阶段不需要动手写代码,按右栏的检查点判分推进即可。'}
      </p>
    </div>
  )
}

function ReleasedEnvironmentStage() {
  return (
    <div className="flex h-full flex-col items-center justify-center gap-2 p-6 text-center">
      <p className="text-base text-on-dark">实验环境已释放</p>
      <p className="max-w-md text-sm text-on-dark-sub">
        已保存的代码、检查点和报告不会丢失。点击下方“重建实验环境”后可以继续实验。
      </p>
    </div>
  )
}

function RecycledEnvironmentStage() {
  return (
    <div className="flex h-full flex-col items-center justify-center gap-2 p-6 text-center">
      <p className="text-base text-on-dark">实验环境已回收</p>
      <p className="max-w-md text-sm text-on-dark-sub">
        已保存的代码、检查点和报告不会丢失。返回实验详情后重新进入,系统会准备新的环境。
      </p>
    </div>
  )
}

function FailedEnvironmentStage() {
  return (
    <div className="flex h-full flex-col items-center justify-center gap-2 p-6 text-center">
      <TriangleAlert aria-hidden="true" className="size-6 text-on-dark-danger" />
      <p className="text-base text-on-dark">实验环境没能准备好</p>
      <p className="max-w-md text-sm text-on-dark-sub">
        本次环境没有启动成功,已有的实验进度仍然保留。点击下方“重建实验环境”后可以继续实验。
      </p>
    </div>
  )
}

interface ReportModalProps {
  instanceId: string
  onClose: () => void
  onSubmitted: () => void
}

// 后端校验文件并生成对象引用，页面只提交报告文件。
function ReportModal({ instanceId, onClose, onSubmitted }: ReportModalProps) {
  const inputRef = useRef<HTMLInputElement>(null)
  const [file, setFile] = useState<File>()
  const [progress, setProgress] = useState<number>()
  const [formError, setFormError] = useState<string>()
  const [working, setWorking] = useState(false)
  const { errors, validate } = useFormValidation(
    useCallback(
      () => ({
        file: file ? null : '请选择实验报告文件',
      }),
      [file]
    )
  )

  const submit = useCallback(async () => {
    if (!validate() || !file) return
    setFormError(undefined)
    setWorking(true)
    try {
      await api.experiment.submitReport(instanceId, file, setProgress)
      toast.success('报告已提交,等老师批改')
      onSubmitted()
    } catch (error) {
      setFormError(userFacingErrorMessage(error, '提交没有成功,请稍后重试。'))
    } finally {
      setWorking(false)
      setProgress(undefined)
    }
  }, [file, instanceId, onSubmitted, validate])

  return (
    <Modal open onOpenChange={(open) => !open && onClose()}>
      <ModalContent size="xl">
        <ModalHeader>
          <ModalTitle>提交实验报告</ModalTitle>
          <ModalDescription>
            选择 PDF、Markdown 或纯文本报告。提交后由老师批改,结果会显示在实验工作台。
          </ModalDescription>
        </ModalHeader>
        <ModalBody className="flex flex-col gap-3">
          <FormField label="实验报告文件" htmlFor="report-file" required error={errors.file}>
            <input
              id="report-file"
              ref={inputRef}
              type="file"
              accept=".pdf,.md,.markdown,.txt,application/pdf,text/markdown,text/plain"
              aria-label="选择实验报告文件"
              aria-invalid={Boolean(errors.file)}
              onBlur={() => validate(['file'])}
              className="sr-only"
              onChange={(event) => {
                const selected = event.target.files?.[0]
                event.target.value = ''
                if (selected) setFile(selected)
              }}
            />
            <div className="flex flex-wrap items-center gap-3">
              <Button
                type="button"
                variant="outline"
                leftIcon={FileUp}
                aria-hidden="true"
                tabIndex={-1}
                onClick={() => inputRef.current?.click()}
              >
                {file ? '更换报告' : '选择报告'}
              </Button>
              <span role="status" className="min-w-0 text-sm text-ink-sub">
                {progress !== undefined
                  ? `已上传 ${progress}%`
                  : file
                    ? `${file.name} · ${formatFileSize(file.size)}`
                    : ''}
              </span>
            </div>
          </FormField>
          {formError ? <Callout tone="danger">{formError}</Callout> : null}
        </ModalBody>
        <ModalFooter>
          <Button variant="outline" onClick={onClose}>
            继续做实验
          </Button>
          <Button variant="seal" leftIcon={Send} loading={working} onClick={() => void submit()}>
            提交报告
          </Button>
        </ModalFooter>
      </ModalContent>
    </Modal>
  )
}

function filterByStage<T extends { stage: number }>(items: T[], activeStage?: number): T[] {
  if (activeStage === undefined) return items
  const matched = items.filter((item) => item.stage === activeStage)
  return matched.length > 0 ? matched : items.filter((item) => item.stage === 0)
}
