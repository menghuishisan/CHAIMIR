// 全仓源码审查入口，不依赖构建产物。
// 用法:node scripts/audit/index.mjs
//
// 每项检查覆盖一类契约:
//   structure-responsibilities 后端文件职责、模块边界和前端目录职责是否符合工程规范
//   backend-boundaries    共享层依赖方向和周期任务启动边界
//   route-matrix          后端注册路由 ↔ openapi 契约是否四方一致、有无同 handler 双轨
//   sdk-matrix            SDK 请求、后端注册和角色调用是否相容
//   sdk-matrix.test       SDK 源码守卫的正向场景和拒绝路径
//   contract-enums        后端公开枚举 ↔ api-client 数值、类型是否完全一致
//   request-contracts     已映射 HTTP 请求字段、媒体类型与 WebSocket 票据位置
//   pagination-contract   OpenAPI 分页常量生成物是否漂移
//   sim-catalog-drift     后端内置仿真包清单产物 ↔ 前端 sim-sdk 源码是否一致
//   sim-runtime-protocol  JSON Schema 与生成的 SDK 类型、预编译校验器是否一致
//   check-frontend-standards 前端实现是否符合设计令牌、组件和无障碍规范
//   frontend-lint.test    前端 lint 正反例与项目边界
//   frontend-boundaries   公共/工具/CAS origin、overlay 和安全响应头是否统一
import { execFileSync } from "node:child_process";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

if (process.argv.length !== 2) {
  console.error("用法:node scripts/audit/index.mjs");
  process.exit(1);
}

const ROOT = fileURLToPath(new URL("../..", import.meta.url));
const CHECKS = [
  { name: "structure-responsibilities", title: "前后端工程目录与文件职责" },
  { name: "backend-boundaries", title: "共享层依赖方向和周期任务启动边界", command: "go", cwd: ROOT, args: ["run", "scripts/audit/backend-boundaries.go"] },
  { name: "route-matrix", title: "后端路由 ↔ openapi 契约一致性" },
  { name: "sdk-matrix", title: "SDK 请求 ↔ 路由与角色守卫相容性" },
  { name: "sdk-matrix.test", title: "SDK 路由守卫回归" },
  { name: "contract-enums", title: "后端公开枚举 ↔ api-client 契约一致性" },
  { name: "request-contracts", title: "HTTP 请求边界与 WebSocket 票据契约" },
  { name: "pagination-contract", title: "OpenAPI 分页常量生成物一致性", command: "go", cwd: join(ROOT, "backend"), args: ["run", "../scripts/codegen/pagination-contract.go", "--check"] },
  { name: "sim-catalog-drift", title: "内置仿真包清单 ↔ sim-sdk 源码一致性" },
  { name: "sim-runtime-protocol", title: "仿真运行契约与生成类型、校验器一致性", script: join(ROOT, "scripts/codegen/sim-runtime-protocol.mjs"), args: ["--check"] },
  { name: "sim-runtime-protocol.test", title: "仿真结构契约生成与漂移回归", script: join(ROOT, "scripts/codegen/sim-runtime-protocol.test.mjs") },
  { name: "check-frontend-standards", title: "前端设计规范门禁" },
  { name: "frontend-lint.test", title: "前端 lint 门禁回归" },
  {
    name: "frontend-boundaries",
    title: "前端域名、Origin、Ingress 与安全响应头边界",
  },
];

let failed = false;
for (const check of CHECKS) {
  console.log(
    `\n${"=".repeat(72)}\n${check.title}  (${check.name})\n${"=".repeat(72)}`,
  );
  try {
    const out = execFileSync(
      check.command ?? process.execPath,
      check.command ? check.args : [check.script ?? join(ROOT, "scripts/audit", `${check.name}.mjs`), ...(check.args ?? [])],
      {
        cwd: check.cwd ?? ROOT,
        encoding: "utf8",
        maxBuffer: 64 * 1024 * 1024,
      },
    );
    console.log(out.trimEnd());
  } catch (error) {
    console.log(error.stdout?.trimEnd() ?? "");
    console.error(error.stderr?.trimEnd() ?? error.message);
    failed = true;
  }
}

console.log(`\n${"=".repeat(72)}`);
console.log(
  failed
    ? "有检查未能完成,见上方输出。"
    : "检查全部执行完毕,逐项结论见上方输出。",
);
if (failed) process.exitCode = 1;
