import { useEffect, useRef, useState, type Dispatch, type SetStateAction } from 'react'
import { Button, FormField, Input } from '@chaimir/ui'
import { api } from '../../../app/api'
import { userFacingErrorMessage } from '../../../utils/userFacingError'
import type { CompositionDeclaration } from '../composition'

interface Props {
  id: string
  declaration: CompositionDeclaration
  setDeclaration: Dispatch<SetStateAction<CompositionDeclaration>>
  busy: boolean
  onBusyChange: (busy: boolean) => void
}

export function PublicMaterialsField({ id, declaration, setDeclaration, busy, onBusyChange }: Props) {
  const [error, setError] = useState('')
  const materials = declaration.initAssets?.filter((asset) => !asset.target_runtime_instance) ?? []

  const cancelUpload = useRef<(() => void) | undefined>(undefined)
  useEffect(() => () => cancelUpload.current?.(), [])

  async function upload(file: File) {
    if (busy || cancelUpload.current) return
    const controller = new AbortController()
    cancelUpload.current = () => {
      controller.abort()
      cancelUpload.current = undefined
      onBusyChange(false)
    }
    setError('')
    onBusyChange(true)
    try {
      const asset = await api.sandbox.uploadPublicMaterial(file, controller.signal)
      if (controller.signal.aborted) return
      // 同名上传替换草稿中的材料；已发布版本仍引用原摘要。
      setDeclaration((current) => ({ ...current, initAssets: [
        ...(current.initAssets ?? []).filter((item) => item.target_runtime_instance || item.name.toLowerCase() !== asset.name.toLowerCase()), asset,
      ] }))
    } catch (cause) {
      if (!controller.signal.aborted) setError(userFacingErrorMessage(cause, '材料上传失败，请重试。'))
    } finally {
      if (!controller.signal.aborted) {
        cancelUpload.current = undefined
        onBusyChange(false)
      }
    }
  }

  return (
    <div className="flex flex-col gap-1.5">
      <FormField label="学生公开材料" htmlFor={id} error={error} helper="选择 ZIP 或 TAR，学生进入环境后可只读使用。同名文件将替换草稿中的材料。">
        <Input id={id} type="file" accept=".zip,.tar" disabled={busy} onChange={(event) => {
          const file = event.currentTarget.files?.[0]
          event.currentTarget.value = ''
          if (file) void upload(file)
        }} />
      </FormField>
        {materials.map((asset) => (
          <div className="flex items-center justify-between gap-2" key={asset.name}>
            <span>{asset.name}</span>
            <Button type="button" size="sm" variant="ghost" disabled={busy} aria-label={`移除 ${asset.name}`}
              onClick={() => setDeclaration((current) => ({ ...current, initAssets: current.initAssets?.filter((item) => item.target_runtime_instance || item.name !== asset.name) }))}>移除</Button>
          </div>
        ))}
    </div>
  )
}
