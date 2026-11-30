import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { SandboxWorkspaceHandle } from './types'
import { runWorkspaceAction } from './useWorkspaceActions'

function deferredSave() {
  let resolve!: (saved: boolean) => void
  const promise = new Promise<boolean>((done) => { resolve = done })
  return { promise, resolve }
}

const unexpectedAction = () => assert.fail('unexpected action')
const unexpectedFailure = () => assert.fail('unexpected save failure')

test('waits for the current workspace to save with the requested mode', async () => {
  for (const archive of [false, true]) {
    const saved = deferredSave()
    const calls: string[] = []
    const workspace = {
      save: (shouldArchive?: boolean) => {
        calls.push(`save:${shouldArchive}`)
        return saved.promise
      },
    }

    const pending = runWorkspaceAction(() => workspace, () => { calls.push('action') }, archive, unexpectedFailure)
    assert.deepEqual(calls, [`save:${archive}`])
    saved.resolve(true)
    await pending
    assert.deepEqual(calls, [`save:${archive}`, 'action'])
  }
})

test('an unsuccessful save does not run the action', async () => {
  const workspace = { save: async () => false }
  let failures = 0
  await runWorkspaceAction(() => workspace, unexpectedAction, false, () => { failures++ })
  assert.equal(failures, 1)
})

test('a settled save cannot start an action after the workspace has been replaced', async () => {
  const saved = deferredSave()
  let workspace: SandboxWorkspaceHandle = { save: () => saved.promise }
  const pending = runWorkspaceAction(() => workspace, unexpectedAction, false, unexpectedFailure)

  saved.resolve(true)
  workspace = { save: () => assert.fail('new workspace was asked to save') }
  await pending
})

test('obsolete save results do not start actions or report a save failure', async () => {
  for (const replacement of [null, undefined, { save: unexpectedAction }]) {
    for (const result of [true, false]) {
      const saved = deferredSave()
      let workspace: SandboxWorkspaceHandle | null | undefined = { save: () => saved.promise }
      const pending = runWorkspaceAction(() => workspace, unexpectedAction, true, unexpectedFailure)

      workspace = replacement
      saved.resolve(result)
      await pending
    }
  }
})

test('an action can run without a sandbox while its workbench remains mounted', async () => {
  let calls = 0
  const action = () => { calls++ }
  await runWorkspaceAction(() => null, action, true, unexpectedFailure)
  await runWorkspaceAction(() => undefined, action, true, unexpectedFailure)
  assert.equal(calls, 1)
})
