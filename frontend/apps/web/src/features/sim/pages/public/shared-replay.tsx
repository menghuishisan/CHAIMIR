// 匿名分享只回放平台内置包，不提供运行授权或包正文。
import { ResourceRetry } from '../../../../components/ResourceState'
import { useParams } from 'react-router'
import { Info, LoaderCircle, Lock, TriangleAlert } from 'lucide-react'
import { isBuiltinSimulationCode } from '@chaimir/sim-sdk'
import { api } from '../../../../app/api'
import { ImmersiveStatusScreen } from '../../../../layouts/immersive/ImmersiveStatusScreen'
import { useAsyncResource } from '../../../../hooks/useAsyncResource'
import { SimReplayRuntime } from '../../components/SimReplayRuntime'

/** PublicReplayPage 只读取分享剧本，不换取隔离运行授权。 */
export default function PublicReplayPage() {
  const { shareCode = '' } = useParams<{ shareCode: string }>()
  const replay = useAsyncResource(
    () => api.sim.getSharedReplay(shareCode),
    [shareCode],
    (value) => value.actions.length === 0,
  )

  if (replay.status === 'loading') {
    return <ImmersiveStatusScreen icon={LoaderCircle} spinning title="正在打开分享的推演" />
  }

  if (replay.status === 'error' || !replay.data) {
    return (
      <ImmersiveStatusScreen
        icon={TriangleAlert}
        tone="danger"
        title="暂时打不开这段推演"
        description={replay.error?.message}
        traceId={replay.error?.traceId}
        actions={
          <ResourceRetry resource={replay} variant="on-dark" />
        }
      />
    )
  }

  if (replay.status === 'empty') {
    return (
      <ImmersiveStatusScreen
        icon={Info}
        title="这段分享里没有可回放的操作"
        description="分享者在这个场景里没有留下操作记录。"
      />
    )
  }

  if (!isBuiltinSimulationCode(replay.data.package_code)) {
    return (
      <ImmersiveStatusScreen
        icon={Lock}
        title="这段推演不支持公开回放"
        description="分享的是本校自建的仿真场景,需要登录校内账号后在仿真工作台中查看。"
      />
    )
  }

  return <SimReplayRuntime key={shareCode} replay={replay.data} />
}
