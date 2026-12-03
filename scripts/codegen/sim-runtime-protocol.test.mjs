import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { cpSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'

test('schema owns SDK types and validators, with independent drift detection', () => {
  const root = fileURLToPath(new URL('../../', import.meta.url))
  const fixture = mkdtempSync(join(tmpdir(), 'chaimir-sim-protocol-'))
  const schemaPath = 'backend/internal/modules/sim/runtime_protocol.schema.json'
  const typesPath = 'frontend/packages/sim-sdk/src/protocol.types.generated.ts'
  const validatorPath = 'frontend/packages/sim-sdk/src/protocol.generated.ts'
  const generator = 'scripts/codegen/sim-runtime-protocol.mjs'
  const run = (...args) => spawnSync(process.execPath, [join(fixture, generator), ...args], { encoding: 'utf8' })
  const generate = () => {
    const result = run()
    assert.equal(result.status, 0, result.stderr)
    assert.equal(run('--check').status, 0)
  }
  try {
    for (const file of [schemaPath, typesPath, validatorPath, generator, 'frontend/package.json']) {
      cpSync(join(root, file), join(fixture, file), { recursive: true })
    }
    symlinkSync(join(root, 'frontend/node_modules'), join(fixture, 'frontend/node_modules'), 'junction')
    assert.equal(run('--check').status, 0)
    for (const file of [typesPath, validatorPath]) {
      writeFileSync(join(fixture, file), '// stale artifact\n')
      const result = run('--check')
      assert.equal(result.status, 1)
      assert.ok(result.stderr.includes(file), result.stderr)
      generate()
    }

    const schema = JSON.parse(readFileSync(join(fixture, schemaPath), 'utf8'))
    schema.definitions.TeachingFrame.properties.testField = { type: 'string', minLength: 1 }
    schema.definitions.TeachingFrame.required.push('testField')
    writeFileSync(join(fixture, schemaPath), JSON.stringify(schema))
    assert.equal(run('--check').status, 1)
    generate()
    assert.match(readFileSync(join(fixture, typesPath), 'utf8'), /testField: string/)
    assert.match(readFileSync(join(fixture, validatorPath), 'utf8'), /testField/)
  } finally {
    rmSync(fixture, { recursive: true })
  }
})
