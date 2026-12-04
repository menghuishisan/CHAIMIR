import type { CompositionChainStep, SandboxOrchestrationCatalog } from '@chaimir/api-client'
import type { RuntimeDeclaration } from './composition'

type RuntimeActions = Pick<SandboxOrchestrationCatalog['runtimes'][number], 'code' | 'images' | 'chain_operations' | 'can_reset_for_init'>

/** 初始化步骤只能引用名称唯一、版本仍在目录中的实例。 */
export function initializationTargets(instances: RuntimeDeclaration[], catalog: readonly RuntimeActions[]) {
  return instances.flatMap(({ instanceCode, runtimeCode, imageVersion }) => {
    if (!instanceCode || instanceCode !== instanceCode.trim() || instances.filter((item) => item.instanceCode === instanceCode).length !== 1) return []
    const runtime = catalog.find((item) => item.code === runtimeCode)
    if (!runtime?.images.some((image) => image.version === imageVersion)) return []
    const operations: CompositionChainStep['op'][] = runtime.chain_operations.map((op) => op === 'transaction' ? 'tx' : op)
    if (runtime.can_reset_for_init) operations.push('reset')
    return operations.length ? [{ instance: instanceCode, operations }] : []
  })
}
