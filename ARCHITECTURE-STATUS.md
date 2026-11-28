# 架构治理当前状态

任务状态，不是项目规范。基线：`409d1c7b`；工作分支：`refactor/architecture-governance`。正式规则和验收条件只在 [docs](docs/总-开发规范与要求.md) 维护。下表随本分支更新；范围未核实不记为通过。

## 入口、依赖和所有权

| 入口与依赖方向 | 权威数据或状态 | 已核对的机制 / 尚待核对 |
| --- | --- | --- |
| 浏览器角色路由 → web feature → api-client → HTTP/WS；共用视觉组件来自 UI 包 | 身份和业务状态归服务端；路由和呈现归 web，设计令牌归 UI 包 | 框架、角色守卫、枚举及打包边界已有门禁；待核对同路由重复 SDK 入口、错误显示、WebSocket 重连与订阅所有权 |
| `cmd/server` → 各模块 handler/service/repo → 模块 sqlc；跨域从装配根接入 contracts | 身份、租户、会话归 identity；各模块写本模块表；跨租户例外由数据库角色限制 | 目录和 Go 依赖门禁通过；待逐个核对能力接口、租户上下文、授权写入和日志脱敏 |
| 内容 → 教学、实验、竞赛业务消费者 → 沙箱、仿真、评测；成绩和通知消费业务事件 | 模板版本与引用归 content；课程/实验/竞赛持有各自业务状态；引擎拥有执行记录 | 待按装配和消费者核对快照、Outbox、事务、重试、取消、补偿和聚合依赖 |
| `cmd/cron`、服务后台循环、NATS 和 Redis → 业务模块及共享基础设施 | PostgreSQL 持久状态；Redis 用于缓存/租约，消息不是业务真相 | 待核对各任务实际所有者以及缓存失效、交付和重启行为 |
| Kustomize Job → `cmd/migrate migrate-and-seed` → 嵌入初始 SQL、角色授权和种子；验收种子由独立 Job 调度 | SQL 持有表/RLS；Go 命令持有授权编排；应用和维护角色职责不同；沙箱规则持有探针校验与缺省规则 | 已淘汰角色 SQL 和 shell 入口；隔离空库与 SaaS 初始化通过。私有化、验收种子和实际 Job 尚待验证 |
| CI 源码审查 → 服务验证/构建 → 产物 ID → 机器人 PR 更新 digest lock → Kustomize base/overlay；初始化容器 → 浏览器运行时配置 | 已发布镜像身份归 digest lock；集群非密配置归 `deploy/config/chaimir.env`；密钥归 SecretStore | 前端仅在启动时接收部署形态和工具 origin；独立源码触发和发布交接已在本地核对，远端执行和实际组合尚缺证据 |

技术方案索引：Go/pgx/sqlc/PostgreSQL RLS，NATS/Redis，S3 接口，React/Vite/pnpm/Turbo，Kubernetes/Kustomize 与摘要锁定镜像。这里只记录观察到的职责，具体跨域使用逐条由源码与消费者证实。

## 本批结果：恢复可重复基线

- 修复沙箱创建测试已退役的共享替身，保留事务、审计失败、重复创建和输入不可变断言；身份 Outbox 使用 `ids.Format`，学校类型检查回到两个平台服务消费者所在文件。
- 承接原工作区两份现行规范改动，移除历史材料入口；仿真配置只指向现行数据模型。源码门禁允许前端私有文件缺席，存在则检查同源和禁止注入的配置；后端 CI 安装源码门禁所需的锁定前端依赖。
- 两份独立只读复审确认沙箱断言与事件 ID 行为保留。修复私有文件存在时漏检；两份复审均确认 CI 路径触发与镜像重建耦合，该缺口未闭合。普通沙箱创建测试仍共享自检 fixture 的装配，后续随沙箱模块所有权复审处理。
- PASS（本提交的源码树，排除此状态文档；Git tree `4f8595616c7efe299344363ef5924aabd8100b72`，本地 Windows）：`go test ./... -count=1`、`go test ./... -race -count=1`、`go vet ./...`、`pnpm --dir frontend install --frozen-lockfile`、无私有 `.env` 的 `node scripts/audit/index.mjs --source-only`、`git diff --cached --check`。另以临时配置证实前端边界门禁拒绝外部 API origin 与编译期部署形态，验证后移除临时文件。
- UNVERIFIED：上一轮的前端 lint、类型检查、测试及构建、完整审查未绑定同一干净构建；不得据此认定纯签出构建可启动。NOT_RUN：远端 CI、安全扫描、空库、镜像构建/启动、真实组合、正式浏览器业务。Docker Engine 本次不可用；隔离空库可用本机 PostgreSQL 工具另行验证。

## 数据库初始化与目录探针

- 四套 overlay 共用一个摘要锁定的正式初始化 Job；验收种子保持独立调度和 `APP_ENV=test` 限制。核对部署 Job、镜像、CI 和文档调用后，删除独立角色 SQL、shell 与只迁移子命令。没有改变初始 SQL、授权规则或验收数据，不触碰其他环境。
- 目录导入和运行时注册复用沙箱的探针校验及缺省规则；自检使用同一缺省逻辑。仅序列化显式声明的探针。独立复审指出的旧目录图和目录导入绕过探针校验及默认值问题已修复；最终探针差异复审无新发现。现有沙箱测试增加命名端口、类型及默认值断言。
- PASS（排除此状态文档的 Git tree `94e08cab1658d648ef7368fffb69a051e1407c36`）：沙箱定向测试、`go test ./... -count=1`、`go vet ./...`、`go build ./cmd/migrate`、源码审查和 staged whitespace 检查。`acceptance`、`staging`、`prod-saas`、`prod-school` 各渲染一个正式 Job。
- PASS（隔离 PostgreSQL 16.16 / MinIO）：最终二进制从空 public schema 连跑两次，schema 版本 12、未标脏，两次均同步 41 个仿真包；`evm-foundry` 无探针字段，`evm-history` 为 TCP、端口名 `rpc`、周期 2 秒、失败阈值 30。后者仅注入隔离的合成证明输入，不构成签名、镜像或 Pod 证据。探针缺省规则收口前的空库测试另通过四桶、目录计数、SaaS 首管理员及重复运行保持、应用角色 RLS 及维护角色拒绝路径；该权限与种子代码本批未修改。
- 未实测：私有化首管理员、验收种子正向流程、镜像启动和实际 Pod 探针；空库验证尚未接入自动门禁。隔离 PostgreSQL、MinIO 已停止。

## 前端配置与同源传输

- Web 启动只接收同源运行时部署形态和独立 HTTPS 工具 origin；HTTP、WebSocket 与文件投放不再接受站点覆盖。保留全局流和模块流的既有路径、路径绑定票据以及会话刷新；超时与播放节奏分别归执行模块，保留正式数值。
- 同批切换 Web/SDK、沙箱自检、仿真工作台与回放、本地和 CI 镜像构建器；删除前端环境样例、Turbo/Vite/Docker 注入、CI 预检入口，以及集群配置未消费的 Worker 超时和播放节奏键。边界门禁拒绝前端环境注入，传输测试覆盖 HTTP、流路径和文件投放。
- 独立复审发现并收口两项部署配置及规范残留；既有角色审查未识别 `wsURL`，计入后续契约门禁任务，未算作通过。
- PASS：无私有配置的冷快照 `2a92b2f4e997edd5638156c936cbceda82f3e6b3` 完成锁文件安装、Turbo 构建、环境哨兵不入产物、完整审查、类型检查和测试（Web 224 项）；另通过前端 lint。最终候选 `7ad6714127967c4abf6bb720de94a142b8f0e277` 仅在该快照上更改工作流、部署配置和仿真文档，已重跑源码审查、暂存差异检查并渲染四套 overlay 确认无退役键。
- PASS（隔离 Chromium 预览，模拟配置和品牌接口）：缺失、非法配置均呈现错误屏，修复响应后点击「重新加载」进入学校登录，品牌请求使用同源 `/api/v1/tenant/brand`；SaaS 配置亦进入登录。NOT_RUN：真实认证、运行时配置初始化容器、镜像、集群组合和正式浏览器业务操作。

## CI 源码契约与镜像晋升

- `ci` 独立执行 11 项源码检查，随后调用后端、前端；前端构建后单独核对产物边界。删除旧参数、重复依赖安装、二次触发和按名字或前缀搜产物的路径。三个发布消费者均显式交接同运行 artifact ID，不共享写权限；成功的独立服务批次不被另一个服务失败吞掉。
- 晋升使用原生排队、捕获的分支 tip 和显式 lease，允许相同 digest 的重跑，拒绝冲突批次覆盖。独立复审指出同仓/精确 head、只有 rebase 的推送、严格最新分支门禁缺口；已更新这些路径，并为 merge queue 增加源码检查。冲突后的服务手动重建仍复用同一套作业与安全检查。
- PASS（本地候选源码）：无 `dist` 的 11 项源码审查、上一批冷构建产物的打包边界、17 项真实服务选择脚本场景、6 项使用替身 API 的 PR/ruleset 场景；隔离副本运行正式 PowerShell 同步器，确认首次写入、重复写入、独立镜像累积和冲突不改动五个投影文件。`actionlint` v1.7.12 在仅忽略其未识别的原生 `concurrency.queue` 属性后通过；未启用 shellcheck 和 pyflakes。
- PASS（静态发布校验）：`staging` 和 `prod-saas` 分别调用真实校验脚本通过。BLOCKED：`acceptance` 和 `prod-school` 各因 `infra/{clamav,nats,postgres,redis,rustfs}` 缺 digest 而拒绝，四套全量晋升保持关闭；cron 直接依赖其中未入锁的 `infra/postgres`。未伪造摘要或放宽门禁。
- NOT_RUN：托管 Actions、重新运行、过期 artifact、正式 Registry/签名和机器人 PR。只读查询表明远端 `main` 无生效 ruleset，经典保护也未配置；未修改远端。启用前需配置 GitHub Actions 必需检查来源、最新分支限制、机器人不可绕过和机器人分支写入限制。

## 当前任务池

1. 数据库运行验收：接入隔离空库自动门禁，验证私有化管理账号及验收种子正向链；在实际 Pod 中核对目录探针。不要连接现有数据库。
2. 发布：为真实中间件 digest 和远端 ruleset 补齐前置证据；核对发布迁移 Job 的等待、不可变更新、配置和生成物归属。
3. 契约与状态：收口 SDK 路由扫描与角色守卫同一语义（含 `wsURL`）；核实判题目录和检查点 UI 的真实产品路径，继续补齐各域状态/事件及应用和维护 SQL 消费图。
4. 真实运行：在项目隔离的 Docker/Kubernetes 环境恢复后分别验证镜像、组合与浏览器；平台验收未完成，不重置现有环境。
