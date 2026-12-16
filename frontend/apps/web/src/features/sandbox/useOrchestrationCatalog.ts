import { sandboxChainOperationLabel } from '../../utils/labels/sandbox'
import { api } from '../../app/api'
import { useAsyncResource } from '../../hooks'

/** 目录由服务端筛选；完整组合与预拉取证明仍由 M2 校验。 */
export function useOrchestrationCatalog(refreshKey?: unknown) {
  const resource = useAsyncResource(
    () => api.sandbox.getOrchestrationCatalog(),
    [],
    undefined,
    refreshKey
  )
  const runtimes = resource.data?.runtimes ?? []
  const versions = (code: string) => resource.status === 'success'
    ? runtimes.find((runtime) => runtime.code === code)?.images ?? []
    : undefined

  return {
    resource,
    versions,
    runtimeOptions: runtimes.map((runtime) => ({
      value: runtime.code,
      label: [runtime.name, runtime.code, ...runtime.chain_operations.map(sandboxChainOperationLabel)].join(' · '),
    })),
    tools: resource.data?.tools ?? [],
    infra: resource.data?.infra ?? [],
    imageOptions: (runtimeCode: string) =>
      (versions(runtimeCode) ?? []).map((image) => ({
        value: image.version,
        label: image.version,
      })),
  }
}
