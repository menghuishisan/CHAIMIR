// 实验编排向导:实验阶段步(第 3 步)。
//
// 阶段把实验拆成有先后的几段:每段启用哪些组件、进入条件是什么、以及参数如何从
// 上一段的检查点结果流到下一段(param_bindings)。
// 阶段号由列表顺序决定,不让教师手填 —— 顺序即语义。

import { useCallback, useMemo, useState } from 'react'
import { ArrowDown, ArrowUp, Layers, Plus, Trash2 } from 'lucide-react'
import type { ParamBinding, StageConfig, UnlockCondition } from '@chaimir/api-client'
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  Checkbox,
  Empty,
  FormField,
  IconButton,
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
  Textarea,
} from '@chaimir/ui'
import type { ExperimentDraft } from './wizard-state'
import { useFormValidation } from '../../../../hooks/useFormValidation'

export interface WizardStagesStepProps {
  draft: ExperimentDraft
  errors: Record<string, string | null>
  onChange: (patch: Partial<ExperimentDraft>) => void
}

/**
 * WizardStagesStep 管理实验阶段。
 * 不分阶段也是合法配置:此时全部组件在同一个环境内同时可用。
 */
export function WizardStagesStep({ draft, errors, onChange }: WizardStagesStepProps) {
  const [modal, setModal] = useState<{ index?: number } | undefined>()

  /** writeStages 写回阶段列表并按顺序重排阶段号:顺序即语义,不留空号。 */
  const writeStages = useCallback(
    (stages: StageConfig[]) => {
      onChange({
        components: {
          ...draft.components,
          stages: stages.map((stage, index) => ({ ...stage, stage: index + 1 })),
        },
      })
    },
    [draft.components, onChange]
  )

  const move = useCallback(
    (index: number, delta: number) => {
      const target = index + delta
      if (target < 0 || target >= draft.components.stages.length) return
      const next = [...draft.components.stages]
      const [moved] = next.splice(index, 1)
      next.splice(target, 0, moved)
      writeStages(next)
    },
    [draft.components.stages, writeStages]
  )

  return (
    <div className="flex flex-col gap-4">
      {errors.stages ? <Callout tone="danger" tabIndex={-1}>{errors.stages}</Callout> : null}

      <Card>
        <CardHeader
          title="实验阶段"
          description="按顺序推进实验,每个环境与场景分配给一个阶段,再设置各阶段的进入条件。"
          actions={
            <Button variant="outline" size="sm" leftIcon={Plus} onClick={() => setModal({})}>
              添加阶段
            </Button>
          }
        />
        <CardBody>
          {draft.components.stages.length === 0 ? (
            <Empty
              icon={Layers}
              title="不分阶段"
              description="不分阶段时,配置的全部环境与场景在实验开始就一起可用。需要循序推进时再添加阶段。"
              action={
                <Button variant="outline" size="sm" leftIcon={Plus} onClick={() => setModal({})}>
                  添加阶段
                </Button>
              }
            />
          ) : (
            <div className="flex flex-col gap-2">
              {draft.components.stages.map((stage, index) => (
                <div key={stage.stage} className="flex flex-col gap-2 rounded-md bg-surface-hover p-3">
                  <div className="flex flex-wrap items-start justify-between gap-3">
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-2">
                        <Badge tone="jade">第 {index + 1} 阶段</Badge>
                        <span className="min-w-0 truncate text-base text-ink">{stage.title}</span>
                      </div>
                      {stage.description ? (
                        <p className="mt-1 line-clamp-2 text-xs text-ink-sub">
                          {stage.description}
                        </p>
                      ) : null}
                      <div className="mt-1.5 flex flex-wrap items-center gap-1.5">
                        {(stage.components.envs ?? []).map((envId, envIndex) => (
                          <Badge key={envId} tone="neutral">
                            代码环境 {envIndex + 1}
                          </Badge>
                        ))}
                        {(stage.components.sims ?? []).map((simId, simIndex) => (
                          <Badge key={simId} tone="neutral">
                            仿真场景 {simIndex + 1}
                          </Badge>
                        ))}
                        <Badge tone={stage.unlock_condition ? 'info' : 'neutral'}>
                          {unlockSummary(stage.unlock_condition)}
                        </Badge>
                        {(stage.param_bindings?.length ?? 0) > 0 ? (
                          <Badge tone="info">参数传递 {stage.param_bindings?.length}</Badge>
                        ) : null}
                      </div>
                    </div>
                    <div className="flex items-center gap-1">
                      <IconButton
                        variant="ghost"
                        size="sm"
                        icon={ArrowUp}
                        aria-label={`把第 ${index + 1} 阶段往前移`}
                        disabled={index === 0}
                        onClick={() => move(index, -1)}
                      />
                      <IconButton
                        variant="ghost"
                        size="sm"
                        icon={ArrowDown}
                        aria-label={`把第 ${index + 1} 阶段往后移`}
                        disabled={index === draft.components.stages.length - 1}
                        onClick={() => move(index, 1)}
                      />
                      <Button variant="ghost" size="sm" onClick={() => setModal({ index })}>
                        编辑
                      </Button>
                      <IconButton
                        variant="ghost"
                        size="sm"
                        icon={Trash2}
                        aria-label={`删除第 ${index + 1} 阶段`}
                        onClick={() =>
                          writeStages(draft.components.stages.filter((_, i) => i !== index))
                        }
                      />
                    </div>
                  </div>
                </div>
              ))}
            </div>
          )}
        </CardBody>
      </Card>

      {modal ? (
        <StageFormModal
          stage={modal.index !== undefined ? draft.components.stages[modal.index] : undefined}
          stageNumber={
            modal.index !== undefined ? modal.index + 1 : draft.components.stages.length + 1
          }
          draft={draft}
          onClose={() => setModal(undefined)}
          onSave={(stage) => {
            const stages =
              modal.index !== undefined
                ? draft.components.stages.map((item, i) => (i === modal.index ? stage : item))
                : [...draft.components.stages, stage]
            writeStages(stages)
            setModal(undefined)
          }}
        />
      ) : null}
    </div>
  )
}

/** unlockSummary 用一句话说明阶段的进入条件。 */
function unlockSummary(condition: UnlockCondition | undefined): string {
  if (!condition) return '直接进入'
  if (condition.type === 'manual') return '由老师开放'
  return condition.min_score ? `检查点达到 ${condition.min_score} 分后进入` : '通过指定检查点后进入'
}

interface StageFormModalProps {
  stage?: StageConfig
  stageNumber: number
  draft: ExperimentDraft
  onClose: () => void
  onSave: (stage: StageConfig) => void
}

type ParamBindingDraft = ParamBinding & { constantValueText: string }

/** paramBindingDraft 从持久化 JSON 值生成编辑文本,确保数字和字符串不会混淆。 */
function paramBindingDraft(binding: ParamBinding): ParamBindingDraft {
  return {
    ...binding,
    constantValueText:
      binding.constant_value === undefined ? '' : (JSON.stringify(binding.constant_value) ?? ''),
  }
}

/**
 * StageFormModal 配置单个阶段:启用组件、进入条件与参数传递。
 */
function StageFormModal({ stage, stageNumber, draft, onClose, onSave }: StageFormModalProps) {
  const editing = stage !== undefined
  const [title, setTitle] = useState(stage?.title ?? '')
  const [description, setDescription] = useState(stage?.description ?? '')
  const [envIds, setEnvIds] = useState<string[]>(stage?.components.envs ?? [])
  const [simIds, setSimIds] = useState<string[]>(stage?.components.sims ?? [])
  const [unlockType, setUnlockType] = useState<'none' | 'checkpoint' | 'manual'>(
    stage?.unlock_condition ? stage.unlock_condition.type : 'none'
  )
  const [unlockCheckpoint, setUnlockCheckpoint] = useState(
    stage?.unlock_condition?.checkpoint_id ?? ''
  )
  const [minScore, setMinScore] = useState(String(stage?.unlock_condition?.min_score ?? ''))
  const [bindings, setBindings] = useState<ParamBindingDraft[]>(() =>
    (stage?.param_bindings ?? []).map(paramBindingDraft)
  )
  const occupied = useMemo(() => {
    const others = draft.components.stages.filter((item) => item.stage !== stage?.stage)
    return {
      envs: new Set(others.flatMap((item) => item.components.envs ?? [])),
      sims: new Set(others.flatMap((item) => item.components.sims ?? [])),
    }
  }, [draft.components.stages, stage?.stage])

  // 固定值只解析一次,校验与保存消费同一结果,保留数字、布尔值等JSON类型。
  const parsedBindings = useMemo(() => {
    const value: ParamBinding[] = []
    for (let index = 0; index < bindings.length; index += 1) {
      const { constantValueText, ...binding } = bindings[index]
      if (!simIds.includes(binding.target_component)) {
        return { value, error: `第 ${index + 1} 条参数传递的目标必须是本阶段已启用的仿真场景` }
      }
      if (binding.source_type === 'constant') {
        if (constantValueText.trim() === '') {
          return { value, error: `第 ${index + 1} 条参数传递请填写固定值` }
        }
        try {
          value.push({
            ...binding,
            constant_value: JSON.parse(constantValueText) as unknown,
          })
        } catch {
          return { value, error: `第 ${index + 1} 条固定值格式不正确,请按示例补全` }
        }
      } else {
        value.push(binding)
      }
    }
    return { value, error: null }
  }, [bindings, simIds])

  const { errors, validate, validateSubmit, validationRef } = useFormValidation(() => ({
    title: title.trim() ? null : '请输入阶段名称',
    components: envIds.length === 0 && simIds.length === 0
      ? '请至少启用一个环境或场景,否则这个阶段没有内容'
      : envIds.some((id) => occupied.envs.has(id)) || simIds.some((id) => occupied.sims.has(id))
        ? '每个环境与场景只能分配给一个阶段,请先从其他阶段移除' : null,
    checkpoint: unlockType === 'checkpoint' && unlockCheckpoint === '' ? '请选择作为进入条件的检查点' : null,
    minScore: unlockType === 'checkpoint' && minScore.trim() !== '' && (!Number.isFinite(Number(minScore)) || Number(minScore) < 0)
      ? '最低得分需要填写不小于 0 的数字' : null,
    bindings: parsedBindings.error,
  }))

  const submit = useCallback(() => {
    if (!validateSubmit()) return

    const unlock: UnlockCondition | undefined =
      unlockType === 'none'
        ? undefined
        : unlockType === 'manual'
          ? { type: 'manual' }
          : {
              type: 'checkpoint',
              checkpoint_id: unlockCheckpoint,
              min_score: minScore.trim() === '' ? undefined : Number(minScore),
            }

    onSave({
      stage: stageNumber,
      title: title.trim(),
      description: description.trim() === '' ? undefined : description.trim(),
      components: { envs: envIds, sims: simIds },
      unlock_condition: unlock,
      param_bindings: parsedBindings.value.length > 0 ? parsedBindings.value : undefined,
    })
  }, [
    description,
    envIds,
    minScore,
    onSave,
    parsedBindings.value,
    simIds,
    stageNumber,
    title,
    unlockCheckpoint,
    unlockType,
    validateSubmit,
  ])

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent size="xl">
        <DialogHeader>
          <DialogTitle>
            {editing ? `编辑第 ${stageNumber} 阶段` : `添加第 ${stageNumber} 阶段`}
          </DialogTitle>
          <DialogDescription>
            选择这个阶段启用哪些组件、什么条件下解锁,以及是否把上一阶段的判分结果作为参数传入。
          </DialogDescription>
        </DialogHeader>
        <DialogBody ref={validationRef} className="flex flex-col gap-4">
          <FormField label="阶段名称" htmlFor="stage-title" required error={errors.title}>
            <Input
              id="stage-title"
              value={title}
              onBlur={() => validate(['title'])}
              onChange={(event) => setTitle(event.target.value)}
            />
          </FormField>

          <FormField
            label="阶段说明"
            htmlFor="stage-description"
            helper="学生在工作台左栏看到的本阶段目标"
          >
            <Textarea
              id="stage-description"
              value={description}
              rows={3}
              onChange={(event) => setDescription(event.target.value)}
            />
          </FormField>

          {errors.components ? <Callout tone="danger" tabIndex={-1}>{errors.components}</Callout> : null}
          <FormField group label="启用的代码环境" helper="不勾选表示这个阶段不用代码环境">
            {draft.components.envs.length === 0 ? (
              <Callout tone="info">上一步还没有配置代码环境。</Callout>
            ) : (
              <div className="flex flex-col gap-2">
                {draft.components.envs.map((env, index) => (
                  <Checkbox
                    key={env.id}
                    checked={envIds.includes(env.id)}
                    disabled={occupied.envs.has(env.id)}
                    label={`代码环境 ${index + 1} · ${env.runtimes.map((runtime) => runtime.runtime_code).join(' / ')}${occupied.envs.has(env.id) ? '（已用于其他阶段）' : ''}`}
                    onCheckedChange={(checked) =>
                      setEnvIds((current) =>
                        checked === true
                          ? [...current, env.id]
                          : current.filter((id) => id !== env.id)
                      )
                    }
                  />
                ))}
              </div>
            )}
          </FormField>

          <FormField group label="启用的仿真场景" helper="不勾选表示这个阶段不用仿真">
            {draft.components.sims.length === 0 ? (
              <Callout tone="info">上一步还没有配置仿真场景。</Callout>
            ) : (
              <div className="flex flex-col gap-2">
                {draft.components.sims.map((sim, index) => (
                  <Checkbox
                    key={sim.id}
                    checked={simIds.includes(sim.id)}
                    disabled={occupied.sims.has(sim.id)}
                    label={`仿真场景 ${index + 1} · ${sim.package_code}${occupied.sims.has(sim.id) ? '（已用于其他阶段）' : ''}`}
                    onCheckedChange={(checked) =>
                      setSimIds((current) =>
                        checked === true
                          ? [...current, sim.id]
                          : current.filter((id) => id !== sim.id)
                      )
                    }
                  />
                ))}
              </div>
            )}
          </FormField>

          <FormField group label="进入条件" required>
            <SegmentedControl
              aria-label="阶段进入条件"
              options={[
                { value: 'none', label: '直接进入' },
                { value: 'checkpoint', label: '通过检查点后' },
                { value: 'manual', label: '由老师开放' },
              ]}
              value={unlockType}
              onValueChange={(value) => setUnlockType(value as 'none' | 'checkpoint' | 'manual')}
            />
          </FormField>

          {unlockType === 'checkpoint' ? (
            <div className="grid gap-4 rounded-md bg-surface-hover p-4 sm:grid-cols-2">
              {draft.components.checkpoints.length === 0 ? (
                <FormField group label="作为条件的检查点" required error={errors.checkpoint}>
                  <Callout tone="warning">
                    还没有检查点。请先完成第 4 步的检查点配置,再回来设置进入条件。
                  </Callout>
                </FormField>
              ) : (
                <FormField label="作为条件的检查点" htmlFor="stage-unlock-checkpoint" required error={errors.checkpoint}>
                  <Select
                    id="stage-unlock-checkpoint"
                    options={draft.components.checkpoints.map((checkpoint, index) => ({
                      value: checkpoint.id,
                      label: `检查点 ${index + 1} · ${checkpoint.score} 分`,
                    }))}
                    value={unlockCheckpoint}
                    onBlur={() => validate(['checkpoint'])}
                    placeholder="选择检查点"
                    onValueChange={setUnlockCheckpoint}
                  />
                </FormField>
              )}
              <FormField
                label="最低得分"
                htmlFor="stage-unlock-score"
                helper="留空表示通过即可,不要求分数"
                error={errors.minScore}
              >
                <Input
                  id="stage-unlock-score"
                  type="number"
                  min="0"
                  value={minScore}
                  onBlur={() => validate(['minScore'])}
                  onChange={(event) => setMinScore(event.target.value)}
                />
              </FormField>
            </div>
          ) : null}

          <ParamBindingsEditor
            draft={draft}
            bindings={bindings}
            simIds={simIds}
            onChange={setBindings}
          />

          {errors.bindings ? <Callout tone="danger" tabIndex={-1}>{errors.bindings}</Callout> : null}
        </DialogBody>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            取消
          </Button>
          <Button variant="primary" onClick={submit}>
            {editing ? '保存阶段' : '添加阶段'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

interface ParamBindingsEditorProps {
  draft: ExperimentDraft
  bindings: ParamBindingDraft[]
  simIds: string[]
  onChange: (bindings: ParamBindingDraft[]) => void
}

/**
 * ParamBindingsEditor 配置参数传递。
 * 把上一阶段检查点的判分输出接到本阶段某个组件的参数上,或直接给一个固定值 ——
 * 这让「用第一阶段部署的合约地址跑第二阶段的攻击」这类编排成为可能。
 */
function ParamBindingsEditor({ draft, bindings, simIds, onChange }: ParamBindingsEditorProps) {
  const componentOptions = draft.components.sims
    .filter((sim) => simIds.includes(sim.id))
    .map((sim) => ({
      value: sim.id,
      label: `仿真场景 ${draft.components.sims.findIndex((item) => item.id === sim.id) + 1}`,
    }))

  const update = useCallback(
    (index: number, patch: Partial<ParamBindingDraft>) => {
      onChange(bindings.map((item, i) => (i === index ? { ...item, ...patch } : item)))
    },
    [bindings, onChange]
  )

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0">
          <div className="text-sm font-medium text-ink">参数传递(可选)</div>
          <p className="text-xs text-ink-sub">
            把上一阶段检查点的结果接到本阶段组件的参数上,例如把部署得到的合约地址传给下一阶段。
          </p>
        </div>
        <Button
          type="button"
          variant="outline"
          size="sm"
          leftIcon={Plus}
          disabled={componentOptions.length === 0}
          onClick={() =>
            onChange([
              ...bindings,
              {
                target_component: componentOptions[0]?.value ?? '',
                target_param: '',
                source_type: 'checkpoint',
                source_ref: draft.components.checkpoints[0]?.id ?? '',
                source_path: '',
                constantValueText: '',
              },
            ])
          }
        >
          添加一条
        </Button>
      </div>

      {bindings.map((binding, index) => (
        <div key={index} className="flex flex-col gap-3 rounded-md bg-surface-hover p-3">
          <div className="grid gap-3 sm:grid-cols-2">
            <FormField
              label="传给哪个仿真场景"
              htmlFor={`binding-target-${index}`}
              required
              helper={componentOptions.length === 0 ? '请先在本阶段启用仿真场景，参数才能传入该场景。' : undefined}
            >
              <Select
                id={`binding-target-${index}`}
                size="sm"
                options={componentOptions}
                value={binding.target_component}
                onValueChange={(value) => update(index, { target_component: value })}
              />
            </FormField>
            <FormField
              label="配置项名称"
              htmlFor={`binding-param-${index}`}
              required
              helper="要配置的项目名称,可在仿真包或运行时文档中查阅"
            >
              <Input
                id={`binding-param-${index}`}
                value={binding.target_param}
                onChange={(event) => update(index, { target_param: event.target.value })}
              />
            </FormField>
          </div>

          <FormField group label="取值来源" required>
            <SegmentedControl
              aria-label="取值来源"
              size="sm"
              options={[
                { value: 'checkpoint', label: '检查点结果' },
                { value: 'constant', label: '固定值' },
              ]}
              value={binding.source_type}
              onValueChange={(value) =>
                update(index, { source_type: value as 'checkpoint' | 'constant' })
              }
            />
          </FormField>

          {binding.source_type === 'checkpoint' ? (
            <div className="grid gap-3 sm:grid-cols-2">
              {draft.components.checkpoints.length === 0 ? (
                <FormField group label="来源检查点" required>
                  <Callout tone="warning">还没有检查点,请先完成第 4 步。</Callout>
                </FormField>
              ) : (
                <FormField label="来源检查点" htmlFor={`binding-source-${index}`} required>
                  <Select
                    id={`binding-source-${index}`}
                    size="sm"
                    options={draft.components.checkpoints.map((checkpoint, checkpointIndex) => ({
                      value: checkpoint.id,
                      label: `检查点 ${checkpointIndex + 1}`,
                    }))}
                    value={binding.source_ref ?? ''}
                    onValueChange={(value) => update(index, { source_ref: value })}
                  />
                </FormField>
              )}
              <FormField
                label="提取哪项数据"
                htmlFor={`binding-path-${index}`}
                helper="检查点输出中的数据项名称,例如 contract_address"
              >
                <Input
                  id={`binding-path-${index}`}
                  value={binding.source_path ?? ''}
                  onChange={(event) => update(index, { source_path: event.target.value })}
                />
              </FormField>
            </div>
          ) : (
            <FormField
              label="固定值（JSON）"
              htmlFor={`binding-constant-${index}`}
              required
              helper={'按 JSON 值填写并保留类型: 120 是数字,"120" 是文本,true 是布尔值'}
            >
              <Input
                id={`binding-constant-${index}`}
                value={binding.constantValueText}
                onChange={(event) => update(index, { constantValueText: event.target.value })}
              />
            </FormField>
          )}

          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={() => onChange(bindings.filter((_, i) => i !== index))}
          >
            移除这条
          </Button>
        </div>
      ))}
    </div>
  )
}
