// 本文件校验账本及运行目录，再把信号直接交给 Solana 验证器进程。
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// main 校验持久化账本并把信号直接交给 Solana 验证器进程。
func main() {
	ledgerDir := required("CHAIMIR_SOLANA_LEDGER_DIR")
	rpcPort := requiredPort("CHAIMIR_RUNTIME_RPC_PORT")
	// 首次启动时 runtime-state 是空 PVC;由运行时负责创建账本目录,
	// 因此平台自检不需要主机侧 seed。
	if err := os.MkdirAll(ledgerDir, 0o700); err != nil {
		fmt.Fprintf(os.Stderr, "创建 Solana ledger 目录失败: %v\n", err)
		os.Exit(1)
	}

	// 临时文件和 HOME 不属于持久化账本。
	stateDir := filepath.Dir(ledgerDir)
	tmpDir := filepath.Join(stateDir, "tmp")
	homeDir := filepath.Join(stateDir, "home")
	for _, dir := range []string{tmpDir, homeDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			fmt.Fprintf(os.Stderr, "创建 Solana 运行目录失败: %v\n", err)
			os.Exit(1)
		}
	}
	if err := os.Setenv("TMPDIR", tmpDir); err != nil {
		fmt.Fprintf(os.Stderr, "设置 Solana 临时目录失败: %v\n", err)
		os.Exit(1)
	}
	if err := os.Setenv("HOME", homeDir); err != nil {
		fmt.Fprintf(os.Stderr, "设置 Solana HOME 失败: %v\n", err)
		os.Exit(1)
	}

	args := []string{
		"solana-test-validator",
		"--ledger", ledgerDir,
		"--rpc-port", strconv.Itoa(rpcPort),
		"--bind-address", "0.0.0.0",
	}
	if err := validateLedger(ledgerDir); err != nil {
		fmt.Fprintf(os.Stderr, "校验 Solana 账本失败: %v\n", err)
		os.Exit(1)
	}

	if err := syscall.Exec("/usr/bin/solana-test-validator", args, os.Environ()); err != nil {
		fmt.Fprintf(os.Stderr, "启动 Solana 验证器失败: %v\n", err)
		os.Exit(1)
	}
}

func validateLedger(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		return err
	}
	// v1.18 uses the vote key as its initialization marker and recreates a missing faucet key.
	for _, name := range []string{"genesis.bin", "vote-account-keypair.json", "validator-keypair.json", "stake-account-keypair.json", "faucet-keypair.json"} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("invalid ledger file: %s", name)
		}
	}
	return nil
}

func required(key string) string {
	value := os.Getenv(key)
	if value == "" {
		fmt.Fprintf(os.Stderr, "%s is required\n", key)
		os.Exit(2)
	}
	return value
}

// requiredPort 在调用 validator 前校验运行时 RPC 端口。
func requiredPort(key string) int {
	value := required(key)
	port, err := strconv.Atoi(value)
	if err != nil || port < 1 || port >= 65535 {
		fmt.Fprintf(os.Stderr, "%s must allow both RPC and its adjacent WebSocket port (1-65534)\n", key)
		os.Exit(2)
	}
	return port
}
