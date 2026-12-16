# Chaimir 前端工作区

> 更新：2026-12-16。

`apps/web` 是唯一浏览器应用，装配公共入口和四个角色区。改动前从以下位置确认目标与归属：

| 要修改什么 | 从哪里开始 |
| --- | --- |
| 页面任务、布局、导航、焦点、动效与文案 | [前端设计规范](../docs/总-前端设计规范.md) |
| 应用分层、包边界与依赖方向 | [工程目录设计](../docs/总-工程目录设计.md#4-frontend--前端应用层与共享能力层) |
| 令牌、共享控件、图表与品牌资产 | [UI 公开入口](packages/ui/src/index.ts) · [样式入口](packages/ui/src/tokens/index.css) |
| CodeMirror 编辑器与 xterm 终端 | [IDE 公开入口](packages/ide/src/index.ts) |
| 仿真协议、运行时与创作模板 | [仿真 SDK](packages/sim-sdk/README.md) |
| 角色路由、布局与页面装配 | [Web 组合根](apps/web/src/app/App.tsx) · [角色区路由](apps/web/src/routes/roleRoutes.tsx) |
| 运行配置、Ingress 和浏览器正式入口 | [部署指南](../deploy/README.md) |
| 前端验证及签收条件 | [验收标准](../docs/总-验收标准.md#前端验收四端共同) |

## 安装与检查

Node 版本使用 [package.json](package.json) 的 `devEngines.runtime`，pnpm 版本使用同文件的 `packageManager`。在本目录运行：

```sh
pnpm install --frozen-lockfile
pnpm lint
pnpm type-check
pnpm test
pnpm build
```

构建产物在 `apps/web/dist`；全仓工程审计在仓库根运行 `node scripts/audit/index.mjs`。只清理构建产物和缓存用 `pnpm clean:artifacts`；`pnpm clean:deps` 清理依赖，`pnpm clean` 同时执行两者。

工作区命令用于源码检查和构建。平台浏览器入口由部署提供，启动方式见[部署指南](../deploy/README.md#统一部署与验收环境)。Web 启动读取部署生成的同源 `/runtime-config.json`；不在前端创建环境文件或配置副本。
