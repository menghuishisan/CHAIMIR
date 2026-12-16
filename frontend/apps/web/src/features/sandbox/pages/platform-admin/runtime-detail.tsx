import { useEffect, useRef, useState } from 'react'
import { useParams } from 'react-router'
import {
  CircleSlash,
  CloudDownload,
  Container,
  Plus,
  RefreshCw,
  Server,
  Settings2,
  ShieldCheck,
} from 'lucide-react'
import {
  ImagePrepullStatus,
  RuntimeAdapterLevel,
  RuntimeImageStatus,
  RuntimeSelftestStatus,
  RuntimeStatus,
  type SandboxPrepullStatus,
  type SandboxRuntime,
  type SandboxRuntimeImage,
  type SandboxRuntimeSelftestStatus,
} from '@chaimir/api-client'
import {
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  DescriptionList,
  FormField,
  Input,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  PageHeader,
  PageScaffold,
  Progress,
  Skeleton,
  Select,
  StatusIndicator,
  Steps,
  Table,
  toast,
  type TableColumn,
} from '@chaimir/ui'
import { api } from '../../../../app/api'
import { ResourceError, ResourceState } from '../../../../components/ResourceState'
import { locationLabel, useAsyncResource, usePageLocation } from '../../../../hooks'
import { useFormValidation } from '../../../../hooks/useFormValidation'
import {
  imagePrepullStatusLabel,
  runtimeImageStatusLabel,
  runtimeSelftestStatusLabel,
  runtimeStatusLabel,
} from '../../../../utils/labels/sandbox'
import { userFacingErrorMessage } from '../../../../utils/userFacingError'
import { ONBOARDING_STEPS, runtimeOnboarding } from '../../runtimeOnboarding'
import { useOrchestrationCatalog } from '../../useOrchestrationCatalog'
import {
  runtimeContainerName,
  runtimeContainerPortCount,
  runtimeDisabledReason,
  runtimeNativeActions,
  runtimeSidecarCount,
  runtimeWorkspaceDir,
} from '../../runtimeSpec'
import { selftestReasonText, selftestResultText, selftestStageText } from '../../selftestText'
import {
  imagePrepullStatusTone,
  runtimeSelftestStatusTone,
  runtimeStatusTone,
} from '../../statusPresentation'
import { RuntimeFormModal } from './runtime-form'

const ADAPTER_LEVEL_LABELS: Record<number, string> = {
  [RuntimeAdapterLevel.HOSTED]: '只托管环境',
  [RuntimeAdapterLevel.STANDARD]: '声明标准链能力',
  [RuntimeAdapterLevel.PLUGIN]: '自带插件实现',
}

export default function PlatformRuntimeDetailPage() {
  const { runtimeId = '' } = useParams<{ runtimeId: string }>()
  const runtime = useAsyncResource(
    () => api.sandbox.getRuntime(runtimeId),
    [runtimeId],
    () => false
  )
  const images = useAsyncResource(
    () => api.sandbox.listRuntimeImages(runtimeId),
    [runtimeId],
    (value) => value.length === 0
  )
  usePageLocation([{ label: locationLabel(runtime, (data) => data.name, '运行时详情') }])

  return <RuntimeDetail key={runtimeId} runtimeId={runtimeId} runtime={runtime} images={images} />
}

const PREPULL_POLL_INTERVAL_MS = 2_000
const PREPULL_POLL_TIMEOUT_MS = 180_000

function RuntimeDetail({
  runtimeId,
  runtime,
  images,
}: {
  runtimeId: string
  runtime: ReturnType<typeof useAsyncResource<SandboxRuntime>>
  images: ReturnType<typeof useAsyncResource<SandboxRuntimeImage[]>>
}) {
  const catalog = useOrchestrationCatalog(runtime.refreshVersion)
  const [imageFormOpen, setImageFormOpen] = useState(false)
  const [configOpen, setConfigOpen] = useState(false)
  const reloadAll = () => {
    runtime.reload()
    images.reload()
  }

  return (
    <PageScaffold>
      <ResourceState
        resource={runtime}
        emptyIcon={Server}
        emptyTitle="没有找到这条运行时"
        emptyDescription="运行时可能已被移除,回链运行时重新选择。"
        skeleton={
          <div className="flex flex-col gap-4">
            <Skeleton variant="title" width="half" />
            <Skeleton variant="block" />
          </div>
        }
      >
        {(data) => {
          const imageList = (images.data ?? []).filter((image) =>
            image.runtime_id === data.id && image.execution_digest === data.execution_digest
          )
          const stale = images.status === 'success' && imageList.length !== images.data?.length
          const availableImages = imageList.filter(
            (item) => item.status === RuntimeImageStatus.AVAILABLE
          ).length
          const imagesKnown = !stale && (images.status === 'success' || images.status === 'empty')
          const progress = runtimeOnboarding({
            status: data.status,
            selftest: data.selftest_status,
            currentImages: imageList,
            catalogVersions: catalog.versions(data.code),
            availableImages: imagesKnown ? availableImages : undefined,
            disabledReason: runtimeDisabledReason(data.adapter_spec),
          })
          const selectable = imagesKnown && progress.done === ONBOARDING_STEPS.length
          const disabled = data.status === RuntimeStatus.DISABLED
          const primary =
            disabled || selectable || !imagesKnown ? null : availableImages === 0 ? (
              <Button variant="primary" leftIcon={Plus} onClick={() => setImageFormOpen(true)}>
                登记镜像版本
              </Button>
            ) : null

          return (
            <>
              <PageHeader
                title={data.name}
                status={
                  <span className="flex flex-wrap items-center gap-2">
                    <StatusIndicator
                      tone={runtimeStatusTone(data.status)}
                      label={runtimeStatusLabel(data.status)}
                    />
                    <StatusIndicator
                      tone={selectable ? 'success' : 'neutral'}
                      appearance="text"
                      label={selectable ? '教师可以选用' : '教师暂不可选'}
                    />
                  </span>
                }
                meta={[
                  { value: <span className="font-mono">{data.code}</span> },
                  { value: data.eco },
                  { value: ADAPTER_LEVEL_LABELS[data.adapter_level] ?? '适配层级未登记' },
                ]}
                actions={primary}
              />

              {stale ? (
                <Callout tone="warning">镜像需要重新确认。<Button variant="ghost" onClick={reloadAll}>重新读取</Button></Callout>
              ) : null}
              {catalog.resource.status === 'error' ? <ResourceError resource={catalog.resource} surface="compact" /> : null}
              <OnboardingFlow
                done={progress.done}
                reason={progress.next}
                failed={progress.failedIndex !== undefined}
              />

              <div className="mt-6 flex flex-col gap-6">
                <ImagesSection
                  runtimeId={runtimeId}
                  images={images}
                  onRegister={() => setImageFormOpen(true)}
                  onChanged={reloadAll}
                />
                <div className="grid gap-6 lg:grid-cols-2">
                  <RuntimeImageSelftest
                    key={`${data.id}:${data.execution_digest}`}
                    runtime={data}
                    images={imagesKnown ? imageList : []}
                    onDone={reloadAll}
                  />
                  <ConfigCard runtime={data} onEdit={() => setConfigOpen(true)} />
                </div>
              </div>
            </>
          )
        }}
      </ResourceState>
      {imageFormOpen ? (
        <ImageFormModal
          runtimeId={runtimeId}
          onClose={() => setImageFormOpen(false)}
          onSaved={() => {
            setImageFormOpen(false)
            reloadAll()
          }}
        />
      ) : null}
      {configOpen && runtime.data ? (
        <RuntimeFormModal
          runtime={runtime.data}
          onClose={() => setConfigOpen(false)}
          onSaved={() => {
            setConfigOpen(false)
            reloadAll()
          }}
        />
      ) : null}
    </PageScaffold>
  )
}

function selftestBlockers(runtime: SandboxRuntime, availableImages: number): string[] {
  const out: string[] = []
  if (runtime.status === RuntimeStatus.DISABLED)
    out.push('运行时已下架,先在「修改配置」里重新开放目录')
  if (availableImages === 0) out.push('还没有可用的镜像版本')
  const reason = runtimeDisabledReason(runtime.adapter_spec)
  if (reason) out.push(reason)
  return out
}

function OnboardingFlow({
  done,
  reason,
  failed,
}: {
  done: number
  reason?: string
  failed: boolean
}) {
  const steps = ONBOARDING_STEPS.map((label, index) => ({
    key: label,
    label,
    description: index === done ? reason : undefined,
  }))
  return (
    <Card>
      <CardBody>
        <Steps steps={steps} current={done} />
        {failed && reason ? <p className="mt-3 text-sm text-danger">{reason}</p> : null}
      </CardBody>
    </Card>
  )
}

interface ImagesSectionProps {
  runtimeId: string
  images: ReturnType<typeof useAsyncResource<SandboxRuntimeImage[]>>
  onRegister: () => void
  onChanged: () => void
}

function ImagesSection({ runtimeId, images, onRegister, onChanged }: ImagesSectionProps) {
  const [busyKey, setBusyKey] = useState<string>()
  const [compositionDigest, setCompositionDigest] = useState('')
  const [prepullStatus, setPrepullStatus] = useState<SandboxPrepullStatus>()
  const [disableTarget, setDisableTarget] = useState<SandboxRuntimeImage>()
  const [actionError, setActionError] = useState<string>()
  const actionInFlightRef = useRef(false)
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      // 离页只结束页面观察,服务端已经接受的预拉取继续按原生命周期执行。
      mountedRef.current = false
    }
  }, [])

  const prepull = async () => {
    if (actionInFlightRef.current) return
    actionInFlightRef.current = true
    setBusyKey('prepull')
    setActionError(undefined)
    try {
      const digest = compositionDigest.trim()
      if (!digest) {
        setActionError('请先填写冻结组合摘要,再执行预拉取。')
        return
      }
      let triggeredStatus: SandboxPrepullStatus | undefined
      let started = false
      const triggerPromise = api.sandbox.prepullComposition(digest).then((status) => {
        triggeredStatus = status
        return status
      })
      let triggerError: unknown
      let queryError: unknown
      const quickStatus = await Promise.race<SandboxPrepullStatus | undefined>([
        triggerPromise,
        wait(500).then(() => undefined),
      ])
      // 立即接住长请求失败;状态轮询负责展示任务结果,离页后不再写回旧界面。
      triggerPromise.catch((error) => {
        triggerError = error
      })
      if (!mountedRef.current) return
      if (quickStatus) {
        setPrepullStatus(quickStatus)
      }

      const deadline = Date.now() + PREPULL_POLL_TIMEOUT_MS
      let lastStatus: SandboxPrepullStatus | undefined = quickStatus
      while (mountedRef.current && Date.now() < deadline) {
        try {
          const queriedStatus = triggeredStatus ?? (await api.sandbox.getCompositionPrepull(digest))
          if (!mountedRef.current) return
          lastStatus = triggeredStatus ?? queriedStatus
          queryError = undefined
        } catch (error) {
          if (!mountedRef.current) return
          if (triggerError && !started) throw triggerError
          if (queryError) throw error
          queryError = error
          await wait(PREPULL_POLL_INTERVAL_MS)
          continue
        }

        if (lastStatus.prepull_status === ImagePrepullStatus.RUNNING) started = true
        // 触发尚未落库时GET可能先读到上次终态,不能把它当作本次任务结果。
        if (!started && !triggeredStatus) {
          if (triggerError) throw triggerError
          await wait(PREPULL_POLL_INTERVAL_MS)
          continue
        }
        setPrepullStatus(lastStatus)

        if (lastStatus.prepull_status === ImagePrepullStatus.SUCCEEDED) {
          toast.success(`预拉取完成,${lastStatus.ready_nodes} 个节点已就绪`)
          return
        }
        if (lastStatus.prepull_status === ImagePrepullStatus.FAILED) {
          if (triggerError) throw triggerError
          throw new Error('预拉取没有完成,请读取进度后重试。')
        }
        await wait(PREPULL_POLL_INTERVAL_MS)
      }

      if (!mountedRef.current) return
      if (queryError) throw queryError
      if (lastStatus?.prepull_status === ImagePrepullStatus.RUNNING) {
        toast.info('预拉取仍在进行,请稍后查看进度。')
        return
      }
      if (triggerError) throw triggerError
      throw new Error('预拉取仍在进行,请稍后刷新进度。')
    } catch (error) {
      if (mountedRef.current) {
        setActionError(userFacingErrorMessage(error, '预拉取没有完成,请稍后查看进度。'))
      }
    } finally {
      actionInFlightRef.current = false
      if (mountedRef.current) setBusyKey(undefined)
    }
  }

  const refreshPrepull = async () => {
    if (actionInFlightRef.current) return
    actionInFlightRef.current = true
    setBusyKey('query')
    setActionError(undefined)
    try {
      const digest = compositionDigest.trim()
      if (!digest) {
        setActionError('请先填写冻结组合摘要,再查询预拉取进度。')
        return
      }
      const status = await api.sandbox.getCompositionPrepull(digest)
      if (!mountedRef.current) return
      setPrepullStatus(status)
      if (status.prepull_status === ImagePrepullStatus.SUCCEEDED) {
        toast.success(`预拉取完成,${status.ready_nodes} 个节点已就绪`)
      } else if (status.prepull_status === ImagePrepullStatus.FAILED) {
        setActionError('预拉取没有完成,请重新发起预拉取。')
      } else {
        toast.info(
          status.prepull_status === ImagePrepullStatus.RUNNING
            ? '预拉取仍在进行,请稍后查看进度。'
            : '这份组合还未预拉取,请先发起预拉取。'
        )
      }
    } catch (error) {
      if (mountedRef.current) {
        setActionError(userFacingErrorMessage(error, '没能读到预拉取进度,请稍后重试。'))
      }
    } finally {
      actionInFlightRef.current = false
      if (mountedRef.current) setBusyKey(undefined)
    }
  }

  const imageStatus = (image: SandboxRuntimeImage) => (
    <StatusIndicator
      appearance="text"
      tone={image.status === RuntimeImageStatus.AVAILABLE ? 'success' : 'neutral'}
      label={runtimeImageStatusLabel(image.status)}
    />
  )
  const imageSelftest = (image: SandboxRuntimeImage) => (
    <StatusIndicator
      appearance="text"
      tone={runtimeSelftestStatusTone(image.selftest_status)}
      label={runtimeSelftestStatusLabel(image.selftest_status)}
    />
  )
  const disableAction = (image: SandboxRuntimeImage) =>
    image.status === RuntimeImageStatus.AVAILABLE ? (
      <Button
        variant="ghost"
        size="sm"
        leftIcon={CircleSlash}
        disabled={busyKey !== undefined}
        onClick={() => setDisableTarget(image)}
      >
        下架
      </Button>
    ) : null

  const columns: TableColumn<SandboxRuntimeImage>[] = [
    { key: 'version', header: '版本' },
    {
      key: 'digest',
      header: '镜像摘要',
      render: (image) => (
        <span className="block max-w-56 truncate font-mono text-xs text-ink-sub" title={image.image_url}>
          {digestFromImageUrl(image.image_url) || '没有摘要'}
        </span>
      ),
    },
    { key: 'status', header: '状态', render: imageStatus },
    { key: 'selftest', header: '自检', render: imageSelftest },
    { key: 'actions', header: <span className="sr-only">操作</span>, align: 'right', render: disableAction },
  ]

  return (
    <Card>
      <CardHeader
        title="镜像版本"
        description="镜像要来自平台私有仓库并通过签名与漏洞扫描。预拉取按冻结组合进行,完成后学生开这个组合的环境不用等下载。"
        actions={
          <Button variant="outline" size="sm" leftIcon={Plus} onClick={onRegister}>
            登记镜像版本
          </Button>
        }
      />
      <CardBody className="flex flex-col gap-4">
        <FormField
          label="冻结组合摘要"
          htmlFor="prepull-digest"
          helper="预拉取与进度只针对这个组合锁定的完整镜像"
        >
          <Input
            id="prepull-digest"
            value={compositionDigest}
            disabled={busyKey !== undefined}
            placeholder="sha256:..."
            className="font-mono text-sm sm:max-w-md"
            onChange={(event) => {
              const digest = event.target.value
              if (digest.trim() !== compositionDigest.trim()) {
                // 进度只属于当前摘要,不能让上一次组合的成功或进行中状态冒用到新输入。
                setPrepullStatus(undefined)
                setActionError(undefined)
              }
              setCompositionDigest(digest)
            }}
          />
        </FormField>
        <div className="flex flex-wrap items-center gap-3">
          <Button
            variant="outline"
            size="sm"
            leftIcon={CloudDownload}
            loading={busyKey === 'prepull'}
            disabled={busyKey !== undefined}
            onClick={() => void prepull()}
          >
            准备组合
          </Button>
          <Button
            variant="ghost"
            size="sm"
            leftIcon={RefreshCw}
            loading={busyKey === 'query'}
            disabled={busyKey !== undefined}
            onClick={() => void refreshPrepull()}
          >
            查看组合进度
          </Button>
          <PrepullCell status={prepullStatus} />
        </div>
        {actionError ? <Callout tone="danger">{actionError}</Callout> : null}
        <ResourceState
          resource={images}
          emptyIcon={Container}
          emptyTitle="还没有登记镜像版本"
          emptyDescription="登记一个带不可变摘要的镜像版本后,才能运行自检。"
          emptyAction={
            <Button variant="outline" leftIcon={Plus} onClick={onRegister}>
              登记镜像版本
            </Button>
          }
          skeleton={
            <Table columns={columns} data={[]} rowKey={() => ''} loading elevated={false} />
          }
        >
          {(list) => (
            <Table
              columns={columns}
              data={list}
              rowKey={(item) => item.id}
              elevated={false}
              mobileCard={(image) => ({
                title: <>版本 {image.version}</>,
                meta: <>
                  <span className="block font-mono text-xs" title={image.image_url}>
                    {digestFromImageUrl(image.image_url) || '没有摘要'}
                  </span>
                  <span className="mt-1 flex flex-wrap gap-x-3 gap-y-1">{imageStatus(image)}{imageSelftest(image)}</span>
                </>,
                action: disableAction(image),
              })}
            />
          )}
        </ResourceState>
      </CardBody>

      {disableTarget ? (
        <DisableImageModal
          runtimeId={runtimeId}
          image={disableTarget}
          onClose={() => setDisableTarget(undefined)}
          onDone={() => {
            setDisableTarget(undefined)
            onChanged()
          }}
        />
      ) : null}
    </Card>
  )
}

function PrepullCell({ status }: { status?: SandboxPrepullStatus }) {
  if (!status) return <span className="text-sm text-ink-sub">未查询</span>
  const share = status.desired_nodes > 0 ? (status.ready_nodes / status.desired_nodes) * 100 : 0
  return (
    <span className="flex min-w-32 flex-col gap-1">
      <StatusIndicator
        appearance="text"
        tone={imagePrepullStatusTone(status.prepull_status)}
        label={imagePrepullStatusLabel(status.prepull_status)}
      />
      {status.prepull_status === ImagePrepullStatus.RUNNING ? (
        <Progress value={share} label="节点就绪" />
      ) : status.desired_nodes > 0 ? (
        <span className="text-xs tabular-nums text-ink-sub">
          {status.ready_nodes}/{status.desired_nodes} 个节点就绪
        </span>
      ) : null}
    </span>
  )
}

function RuntimeImageSelftest({
  runtime,
  images,
  onDone,
}: {
  runtime: SandboxRuntime
  images: SandboxRuntimeImage[]
  onDone: () => void
}) {
  const [selectedId, setSelectedId] = useState<string>()
  const image = images.find((item) => item.id === selectedId)
  const prompt = images.length ? '请选择要自检的镜像版本' : '请先登记镜像版本'
  return (
    <Card>
      <CardHeader title="镜像版本自检" />
      <CardBody className="flex flex-col gap-4">
        <FormField label="镜像版本" htmlFor="selftest-image">
          <Select
            id="selftest-image"
            value={image?.id ?? ''}
            onValueChange={setSelectedId}
            options={images.map((item) => ({ value: item.id, label: item.version }))}
            disabled={!images.length}
            placeholder={prompt}
          />
        </FormField>
        {image ? (
          <SelectedImageSelftest
            key={image.id}
            runtime={runtime}
            image={image}
            onDone={onDone}
          />
        ) : (
          <p className="text-sm text-ink-sub">{prompt}。</p>
        )}
      </CardBody>
    </Card>
  )
}

function SelectedImageSelftest({
  runtime,
  image,
  onDone,
}: {
  runtime: SandboxRuntime
  image: SandboxRuntimeImage
  onDone: () => void
}) {
  const selftest = useRuntimeSelftest(runtime.id, image.id, runtime.execution_digest, onDone)
  const blockers = selftestBlockers(runtime, image.status === RuntimeImageStatus.AVAILABLE ? 1 : 0)
  return (
    <SelftestCard
      image={image}
      result={selftest.result}
      blockers={blockers}
      working={selftest.working}
      actionError={selftest.actionError}
      onRun={() => void selftest.run()}
      onLoad={() => void selftest.load()}
    />
  )
}

interface SelftestCardProps {
  image: SandboxRuntimeImage
  result?: SandboxRuntimeSelftestStatus
  blockers: string[]
  working: boolean
  actionError?: string
  onRun: () => void
  onLoad: () => void
}

function SelftestCard({
  image,
  result,
  blockers,
  working,
  actionError,
  onRun,
  onLoad,
}: SelftestCardProps) {
  const detail = result?.detail
  const detailItems: { term: string; description: string; mono?: boolean }[] = []
  if (detail?.result)
    detailItems.push({ term: '自检结果', description: selftestResultText(detail.result) })
  if (detail?.stage)
    detailItems.push({ term: '停在哪一步', description: selftestStageText(detail.stage) })
  if (detail?.reason)
    detailItems.push({ term: '原因', description: selftestReasonText(detail.reason) })
  if (detail?.trace_id)
    detailItems.push({ term: '报障编号', description: detail.trace_id, mono: true })

  const selftestStatus = result?.selftest_status ?? image.selftest_status
  const running = result?.detail.result === 'running'
  const failed = selftestStatus === RuntimeSelftestStatus.FAILED

  return (
    <div className="flex flex-col gap-4">
      <StatusIndicator
        tone={runtimeSelftestStatusTone(running ? RuntimeSelftestStatus.PENDING : selftestStatus)}
        label={running ? '正在自检' : runtimeSelftestStatusLabel(selftestStatus)}
      />
      <div className="flex flex-col gap-4">
        <p className="text-sm text-ink-sub">
          {running
            ? '自检正在进行,可以稍后读取结果。'
            : selftestStatus === RuntimeSelftestStatus.PASSED
              ? '这个镜像版本已经通过当前配置的自检。新增版本需要单独自检。'
              : '自检会起一个一次性环境,跑通工作区读写与链能力后立即销毁。镜像拉到节点、容器能起来都不算通过。'}
        </p>
        {blockers.length > 0 ? (
          <Callout tone="warning" title="还不能自检">
            {blockers.join(';')}。
          </Callout>
        ) : null}
        {actionError ? <Callout tone="danger">{actionError}</Callout> : null}
        {detailItems.length > 0 ? (
          <DescriptionList dense items={detailItems} />
        ) : (
          <p className="text-sm text-ink-sub">
            还没有读到分步结果。可以读取上次结果,或开始一次新的自检。
          </p>
        )}
        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="outline"
            leftIcon={ShieldCheck}
            loading={working}
            disabled={working || running || blockers.length > 0}
            onClick={onRun}
          >
            {failed || selftestStatus === RuntimeSelftestStatus.PASSED ? '重新自检' : '运行自检'}
          </Button>
          <Button variant="ghost" disabled={working} onClick={onLoad}>
            读取上次结果
          </Button>
        </div>
      </div>
    </div>
  )
}

function ConfigCard({ runtime, onEdit }: { runtime: SandboxRuntime; onEdit: () => void }) {
  return (
    <Card>
      <CardHeader
        title="接入配置"
        actions={
          <Button variant="outline" size="sm" leftIcon={Settings2} onClick={onEdit}>
            修改配置
          </Button>
        }
      />
      <CardBody>
        <DescriptionList
          dense
          items={[
            {
              term: '适配层级',
              description: ADAPTER_LEVEL_LABELS[runtime.adapter_level] ?? '未登记',
            },
            { term: '链能力来源', description: capabilitySourceLabel(runtime) },
            {
              term: '工作区目录',
              description: runtimeWorkspaceDir(runtime.adapter_spec) || '未填写',
              mono: true,
            },
            {
              term: '主环境',
              description: runtimeContainerName(runtime.adapter_spec) || '未填写',
              mono: true,
            },
            {
              term: '对外端口',
              description: `${runtimeContainerPortCount(runtime.adapter_spec)} 个`,
            },
            { term: '附加组件', description: `${runtimeSidecarCount(runtime.adapter_spec)} 个` },
          ]}
        />
      </CardBody>
    </Card>
  )
}

function capabilitySourceLabel(runtime: SandboxRuntime): string {
  if (runtime.adapter_level === RuntimeAdapterLevel.PLUGIN) return '运行时插件'
  const actions = runtimeNativeActions(runtime.adapter_spec)
  if (actions.length) return actions.join('、')
  if (runtime.capability_impl.trim() !== '') return '平台内置实现'
  return '只托管环境,链操作由学生自己完成'
}

function useRuntimeSelftest(
  runtimeId: string,
  imageId: string,
  executionDigest: string,
  onDone: () => void
) {
  const [result, setResult] = useState<SandboxRuntimeSelftestStatus>()
  const [working, setWorking] = useState(false)
  const [actionError, setActionError] = useState<string>()
  const actionInFlightRef = useRef(false)
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  const showSelftestResult = (status: RuntimeSelftestStatus) => {
    if (status === RuntimeSelftestStatus.PASSED) {
      toast.success('该镜像版本自检通过')
    } else {
      toast.error('自检没有通过,请查看接入自检里的原因。')
    }
    onDone()
  }

  const request = async (action: 'run' | 'load') => {
    if (actionInFlightRef.current) return
    actionInFlightRef.current = true
    setWorking(true)
    setActionError(undefined)
    try {
      const status = action === 'run'
        ? await api.sandbox.runRuntimeSelftest(runtimeId, imageId)
        : await api.sandbox.getRuntimeSelftest(runtimeId, imageId)
      if (!mountedRef.current) return
      if (status.runtime_id !== runtimeId || status.image_id !== imageId || status.execution_digest !== executionDigest) {
        setResult(undefined)
        setActionError('自检结果与当前运行时或镜像版本不一致，请刷新后重新选择。')
        return
      }
      setResult(status)
      if (status.detail.result === 'running' || status.selftest_status === RuntimeSelftestStatus.PENDING) {
        toast.info(
          status.detail.result === 'running'
            ? '自检仍在进行，请稍后读取结果。'
            : '这个镜像版本还没有自检。'
        )
      } else {
        showSelftestResult(status.selftest_status)
      }
    } catch (error) {
      if (mountedRef.current) {
        const message = action === 'run'
          ? '暂时无法确认自检结果，请稍后读取结果。'
          : '没能读到自检结果，请稍后重试。'
        setActionError(userFacingErrorMessage(error, message))
      }
    } finally {
      actionInFlightRef.current = false
      if (mountedRef.current) setWorking(false)
    }
  }

  return { result, working, actionError, run: () => request('run'), load: () => request('load') }
}

interface ImageFormModalProps {
  runtimeId: string
  onClose: () => void
  onSaved: () => void
}

function ImageFormModal({ runtimeId, onClose, onSaved }: ImageFormModalProps) {
  const [imageUrl, setImageUrl] = useState('')
  const [version, setVersion] = useState('')
  const [formError, setFormError] = useState<string>()
  const [working, setWorking] = useState(false)

  const digest = digestFromImageUrl(imageUrl)

  const { errors, validateSubmit, validationRef } = useFormValidation(() => ({
    imageUrl: !digest ? '请填写带完整 SHA-256 摘要的镜像地址，最多 255 个字符' : null,
    version: !version || version !== version.trim() || Array.from(version).length > 64 || /\p{Cc}/u.test(version)
      ? '版本号应为 1 至 64 个字符，不能有首尾空白或控制字符'
      : null,
  }))

  const submit = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!validateSubmit()) return

    setFormError(undefined)
    setWorking(true)
    try {
      await api.sandbox.registerRuntimeImage(runtimeId, {
        image_url: imageUrl.trim(),
        version,
      })
      toast.success('镜像版本已登记,接下来运行自检')
      onSaved()
    } catch (error) {
      setFormError(
        userFacingErrorMessage(
          error,
          '登记没有成功。请确认镜像来自平台私有仓库,且已完成签名与漏洞扫描。'
        )
      )
    } finally {
      setWorking(false)
    }
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !working && onClose()}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle>登记镜像版本</DialogTitle>
          <DialogDescription>
            镜像要来自平台私有仓库,并且已经过签名验证与漏洞扫描,不满足的会被拒绝登记。
          </DialogDescription>
        </DialogHeader>
        <form ref={validationRef} onSubmit={submit} noValidate>
          <DialogBody className="flex flex-col gap-4">
            <FormField
              label="镜像地址"
              htmlFor="image-url"
              required
              error={errors.imageUrl}
              helper="必须带 @sha256 内容摘要,保证每次拉到的是同一份镜像"
            >
              <Input
                id="image-url"
                className="font-mono text-sm"
                value={imageUrl}
                placeholder="仓库地址@sha256:内容摘要"
                onChange={(event) => setImageUrl(event.target.value)}
              />
            </FormField>
            <FormField label="内容摘要" helper="从镜像地址里自动读取,不需要手填">
              <Input readOnly className="font-mono text-sm" value={digest || '等待填写镜像地址'} />
            </FormField>
            <FormField
              label="版本号"
              htmlFor="image-version"
              required
              error={errors.version}
              helper="教师与判题器按版本号引用这个镜像"
            >
              <Input
                id="image-version"
                value={version}
                placeholder="v1.14.0"
                onChange={(event) => setVersion(event.target.value)}
              />
            </FormField>
            {formError ? <Callout tone="danger">{formError}</Callout> : null}
          </DialogBody>
          <DialogFooter>
            <Button type="button" variant="outline" disabled={working} onClick={onClose}>
              取消
            </Button>
            <Button type="submit" variant="primary" loading={working}>
              登记版本
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

interface DisableImageModalProps {
  runtimeId: string
  image: SandboxRuntimeImage
  onClose: () => void
  onDone: () => void
}

function DisableImageModal({ runtimeId, image, onClose, onDone }: DisableImageModalProps) {
  const [formError, setFormError] = useState<string>()
  const [working, setWorking] = useState(false)

  const submit = async () => {
    setFormError(undefined)
    setWorking(true)
    try {
      await api.sandbox.disableRuntimeImage(runtimeId, image.id)
      toast.success('镜像版本已下架')
      onDone()
    } catch (error) {
      setFormError(userFacingErrorMessage(error, '下架没有成功,请稍后重试。'))
    } finally {
      setWorking(false)
    }
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !working && onClose()}>
      <DialogContent size="sm">
        <DialogHeader>
          <DialogTitle>下架镜像版本 {image.version}</DialogTitle>
          <DialogDescription>
            下架后不能被新组合选用。已发布组合仍按冻结版本核验安全证明,可继续启动或恢复。
          </DialogDescription>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-4">
          <p className="break-all font-mono text-xs text-ink-sub">{image.image_url}</p>
          {formError ? <Callout tone="danger">{formError}</Callout> : null}
        </DialogBody>
        <DialogFooter>
          <Button variant="outline" disabled={working} onClick={onClose}>
            取消
          </Button>
          <Button variant="danger" loading={working} onClick={() => void submit()}>
            确认下架
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function wait(milliseconds: number): Promise<void> {
  return new Promise((resolve) => window.setTimeout(resolve, milliseconds))
}

function digestFromImageUrl(imageUrl: string): string {
  const url = imageUrl.trim()
  if (Array.from(url).length > 255) return ''
  return /^[^@\s]+@(sha256:[0-9a-f]{64})$/.exec(url)?.[1] ?? ''
}
