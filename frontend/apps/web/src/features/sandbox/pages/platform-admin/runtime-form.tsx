// 运行时登记表单：用字段级控件编辑受控声明，页面不接收或解析原始 JSON。

import { useId, useState } from 'react'
import {
  RuntimeAdapterLevel,
  RuntimeStatus,
  type SandboxAdapterSpec,
  type SandboxRuntime,
  type SandboxRuntimeRequest,
} from '@chaimir/api-client'
import {
  Button,
  Callout,
  FormField,
  Input,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  SegmentedControl,
  Select,
  toast,
} from '@chaimir/ui'
import { api } from '../../../../app/api'
import { RuntimeFormGroup } from '../../components/RuntimeFormGroup'
import { useFormValidation } from '../../../../hooks/useFormValidation'
import { CommandArgvFields } from '../../components/CommandArgvFields'
import { runtimeStatusLabel } from '../../../../utils/labels/sandbox'
import {
  stringArray,
  numberText,
  recordOrEmpty,
  stringValue,
  validCommand,
} from '../../dynamicSpec'
import { userFacingErrorMessage } from '../../../../utils/userFacingError'
import {
  RuntimeContainerAccessFields,
  readRuntimeContainerAccess,
  runtimeContainerAccessFields,
  validRuntimeContainerAccess,
  type RuntimeContainerAccess,
} from '../../components/RuntimeContainerAccessFields'

const ADAPTER_LEVELS = [
  {
    value: String(RuntimeAdapterLevel.HOSTED),
    label: '一级 · 只托管环境',
    hint: '平台只负责启动环境',
  },
  {
    value: String(RuntimeAdapterLevel.STANDARD),
    label: '二级 · 声明标准链能力',
    hint: '平台统一调用部署、交易、查询和重置命令',
  },
  {
    value: String(RuntimeAdapterLevel.PLUGIN),
    label: '三级 · 自带插件实现',
    hint: '链能力由运行时插件实现',
  },
] as const

const SUBMITTABLE_STATUSES = [RuntimeStatus.ONBOARDING, RuntimeStatus.DISABLED] as const
interface PortState {
  clientId: string
  name: string
  containerPort: string
  servicePort: string
  protocol: string
  raw?: Record<string, unknown>
}
interface SidecarState {
  clientId: string
  name: string
  imageUrl: string
  prepullCommand: string[]
  command: string[]
  access: RuntimeContainerAccess
  raw?: Record<string, unknown>
}
interface VolumeState {
  clientId: string
  name: string
  mountPath: string
  studentAccess: string
  persistence: string
  snapshotScope: string
  raw?: Record<string, unknown>
}
interface CapabilityState {
  execTarget: string
  command: string[]
  timeout: string
}
interface FormSpec {
  baseSpec: Record<string, unknown>
  workspaceDir: string
  containerName: string
  prepullCommand: string[]
  containerAccess: RuntimeContainerAccess
  ports: PortState[]
  sidecars: SidecarState[]
  volumes: VolumeState[]
  resetStrategy: string
  capabilities: Record<'deploy' | 'tx' | 'query' | 'reset', CapabilityState>
  protocolSelftest: string[]
}

const capabilityKeys = ['deploy', 'tx', 'query', 'reset'] as const

function hasCapabilityInput(item: CapabilityState) {
  return item.execTarget !== '' || item.timeout !== '' || item.command.some((arg) => arg !== '')
}

const emptyCapabilities = (): FormSpec['capabilities'] => ({
  deploy: { execTarget: '', command: [''], timeout: '' },
  tx: { execTarget: '', command: [''], timeout: '' },
  query: { execTarget: '', command: [''], timeout: '' },
  reset: { execTarget: '', command: [''], timeout: '' },
})

function readFormSpec(runtime?: SandboxRuntime): FormSpec {
  const spec = recordOrEmpty(runtime?.adapter_spec)
  const container = recordOrEmpty(spec.runtime_container)
  const ports = Array.isArray(container.ports) ? container.ports : []
  const sidecars = Array.isArray(spec.infra_sidecars) ? spec.infra_sidecars : []
  const volumes = Array.isArray(spec.volume_domains) ? spec.volume_domains : []
  const capability = recordOrEmpty(spec.capability_commands)
  const capabilities = emptyCapabilities()
  for (const key of capabilityKeys) {
    const item = recordOrEmpty(capability[key])
    capabilities[key] = {
      execTarget: stringValue(item.exec_target),
      command: stringArray(item.command),
      timeout: numberText(item.timeout_seconds),
    }
  }
  return {
    baseSpec: spec,
    workspaceDir: stringValue(spec.workspace_dir) || '/workspace',
    containerName: stringValue(container.name),
    prepullCommand: stringArray(container.prepull_command),
    containerAccess: readRuntimeContainerAccess(container),
    ports: ports.map((item) => {
      const port = recordOrEmpty(item)
      return {
        clientId: crypto.randomUUID(),
        name: stringValue(port.name),
        containerPort: numberText(port.container_port),
        servicePort: numberText(port.service_port),
        protocol: stringValue(port.protocol) || 'TCP',
        raw: port,
      }
    }),
    sidecars: sidecars.map((item) => {
      const sidecar = recordOrEmpty(item)
      return {
        clientId: crypto.randomUUID(),
        name: stringValue(sidecar.name),
        imageUrl: stringValue(sidecar.image_url),
        prepullCommand: stringArray(sidecar.prepull_command),
        command: stringArray(sidecar.command),
        access: readRuntimeContainerAccess(sidecar),
        raw: sidecar,
      }
    }),
    volumes: volumes.map((item) => {
      const volume = recordOrEmpty(item)
      return {
        clientId: crypto.randomUUID(),
        name: stringValue(volume.name),
        mountPath: stringValue(volume.mount_path),
        studentAccess: stringValue(volume.student_access),
        persistence: stringValue(volume.persistence),
        snapshotScope: stringValue(volume.snapshot_scope),
        raw: volume,
      }
    }),
    resetStrategy: stringValue(capability.reset_strategy),
    capabilities,
    protocolSelftest: stringArray(spec.protocol_selftest),
  }
}

function buildAdapterSpec(form: FormSpec, adapterLevel: number): SandboxAdapterSpec {
  const baseSpec = { ...form.baseSpec }
  delete baseSpec.protocol_selftest
  return {
    ...baseSpec,
    ...(adapterLevel === RuntimeAdapterLevel.HOSTED
      ? { protocol_selftest: form.protocolSelftest }
      : {}),
    workspace_dir: form.workspaceDir.trim(),
    runtime_container: {
      ...recordOrEmpty(form.baseSpec.runtime_container),
      ...runtimeContainerAccessFields(
        recordOrEmpty(form.baseSpec.runtime_container),
        form.containerAccess
      ),
      name: form.containerName.trim(),
      prepull_command: form.prepullCommand,
      ports: form.ports.map((port) => ({
        ...port.raw,
        name: port.name.trim(),
        container_port: Number(port.containerPort),
        service_port: Number(port.servicePort),
        protocol: port.protocol.trim() || 'TCP',
      })),
    },
    infra_sidecars: form.sidecars.map((sidecar) => ({
      ...sidecar.raw,
      ...runtimeContainerAccessFields(sidecar.raw ?? {}, sidecar.access),
      name: sidecar.name.trim(),
      image_url: sidecar.imageUrl.trim(),
      prepull_command: sidecar.prepullCommand,
      command: sidecar.command,
    })),
    volume_domains: form.volumes.map((volume) => ({
      ...volume.raw,
      name: volume.name.trim(),
      mount_path: volume.mountPath.trim(),
      student_access: volume.studentAccess.trim(),
      persistence: volume.persistence.trim(),
      snapshot_scope: volume.snapshotScope.trim(),
    })),
    capability_commands: {
      ...Object.fromEntries(
        capabilityKeys.filter((key) => (key !== 'reset' || form.resetStrategy !== 'recreate_runtime') && hasCapabilityInput(form.capabilities[key])).map((key) => [
          key,
          {
            exec_target: form.capabilities[key].execTarget.trim(),
            command: form.capabilities[key].command,
            timeout_seconds:
              form.capabilities[key].timeout.trim() === ''
                ? 0
                : Number(form.capabilities[key].timeout),
          },
        ])
      ),
      reset_strategy: form.resetStrategy,

    },
  } as SandboxAdapterSpec
}

export interface RuntimeFormModalProps {
  runtime?: SandboxRuntime
  onClose: () => void
  onSaved: () => void
}

export function RuntimeFormModal({ runtime, onClose, onSaved }: RuntimeFormModalProps) {
  const fieldId = useId()
  const editing = runtime !== undefined
  const [code, setCode] = useState(runtime?.code ?? '')
  const [name, setName] = useState(runtime?.name ?? '')
  const [eco, setEco] = useState(runtime?.eco ?? '')
  const [adapterLevel, setAdapterLevel] = useState(
    String(runtime?.adapter_level ?? RuntimeAdapterLevel.STANDARD)
  )
  const [capabilityImpl, setCapabilityImpl] = useState(runtime?.capability_impl ?? '')
  const [pluginRef, setPluginRef] = useState(runtime?.plugin_ref ?? '')
  const [status, setStatus] = useState(
    String(
      runtime?.status === RuntimeStatus.AVAILABLE
        ? 0
        : runtime?.status === RuntimeStatus.DISABLED
          ? RuntimeStatus.DISABLED
          : RuntimeStatus.ONBOARDING
    )
  )
  // 保留打开时的编辑基线；展示字段修改不得重写执行声明、撤销自检。
  const [initialForm] = useState(() => readFormSpec(runtime))
  const [form, setForm] = useState(initialForm)
  const [formError, setFormError] = useState<string>()
  const [submitting, setSubmitting] = useState(false)
  const updateForm = <K extends keyof FormSpec>(key: K, value: FormSpec[K]) =>
    setForm((current) => ({ ...current, [key]: value }))
  const updateCapability = (
    key: keyof FormSpec['capabilities'],
    field: keyof CapabilityState,
    value: string | string[]
  ) =>
    setForm((current) => ({
      ...current,
      capabilities: {
        ...current.capabilities,
        [key]: { ...current.capabilities[key], [field]: value },
      },
    }))

  const capabilityKey =
    Number(adapterLevel) === RuntimeAdapterLevel.PLUGIN ? pluginRef.trim() : capabilityImpl.trim()
  const needsCapabilityCommands =
    capabilityKey === 'sandbox-exec' ||
    (Number(adapterLevel) === RuntimeAdapterLevel.STANDARD && capabilityKey === '')

  const { errors, validateSubmit, validationRef } = useFormValidation(() => {
    const next: Record<string, string | null> = {
      code: CODE_PATTERN.test(code.trim()) ? null : '短名只能使用小写字母、数字和连字符。',
      name: name.trim() === '' ? '请输入运行时名称。' : null,
      eco: eco.trim() === '' ? '请输入所属生态。' : null,
      workspaceDir: form.workspaceDir.startsWith('/') ? null : '工作区目录必须是环境内的绝对路径。',
      container: form.containerName.trim() === '' ? '请填写主环境名称。' : null,
      prepullCommand: validCommand(form.prepullCommand) ? null : '请填写主镜像的预拉取命令。',
      containerAccess: validRuntimeContainerAccess(form.containerAccess)
        ? null
        : '请检查主环境的数据域与临时目录。',
      volumes: form.volumes.every(
        (volume) =>
          volume.name.trim() !== '' &&
          volume.mountPath.trim().startsWith('/') &&
          volume.studentAccess !== '' &&
          volume.persistence !== '' &&
          volume.snapshotScope !== '' &&
          (volume.persistence !== 'object_storage_code' || volume.name.trim() === 'workspace') &&
          (volume.persistence !== 'snapshot' || volume.snapshotScope !== 'never')
      )
        ? null
        : '请补齐卷域名称、绝对路径和保存选项。代码归档仅用于工作区；快照保留须选择纳入快照。',
      ports:
        form.ports.length > 0 &&
        form.ports.every(
          (port) =>
            port.name.trim() !== '' &&
            Number(port.containerPort) > 0 &&
            Number(port.servicePort) > 0
        )
          ? null
          : '请完整填写每个端口的名称、容器端口和服务端口。',
      sidecars:
        form.sidecars.every(
          (sidecar) =>
            sidecar.name.trim() !== '' &&
            sidecar.imageUrl.trim() !== '' &&
            validRuntimeContainerAccess(sidecar.access) &&
            validCommand(sidecar.prepullCommand)
        )
          ? null
          : '请填写附加组件的名称、镜像和预拉取命令，并检查访问权限。',
      pluginRef:
        Number(adapterLevel) === RuntimeAdapterLevel.PLUGIN && capabilityKey === ''
          ? '请输入已注册的链能力插件名称。'
          : null,
      capabilities:
        ((!needsCapabilityCommands || capabilityKeys.some((key) => key !== 'reset' && hasCapabilityInput(form.capabilities[key]))) &&
          (!(form.resetStrategy === 'recreate_runtime' || hasCapabilityInput(form.capabilities.reset)) || validCommand(form.capabilities.query.command)) &&
          capabilityKeys.every((key) => {
            if (key === 'reset' && form.resetStrategy === 'recreate_runtime') return true
            const item = form.capabilities[key]
            return !hasCapabilityInput(item) || (validCommand(item.command) &&
              EXEC_TARGET_PATTERN.test(item.execTarget.trim()) && Number.isInteger(Number(item.timeout)) && Number(item.timeout) >= 0)
          }))
          ? null
          : '请补齐已声明动作的命令、目标和超时。标准运行时至少需要一个动作，启用重置时还需要查询。',
      protocolSelftest:
        Number(adapterLevel) !== RuntimeAdapterLevel.HOSTED || validCommand(form.protocolSelftest)
          ? null
          : '一级运行时必须声明真实访问本地 RPC、peer 或 REST 服务的协议自检命令。',
    }
    return next
  })

  const submit = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!validateSubmit()) return
    setFormError(undefined)
    setSubmitting(true)
    try {
      const selectedLevel = Number(adapterLevel)
      const adapterSpec = buildAdapterSpec(form, selectedLevel)
      const executionUnedited =
        runtime && selectedLevel === runtime.adapter_level &&
        JSON.stringify(adapterSpec) === JSON.stringify(buildAdapterSpec(initialForm, runtime.adapter_level))
      const payload: SandboxRuntimeRequest = {
        code: code.trim(),
        name: name.trim(),
        eco: eco.trim(),
        adapter_level: Number(adapterLevel) as RuntimeAdapterLevel,
        adapter_spec: executionUnedited ? initialForm.baseSpec : adapterSpec,
        capability_impl: capabilityImpl.trim(),
        plugin_ref: pluginRef.trim(),
        status: Number(status) === 0 ? undefined : (Number(status) as RuntimeStatus),
      }
      if (editing) await api.sandbox.updateRuntime(runtime.id, payload)
      else await api.sandbox.registerRuntime(payload)
      toast.success(editing ? '运行时配置已更新' : '运行时已登记')
      onSaved()
    } catch (error) {
      setFormError(userFacingErrorMessage(error, '保存没有成功，请检查声明后重试。'))
    } finally {
      setSubmitting(false)
    }
  }

  const levelHint = ADAPTER_LEVELS.find((item) => item.value === adapterLevel)?.hint
  return (
    <Dialog open onOpenChange={(open) => !open && !submitting && onClose()}>
      <DialogContent variant="right" size="wide">
        <DialogHeader>
          <DialogTitle>{editing ? `修改运行时配置 · ${runtime.name}` : '登记链运行时'}</DialogTitle>
          <DialogDescription>
            登记后进入接入中:还要在详情里登记镜像版本并通过自检,才会开放给学校。修改影响启动方式的配置后需要重新自检。
          </DialogDescription>
        </DialogHeader>
        <form ref={validationRef} onSubmit={submit} noValidate className="flex min-h-0 flex-1 flex-col">
          <DialogBody className="flex flex-col gap-4">
            <div className="grid gap-4 sm:grid-cols-2">
              <FormField
                label="运行时短名"
                htmlFor={`${fieldId}-code`}
                required
                error={errors.code}
              >
                <Input
                  id={`${fieldId}-code`}
                  value={code}
                  disabled={editing}
                  onChange={(event) => setCode(event.target.value)}
                />
              </FormField>
              <FormField
                label="运行时名称"
                htmlFor={`${fieldId}-name`}
                required
                error={errors.name}
              >
                <Input
                  id={`${fieldId}-name`}
                  value={name}
                  onChange={(event) => setName(event.target.value)}
                />
              </FormField>
              <FormField label="所属生态" htmlFor={`${fieldId}-eco`} required error={errors.eco}>
                <Input
                  id={`${fieldId}-eco`}
                  value={eco}
                  onChange={(event) => setEco(event.target.value)}
                />
              </FormField>
              <FormField label="适配层级" htmlFor={`${fieldId}-level`} required helper={levelHint}>
                <Select
                  id={`${fieldId}-level`}
                  options={ADAPTER_LEVELS.map((item) => ({ value: item.value, label: item.label }))}
                  value={adapterLevel}
                  onValueChange={setAdapterLevel}
                />
              </FormField>
              <FormField label="链能力实现名称" htmlFor={`${fieldId}-impl`}>
                <Input
                  id={`${fieldId}-impl`}
                  value={capabilityImpl}
                  onChange={(event) => setCapabilityImpl(event.target.value)}
                />
              </FormField>
              <FormField
                label="链能力插件名称"
                htmlFor={`${fieldId}-plugin`}
                error={errors.pluginRef}
              >
                <Input
                  id={`${fieldId}-plugin`}
                  value={pluginRef}
                  onChange={(event) => setPluginRef(event.target.value)}
                />
              </FormField>
            </div>
            <FormField group
              label="登记状态"
              required
              helper={
                runtime?.status === RuntimeStatus.AVAILABLE
                  ? '不改执行配置会保持可用；执行配置变化后必须重新自检。'
                  : '可用由自检通过后自动写入。'
              }
            >
              <SegmentedControl
                aria-label="登记状态"
                options={
                  runtime?.status === RuntimeStatus.AVAILABLE
                    ? [
                        { value: '0', label: '保持可用' },
                        {
                          value: String(RuntimeStatus.DISABLED),
                          label: runtimeStatusLabel(RuntimeStatus.DISABLED),
                        },
                      ]
                    : SUBMITTABLE_STATUSES.map((item) => ({
                        value: String(item),
                        label: runtimeStatusLabel(item),
                      }))
                }
                value={status}
                onValueChange={setStatus}
              />
            </FormField>
            <RuntimeFormGroup
              title="主环境"
              invalid={Boolean(
                errors.workspaceDir || errors.container || errors.prepullCommand || errors.containerAccess || errors.ports
              )}
              defaultOpen
            >
              <div className="grid gap-3 sm:grid-cols-2">
                <FormField label="工作区目录" error={errors.workspaceDir}>
                  <Input
                    value={form.workspaceDir}
                    onChange={(event) => updateForm('workspaceDir', event.target.value)}
                  />
                </FormField>
                <FormField label="容器名称" error={errors.container}>
                  <Input
                    value={form.containerName}
                    onChange={(event) => updateForm('containerName', event.target.value)}
                  />
                </FormField>
              </div>
              <RuntimeContainerAccessFields
                label="主环境"
                value={form.containerAccess}
                onChange={(value) => updateForm('containerAccess', value)}
              />
              {errors.containerAccess ? (
                <Callout tone="danger" tabIndex={-1}>{errors.containerAccess}</Callout>
              ) : null}
              <CommandArgvFields
                label="主镜像预拉取命令"
                value={form.prepullCommand}
                onChange={(value) => updateForm('prepullCommand', value)}
                error={errors.prepullCommand}
                required
              />
              <PortEditor
                ports={form.ports}
                error={errors.ports}
                onChange={(ports) => updateForm('ports', ports)}
              />
            </RuntimeFormGroup>
            {Number(adapterLevel) === RuntimeAdapterLevel.HOSTED ? (
              <RuntimeFormGroup title="基础协议自检" invalid={Boolean(errors.protocolSelftest)}>
                <p className="text-sm text-ink-sub">
                  环境启动并通过 Kubernetes 就绪等待后，在运行时主容器中执行。命令必须实际调用本地 RPC、peer 或 REST 接口并验证响应；版本、进程存活或端口连通不能替代协议验证。
                </p>
                <CommandArgvFields
                  label="运行时协议自检命令"
                  value={form.protocolSelftest}
                  onChange={(value) => updateForm('protocolSelftest', value)}
                  error={errors.protocolSelftest}
                  required
                />
              </RuntimeFormGroup>
            ) : null}
            <RuntimeFormGroup title="附加组件" invalid={Boolean(errors.sidecars)}>
              <SidecarEditor
                sidecars={form.sidecars}
                error={errors.sidecars}
                onChange={(sidecars) => updateForm('sidecars', sidecars)}
              />
            </RuntimeFormGroup>
            <RuntimeFormGroup title="标准链能力命令" invalid={Boolean(errors.capabilities)}>
              <FormField label="重置方式" htmlFor={`${fieldId}-reset-strategy`}>
                <Select
                  id={`${fieldId}-reset-strategy`}
                  value={form.resetStrategy || 'command'}
                  options={[
                    { value: 'command', label: '可选原生重置命令' },
                    { value: 'recreate_runtime', label: '重建运行环境' },
                  ]}
                  onValueChange={(value) =>
                    updateForm('resetStrategy', value === 'command' ? '' : value)
                  }
                />
              </FormField>
              <div className="grid gap-3 sm:grid-cols-2">
                {(['deploy', 'tx', 'query', 'reset'] as const).map((key) =>
                  key === 'reset' && form.resetStrategy === 'recreate_runtime' ? null : (
                    <fieldset
                      key={key}
                      className="grid gap-2"
                      aria-describedby={
                        errors.capabilities ? `${fieldId}-capability-error` : undefined
                      }
                      aria-invalid={errors.capabilities ? true : undefined}
                    >
                      <legend className="text-sm font-medium text-ink">
                        {key === 'deploy'
                          ? '部署能力'
                          : key === 'tx'
                            ? '交易能力'
                            : key === 'query'
                              ? '查询能力'
                              : '重置能力'}
                      </legend>
                      <FormField label="链能力执行目标" htmlFor={`${fieldId}-${key}-target`}>
                        <Input
                          id={`${fieldId}-${key}-target`}
                          value={form.capabilities[key].execTarget}
                          onChange={(event) =>
                            updateCapability(key, 'execTarget', event.target.value)
                          }
                        />
                      </FormField>
                      <CommandArgvFields
                        label="命令参数"
                        value={form.capabilities[key].command}
                        onChange={(value) => updateCapability(key, 'command', value)}
                      />
                      <FormField label="超时秒数" helper="留空或填 0 时使用平台默认时限。">
                        <Input
                          type="number"
                          min={0}
                          value={form.capabilities[key].timeout}
                          onChange={(event) => updateCapability(key, 'timeout', event.target.value)}
                        />
                      </FormField>
                    </fieldset>
                  )
                )}
              </div>
              {errors.capabilities ? (
                <p id={`${fieldId}-capability-error`} role="alert" className="text-xs text-danger">
                  {errors.capabilities}
                </p>
              ) : null}
            </RuntimeFormGroup>
            <RuntimeFormGroup title="数据卷域" invalid={Boolean(errors.volumes)}>
              <VolumeEditor
                volumes={form.volumes}
                onChange={(volumes) => updateForm('volumes', volumes)}
              />
              {errors.volumes ? <Callout tone="danger" tabIndex={-1}>{errors.volumes}</Callout> : null}
            </RuntimeFormGroup>
            {formError ? <Callout tone="danger">{formError}</Callout> : null}
          </DialogBody>
          <DialogFooter>
            <Button type="button" variant="outline" disabled={submitting} onClick={onClose}>
              取消
            </Button>
            <Button type="submit" variant="primary" loading={submitting}>
              {editing ? '保存配置' : '登记运行时'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

const CODE_PATTERN = /^[a-z0-9][a-z0-9-]{1,62}[a-z0-9]$/
const EXEC_TARGET_PATTERN = /^[a-z0-9][a-z0-9-]*\/[a-z0-9][a-z0-9-]*$/

function PortEditor({
  ports,
  error,
  onChange,
}: {
  ports: PortState[]
  error?: string | null
  onChange: (ports: PortState[]) => void
}) {
  const errorId = 'runtime-ports-error'

  return (
    <fieldset
      className="flex flex-col gap-2"
      aria-describedby={error ? errorId : undefined}
      aria-invalid={error ? true : undefined}
    >
      <legend className="sr-only">对外端口</legend>
      <div className="flex items-center justify-between">
        <span className="text-xs text-muted">对外端口</span>
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={() =>
            onChange([
              ...ports,
              {
                clientId: crypto.randomUUID(),
                name: '',
                containerPort: '',
                servicePort: '',
                protocol: 'TCP',
              },
            ])
          }
        >
          添加端口
        </Button>
      </div>
      {ports.map((port, index) => (
        <div key={port.clientId} className="grid gap-2 sm:grid-cols-5">
          <Input
            aria-label="端口名称"
            value={port.name}
            placeholder="rpc"
            onChange={(event) =>
              onChange(
                ports.map((item, i) => (i === index ? { ...item, name: event.target.value } : item))
              )
            }
          />
          <Input
            aria-label="容器端口"
            type="number"
            value={port.containerPort}
            placeholder="8545"
            onChange={(event) =>
              onChange(
                ports.map((item, i) =>
                  i === index ? { ...item, containerPort: event.target.value } : item
                )
              )
            }
          />
          <Input
            aria-label="服务端口"
            type="number"
            value={port.servicePort}
            placeholder="8545"
            onChange={(event) =>
              onChange(
                ports.map((item, i) =>
                  i === index ? { ...item, servicePort: event.target.value } : item
                )
              )
            }
          />
          <Input
            aria-label="协议"
            value={port.protocol}
            onChange={(event) =>
              onChange(
                ports.map((item, i) =>
                  i === index ? { ...item, protocol: event.target.value } : item
                )
              )
            }
          />
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={() => onChange(ports.filter((_, i) => i !== index))}
          >
            移除
          </Button>
        </div>
      ))}
      {error ? (
        <p id={errorId} role="alert" className="text-xs text-danger">
          {error}
        </p>
      ) : null}
    </fieldset>
  )
}

function SidecarEditor({
  sidecars,
  error,
  onChange,
}: {
  sidecars: SidecarState[]
  error?: string | null
  onChange: (sidecars: SidecarState[]) => void
}) {
  const errorId = 'runtime-sidecars-error'

  return (
    <fieldset
      className="flex flex-col gap-2"
      aria-describedby={error ? errorId : undefined}
      aria-invalid={error ? true : undefined}
    >
      <legend className="sr-only">附加组件</legend>
      <div className="flex justify-end">
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={() =>
            onChange([
              ...sidecars,
              {
                clientId: crypto.randomUUID(),
                name: '',
                imageUrl: '',
                prepullCommand: [''],
                command: [],
                access: readRuntimeContainerAccess({}),
              },
            ])
          }
        >
          添加组件
        </Button>
      </div>
      {sidecars.map((sidecar, index) => (
        <div key={sidecar.clientId} className="flex flex-col gap-3">
          <Input
            aria-label="组件名称"
            value={sidecar.name}
            placeholder="节点服务"
            onChange={(event) =>
              onChange(
                sidecars.map((item, i) =>
                  i === index ? { ...item, name: event.target.value } : item
                )
              )
            }
          />
          <CommandArgvFields
            label="启动命令"
            value={sidecar.command}
            onChange={(command) =>
              onChange(sidecars.map((item, i) => (i === index ? { ...item, command } : item)))
            }
          />
          <RuntimeContainerAccessFields
            label={sidecar.name || `组件 ${index + 1}`}
            value={sidecar.access}
            onChange={(access) =>
              onChange(sidecars.map((item, i) => (i === index ? { ...item, access } : item)))
            }
          />
          <CommandArgvFields
            label="预拉取命令"
            value={sidecar.prepullCommand}
            onChange={(prepullCommand) =>
              onChange(
                sidecars.map((item, i) => (i === index ? { ...item, prepullCommand } : item))
              )
            }
          />
          <Input
            aria-label="组件镜像"
            value={sidecar.imageUrl}
            placeholder="镜像地址"
            onChange={(event) =>
              onChange(
                sidecars.map((item, i) =>
                  i === index ? { ...item, imageUrl: event.target.value } : item
                )
              )
            }
          />
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={() => onChange(sidecars.filter((_, i) => i !== index))}
          >
            移除
          </Button>
        </div>
      ))}
      {error ? (
        <p id={errorId} role="alert" className="text-xs text-danger">
          {error}
        </p>
      ) : null}
    </fieldset>
  )
}

function VolumeEditor({
  volumes,
  onChange,
}: {
  volumes: VolumeState[]
  onChange: (volumes: VolumeState[]) => void
}) {
  const updateVolume = (clientId: string, patch: Partial<VolumeState>) =>
    onChange(
      volumes.map((volume) => (volume.clientId === clientId ? { ...volume, ...patch } : volume))
    )

  return (
    <fieldset className="flex flex-col gap-2">
      <legend className="sr-only">数据卷域</legend>
      <div className="flex justify-end">
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={() =>
            onChange([
              ...volumes,
              {
                clientId: crypto.randomUUID(),
                name: '',
                mountPath: '',
                studentAccess: '',
                persistence: '',
                snapshotScope: '',
              },
            ])
          }
        >
          添加卷域
        </Button>
      </div>
      {volumes.map((volume) => (
        <div key={volume.clientId} className="grid gap-2 sm:grid-cols-2">
          <Input
            aria-label="卷域名称"
            value={volume.name}
            placeholder="workspace"
            onChange={(event) => updateVolume(volume.clientId, { name: event.target.value })}
          />
          <Input
            aria-label="挂载路径"
            value={volume.mountPath}
            placeholder="/workspace"
            onChange={(event) => updateVolume(volume.clientId, { mountPath: event.target.value })}
          />
          <Select
            aria-label="学生访问权限"
            value={volume.studentAccess}
            placeholder="选择学生访问权限"
            options={[
              { value: 'none', label: '不可访问' },
              { value: 'read_only', label: '只读' },
              { value: 'read_write', label: '可读写' },
            ]}
            onValueChange={(studentAccess) => updateVolume(volume.clientId, { studentAccess })}
          />
          <Select
            aria-label="持久化策略"
            value={volume.persistence}
            placeholder="选择持久化策略"
            options={[
              {
                value: 'object_storage_code',
                label: '工作区代码归档',
                disabled: volume.name.trim() !== 'workspace',
              },
              { value: 'ephemeral', label: '临时数据' },
              { value: 'snapshot', label: '快照保留' },
            ]}
            onValueChange={(persistence) => updateVolume(volume.clientId, { persistence })}
          />
          <Select
            aria-label="快照范围"
            value={volume.snapshotScope}
            placeholder="选择快照范围"
            options={[
              { value: 'never', label: '不纳入快照', disabled: volume.persistence === 'snapshot' },
              { value: 'always', label: '始终纳入' },
              { value: 'snapshot_enabled', label: '开启快照时纳入' },
            ]}
            onValueChange={(snapshotScope) => updateVolume(volume.clientId, { snapshotScope })}
          />
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={() => onChange(volumes.filter((item) => item.clientId !== volume.clientId))}
          >
            移除卷域
          </Button>
        </div>
      ))}
    </fieldset>
  )
}
