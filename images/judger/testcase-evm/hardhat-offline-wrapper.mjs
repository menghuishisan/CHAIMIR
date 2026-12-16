import { readdirSync } from "node:fs";
import { dirname } from "node:path";
import { pathToFileURL } from "node:url";

const originalConfigPath = process.env.CHAIMIR_HARDHAT_ORIGINAL_CONFIG;
const originalModule = await import(pathToFileURL(originalConfigPath).href);
const originalConfig = originalModule.default ?? originalModule;
const originalRoot = dirname(originalConfigPath);
const localCompilers = new Map(
  readdirSync("/usr/local/bin")
    .map((name) => /^solc-(\d+\.\d+\.\d+)$/.exec(name))
    .filter(Boolean)
    .map((match) => [match[1], `/usr/local/bin/solc-${match[1]}`]),
);

function patchCompiler(compiler) {
  const version = typeof compiler === "string" ? compiler : compiler?.version;
  const path = localCompilers.get(version);
  if (!version || !path) {
    throw new Error(`Solidity 编译器版本未被 testcase-evm 镜像声明: ${version ?? "<missing>"}`);
  }
  if (typeof compiler === "string") return { version, path };
  return { ...compiler, path };
}

function patchOverrides(overrides) {
  if (overrides === undefined) return undefined;
  return Object.fromEntries(
    Object.entries(overrides).map(([source, compiler]) => [source, patchCompiler(compiler)]),
  );
}

function patchProfile(profile) {
  if (typeof profile === "string" || profile?.version !== undefined) return patchCompiler(profile);
  if (!Array.isArray(profile?.compilers) || profile.compilers.length === 0) {
    throw new Error("Hardhat 项目必须显式声明 solidity 编译器版本");
  }
  return {
    ...profile,
    compilers: profile.compilers.map(patchCompiler),
    overrides: patchOverrides(profile.overrides),
  };
}

function patchSolidity(solidity) {
  if (Array.isArray(solidity) && solidity.length > 0) return solidity.map(patchCompiler);
  if (solidity?.profiles !== undefined) {
    if (!solidity.profiles?.default) throw new Error("Hardhat 缺少默认编译配置");
    return {
      ...solidity,
      profiles: Object.fromEntries(Object.entries(solidity.profiles)
        .map(([name, profile]) => [name, patchProfile(profile)])),
    };
  }
  return patchProfile(solidity);
}

export default {
  ...originalConfig,
  paths: {
    ...originalConfig.paths,
    root: originalRoot,
    sources: {
      ...originalConfig.paths?.sources,
      solidity: originalConfig.paths?.sources?.solidity ?? `${originalRoot}/contracts`,
    },
  },
  solidity: patchSolidity(originalConfig.solidity),
};
