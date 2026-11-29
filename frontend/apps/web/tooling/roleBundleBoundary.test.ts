import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { test } from 'node:test'
import { build } from 'vite'
import { roleBundleBoundary } from './roleBundleBoundary'

test('public chunks cross into a role only through the lazy section import', async () => {
  const root = mkdtempSync(join(tmpdir(), 'chaimir-role-build-'))
  const write = (file: string, content: string) => {
    mkdirSync(dirname(join(root, file)), { recursive: true })
    writeFileSync(join(root, file), content)
  }
  const compile = () => build({ root, configFile: false, logLevel: 'silent',
    plugins: [roleBundleBoundary()], build: { write: false },
  })
  try {
    write('index.html', '<script type="module" src="/src/main.ts"></script>')
    write('src/main.ts', "import('./app')")
    write('src/app.ts', "import './routes/roleRoutes'")
    write('src/routes/roleRoutes.tsx', "window.onload = () => import('./sections/TeacherSection')")
    write('src/routes/sections/TeacherSection.tsx', "import '../../features/demo/pages/teacher/course'")
    write('src/features/demo/pages/teacher/course.ts', 'console.log("course")')
    await compile()
    write('src/app.ts', "import './routes/roleRoutes'; import './features/demo/pages/teacher/course'")
    await assert.rejects(compile(), /公共入口加载了角色模块/)
    write('src/app.ts', "import './routes/roleRoutes'; import('./routes/sections/TeacherSection')")
    await assert.rejects(compile(), /公共入口加载了角色模块/)
  } finally {
    rmSync(root, { recursive: true })
  }
})
