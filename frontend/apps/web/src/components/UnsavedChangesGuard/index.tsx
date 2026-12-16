import { useCallback, useEffect, useState } from 'react'
import { useBeforeUnload, useBlocker, type Blocker, type BlockerFunction } from 'react-router'
import {
  Button,
  Callout,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@chaimir/ui'
import { errorDiagnostics } from '../../utils/userFacingError'

export interface UnsavedChangesGuardProps {
  /** 当前是否有未保存内容 */
  when: boolean
  /** 同一路径用此查询键区分编辑对象；其变化也属于离开。 */
  editorSearchKey?: string
  /** 弹窗里的说明:说清现在离开会怎样 */
  description: string
  /** 提供时给出「保存后离开」:返回 true 表示已保存到服务器,随后离开;失败留在本页 */
  onSave?: () => Promise<boolean>
}

type SaveAttempt = {
  target: Extract<Blocker, { state: 'blocked' }>
  status: 'saving' | 'saved' | 'failed'
}

/** 状态机由 Router 执行；确认保存后保留当时的跳转，直到用户取消或离开。 */
export function UnsavedChangesGuard({ when, editorSearchKey, description, onSave }: UnsavedChangesGuardProps) {
  const [attempt, setAttempt] = useState<SaveAttempt | null>(null)
  const locked = attempt !== null
  const shouldBlock = useCallback<BlockerFunction>(
    ({ currentLocation, nextLocation }) => {
      if (locked) return true
      if (!when) return false
      if (currentLocation.pathname !== nextLocation.pathname) return true
      return editorSearchKey !== undefined &&
        new URLSearchParams(currentLocation.search).get(editorSearchKey) !==
        new URLSearchParams(nextLocation.search).get(editorSearchKey)
    },
    [editorSearchKey, locked, when],
  )
  const blocker = useBlocker(shouldBlock)
  if (blocker.state === 'unblocked' && attempt) setAttempt(null)

  const target = blocker.state === 'blocked' ? attempt?.target ?? blocker : null
  const saving = attempt?.status === 'saving'
  const canLeave = attempt?.status === 'saved' || (!when && !saving)

  useEffect(() => {
    if (canLeave) target?.proceed()
  }, [canLeave, target])

  const stay = () => {
    if (blocker.state === 'blocked') blocker.reset()
    setAttempt(null)
  }

  const saveAndLeave = async () => {
    if (!onSave || !target || saving) return
    const pending: SaveAttempt = { target, status: 'saving' }
    setAttempt(pending)
    let saved = false
    try {
      saved = await onSave()
    } catch (error) {
      console.error('离开页面前保存失败', errorDiagnostics(error))
    }
    setAttempt((current) => current === pending ? { ...pending, status: saved ? 'saved' : 'failed' } : current)
  }

  return (
    <>
      {when || saving ? <ConfirmBeforeUnload /> : null}
      <Dialog
        open={target !== null}
        onOpenChange={(next) => {
          if (!next && !saving && !canLeave) stay()
        }}
      >
        <DialogContent size="sm" showClose={false}>
          <DialogHeader>
            <DialogTitle>还有改动没有保存</DialogTitle>
            <DialogDescription>{description}</DialogDescription>
          </DialogHeader>
          {attempt?.status === 'failed' ? (
            <DialogBody>
              <Callout tone="danger">
                这次没能保存到服务器,请检查网络后重试,或选择不保存直接离开。
              </Callout>
            </DialogBody>
          ) : null}
          <DialogFooter>
            <Button variant="outline" onClick={stay} disabled={saving || canLeave}>
              留在本页
            </Button>
            <Button variant="ghost" onClick={() => target?.proceed()} disabled={saving || canLeave}>
              不保存,离开
            </Button>
            {onSave || saving ? (
              <Button variant="primary" loading={saving} disabled={canLeave} onClick={() => void saveAndLeave()}>
                保存后离开
              </Button>
            ) : null}
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

function confirmBeforeUnload(event: BeforeUnloadEvent) {
  event.preventDefault()
  event.returnValue = ''
}

function ConfirmBeforeUnload() {
  useBeforeUnload(confirmBeforeUnload)
  return null
}
