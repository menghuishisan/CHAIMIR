/**
 * 前端部署边界静态门禁:校验公共 origin、工具 iframe origin、CAS 回调白名单、
 * Ingress base、运行时配置初始化和前端安全响应头是否仍保持单一契约。
 * 真实 TLS 响应头和登录态浏览器验收仍需在运行中的部署环境执行。
 */
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  "../..",
);
const PUBLIC_HOST = "www.chaimir.io";
const TOOL_ORIGIN = "https://tools.chaimir.io";
const failures = [];

/** read 读取仓库文件,缺失时记录失败而不是静默跳过。 */
function read(relativePath) {
  const absolutePath = path.join(ROOT, relativePath);
  if (!fs.existsSync(absolutePath)) {
    failures.push(`${relativePath}: 文件不存在`);
    return "";
  }
  return fs.readFileSync(absolutePath, "utf8");
}

/** requireMatch 校验文件必须满足指定契约。 */
function requireMatch(relativePath, source, pattern, message) {
  if (!pattern.test(source)) failures.push(`${relativePath}: ${message}`);
}

/** escapeRegex 将固定配置值转为可安全拼接的正则片段。 */
function escapeRegex(value) {
  return value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

const viteConfigPath = "frontend/apps/web/vite.config.ts";
const viteConfig = read(viteConfigPath);
requireMatch(viteConfigPath, viteConfig, /\benvDir:\s*false\b/, "不得读取客户端环境文件");
requireMatch(viteConfigPath, viteConfig, /\benvPrefix:\s*\[\s*\]/, "不得暴露客户端环境变量");

const frontendDockerfilePath = "images/service/frontend/Dockerfile";
const frontendDockerfile = read(frontendDockerfilePath);
const simDockerfilePath = "images/sim/package-runner/Dockerfile";
const simDockerfile = read(simDockerfilePath).replaceAll("\r\n", "\n");
for (const [imagePath, source] of [
  [frontendDockerfilePath, frontendDockerfile],
  [simDockerfilePath, simDockerfile],
]) {
  if (/\bpnpm@\d/.test(source))
    failures.push(`${imagePath}: pnpm 版本由 frontend/package.json 声明`);
}
requireMatch(frontendDockerfilePath, frontendDockerfile, /\bpnpm (?:run )?build\b/, "Web 镜像必须使用工作区生产构建入口");
if (/^\s*(?:ARG|ENV)\s+VITE_/m.test(frontendDockerfile)) {
  failures.push(`${frontendDockerfilePath}: 前端构建不得注入客户端配置`);
}

const deployConfigPath = "deploy/config/chaimir.env";
const deployConfigSource = read(deployConfigPath);
requireMatch(
  deployConfigPath,
  deployConfigSource,
  /^DEPLOY_MODE=saas\s*$/m,
  "默认部署形态必须为 saas",
);
requireMatch(
  deployConfigPath,
  deployConfigSource,
  new RegExp(`^SANDBOX_TOOL_ORIGIN=${escapeRegex(TOOL_ORIGIN)}\\s*$`, "m"),
  `工具 origin 必须为 ${TOOL_ORIGIN}`,
);

const runtimeFile = "runtime-config.json";
const runtimePath = "/" + runtimeFile;
const frontendConfigPath = "frontend/apps/web/src/app/config.ts";
const mountManifestPath = "deploy/base/frontend/deployment.yaml";
const nginxConfigPath = "images/service/frontend/nginx.conf";
const runtimeScriptPath = "images/service/frontend/runtime-config.sh";
const runtimeScript = read(runtimeScriptPath);
for (const [pattern, message] of [
  [/case "\$\{DEPLOY_MODE:-\}"/, "必须校验 DEPLOY_MODE"],
  [/saas\|school/, "必须只允许 saas 或 school"],
  [/origin="\$\{SANDBOX_TOOL_ORIGIN:-\}"/, "必须读取 SANDBOX_TOOL_ORIGIN"],
  [/https:\/\/\*/, "工具 origin 必须只允许 HTTPS"],
  [new RegExp(`> /runtime-config/${escapeRegex(runtimeFile)}\\s*$`), "必须写入运行时配置卷"],
])
  requireMatch(runtimeScriptPath, runtimeScript, pattern, message);

for (const [file, reference] of [
  [frontendConfigPath, runtimePath],
  [mountManifestPath, `mountPath: /usr/share/nginx/html${runtimePath}`],
  [mountManifestPath, `subPath: ${runtimeFile}`],
  [nginxConfigPath, `location = ${runtimePath}`],
]) {
  requireMatch(file, read(file), new RegExp(escapeRegex(reference)), "必须与运行时 JSON 配置路径一致");
}

for (const directory of [
  "frontend/apps/web/public",
  ...["acceptance", "staging", "prod-saas", "prod-school"].map((overlay) => `deploy/overlays/${overlay}`),
]) {
  if (!fs.existsSync(path.join(ROOT, directory))) continue;
  for (const name of fs.readdirSync(path.join(ROOT, directory))) {
    if (/^(frontend-)?runtime-config\./.test(name)) {
      failures.push(`${directory}/${name}: 运行时配置由部署生成，不得保存副本`);
    }
  }
}

const schoolOverlayPath = "deploy/overlays/prod-school/kustomization.yaml";
const schoolOverlay = read(schoolOverlayPath);
requireMatch(
  schoolOverlayPath,
  schoolOverlay,
  /^\s*- DEPLOY_MODE=school\s*$/m,
  "私有化形态必须覆盖为 school",
);
if (/^\s*- SCHOOL_TENANT_ID=/m.test(schoolOverlay))
  failures.push(`${schoolOverlayPath}: 学校租户编号必须从站点配置注入`);

requireMatch(
  deployConfigPath,
  deployConfigSource,
  new RegExp(
    `^IDENTITY_SSO_ALLOWED_SERVICE_ORIGINS=https://${escapeRegex(PUBLIC_HOST)}\\s*$`,
    "m",
  ),
  `CAS service origin 默认必须为 https://${PUBLIC_HOST}`,
);

// 应用目录不保存 deploy 配置副本，避免本地后端或前端 env 与发布配置漂移。
for (const relativePath of ["backend/.env.example", "frontend/.env.example"]) {
  if (fs.existsSync(path.join(ROOT, relativePath))) {
    failures.push(`${relativePath}: 运行配置统一维护在 ${deployConfigPath}`);
  }
}
if (/^CHAIMIR_AA_BUNDLER_CONFIG=/m.test(deployConfigSource)) {
  failures.push(`${deployConfigPath}: 存在没有代码或脚本消费者的 CHAIMIR_AA_BUNDLER_CONFIG`);
}

const e2eEnvPath = "scripts/e2e/env.mjs";
const e2eEnv = read(e2eEnvPath);
requireMatch(
  e2eEnvPath,
  e2eEnv,
  /const ENV_FILES = \[\s*'deploy\/config\/chaimir\.env',\s*'deploy\/config\/secret\.env',\s*\]/,
  "短信联调必须只读取 deploy 的运行配置与 Secret 源",
);
if (/(?:backend|frontend)\/\.env(?:\.example)?/.test(e2eEnv)) {
  failures.push(`${e2eEnvPath}: 联调不得加载应用目录中的 env 副本`);
}

const headersPath = "images/service/frontend/security-headers.conf";
const headers = read(headersPath);
for (const [pattern, message] of [
  [
    /add_header Content-Security-Policy[\s\S]*connect-src 'self'/,
    "必须限制 API/WS 为同源 connect-src",
  ],
  [
    new RegExp(`frame-src 'self' ${escapeRegex(TOOL_ORIGIN)}`),
    `必须只允许同源和 ${TOOL_ORIGIN} 的 iframe`,
  ],
  [/add_header X-Content-Type-Options "nosniff"/, "必须启用 nosniff"],
  [/add_header Referrer-Policy "no-referrer"/, "必须启用 no-referrer"],
  [
    /add_header Strict-Transport-Security "max-age=31536000; includeSubDomains"/,
    "必须启用 HSTS",
  ],
  [/add_header Permissions-Policy/, "必须显式限制浏览器高风险权限"],
])
  requireMatch(headersPath, headers, pattern, message);

const ingressPath = "deploy/base/ingress/ingress.yaml";
const ingress = read(ingressPath);
const publicHostCount = (
  ingress.match(
    new RegExp(`(?:host:|-)\\s*${escapeRegex(PUBLIC_HOST)}`, "g"),
  ) ?? []
).length;
if (publicHostCount !== 4)
  failures.push(
    `${ingressPath}: 主 Ingress 与拒绝 Ingress 的 rules/TLS 必须各引用一次 ${PUBLIC_HOST}(当前 ${publicHostCount} 次)`,
  );
if (/host:\s*chaimir\s*$/m.test(ingress))
  failures.push(`${ingressPath}: 不能保留旧主域名 chaimir`);

for (const name of ["acceptance", "staging", "prod-saas", "prod-school"]) {
  const relativePath = `deploy/overlays/${name}/kustomization.yaml`;
  const source = read(relativePath);
  if (/^images:\s*$/m.test(source))
    failures.push(`${relativePath}: overlay 不得复制镜像 digest`);
  if (new RegExp(`value:\\s*${escapeRegex(PUBLIC_HOST)}`).test(source))
    failures.push(`${relativePath}: 正式域名只能在 base 维护`);
  if (name !== "prod-school" && /^\s*- DEPLOY_MODE=/m.test(source))
    failures.push(`${relativePath}: 不得重复覆盖默认部署形态`);
}

const stalePatterns = [
  /https?:\/\/chaimir(?:[/:]|$)/i,
  /chaimir\.local/i,
  /harbor\.chaimir\.local/i,
  /chaimir\.example\.edu/i,
  /registry\.chaimir\.local/i,
  /127\.0\.0\.1:5000/i,
];
const scanRoots = [
  "frontend/apps",
  "frontend/packages",
  "backend/internal",
  "backend/cmd",
  "deploy/base",
  "deploy/overlays",
  "images/service/frontend",
  "scripts",
];
const ignoredNames = new Set(["node_modules", "dist", ".tmp"]);

/** scan 递归检查代码与清单中是否恢复旧公共域名或 registry 占位。 */
function scan(relativeDirectory) {
  const directory = path.join(ROOT, relativeDirectory);
  if (!fs.existsSync(directory)) return;
  for (const entry of fs.readdirSync(directory, { withFileTypes: true })) {
    if (ignoredNames.has(entry.name)) continue;
    const relativePath = path.join(relativeDirectory, entry.name);
    if (entry.isDirectory()) scan(relativePath);
    else if (
      /\.(?:ts|tsx|js|jsx|go|yaml|yml|env|conf|ps1|sh|md)$/i.test(entry.name)
    ) {
      const source = fs.readFileSync(path.join(ROOT, relativePath), "utf8");
      for (const pattern of stalePatterns) {
        if (pattern.test(source)) {
          failures.push(
            `${relativePath}: 检出旧公共域名/registry 占位值 ${pattern}`,
          );
          break;
        }
      }
    }
  }
}
for (const root of scanRoots) scan(root);

if (failures.length > 0) {
  console.error("前端部署边界检查失败:");
  for (const failure of failures) console.error(`- ${failure}`);
  process.exitCode = 1;
} else {
  console.log(
    `前端部署源文件检查通过:公共入口 ${PUBLIC_HOST},工具 origin ${TOOL_ORIGIN}。`,
  );
}
