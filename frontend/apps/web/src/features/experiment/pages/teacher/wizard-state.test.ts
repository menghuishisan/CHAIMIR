import assert from 'node:assert/strict'
import { test } from 'node:test'
import { COMPOSITION_SELECTION, ExperimentCollabMode, ExperimentStatus, SANDBOX_ACCESS_PROFILE, type Experiment } from '@chaimir/api-client'
import { draftFromExperiment, newDraftFromExperiment } from './wizard-state.ts'

test('copying a frozen experiment starts a new draft from declarations, not published state', () => {
  const experiment: Experiment = {
    id: '101',
    author_id: '201',
    course_id: '301',
    name: 'Chain lab',
    description: 'Lab notes',
    status: ExperimentStatus.UNPUBLISHED,
    collab_mode: ExperimentCollabMode.SOLO,
    group_config: { size: 2, roles: [] },
    require_report: true,
    wizard_step: 4,
    created_at: '2026-11-29T00:00:00Z',
    updated_at: '2026-11-29T01:00:00Z',
    components: {
      envs: [{
        id: 'env',
        runtimes: [{ instance_code: 'chain', runtime_code: 'evm', image_version: '1' }],
        workspace_runtime_instance: 'chain',
        access_profile: SANDBOX_ACCESS_PROFILE.EXPERIMENT,
        infra: [{ code: 'auto-infra', selection: COMPOSITION_SELECTION.AUTO }],
        tools: [{ code: 'chosen-tool', selection: COMPOSITION_SELECTION.EXPLICIT }],
        links: [],
        composition_digest: 'compiled',
        init_code_ref: 'materials/lab',
        keep_alive: false,
        keep_alive_minutes: 0,
        snapshot_enabled: false,
        snapshot_retention_minutes: 0,
      }],
      sims: [],
      checkpoints: [{ id: 'test', item_code: 'question', item_version: '1', env_id: 'env', score: 5 }],
      stages: [{ stage: 1, title: 'Stage', components: { envs: ['env'] } }],
    },
  }

  const continued = draftFromExperiment(experiment)
  assert.equal(continued.course_id, '301')
  assert.equal(continued.wizard_step, 4)

  const copied = newDraftFromExperiment(experiment)
  assert.equal(copied.wizard_step, 1)
  assert.ok(!('id' in copied || 'author_id' in copied || 'status' in copied || 'course_id' in copied))
  assert.equal(copied.require_report, true)
  assert.deepEqual(copied.components.checkpoints, experiment.components.checkpoints)
  assert.deepEqual(copied.components.stages, experiment.components.stages)
  const [env] = copied.components.envs
  assert.ok(!('composition_digest' in env))
  assert.deepEqual(env.infra, [])
  assert.deepEqual(env.tools, experiment.components.envs[0].tools)
  assert.equal(env.init_code_ref, 'materials/lab')
  assert.equal(experiment.components.envs[0].composition_digest, 'compiled')
})
