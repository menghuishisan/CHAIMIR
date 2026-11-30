"""Exercise the real secret synchronization entry with an in-process kubectl double."""
import base64
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

import yaml

ROOT = Path(__file__).resolve().parents[2]
POWERSHELL = shutil.which("pwsh") or shutil.which("powershell")

HARNESS = r"""
param([string]$Fixture, [string]$Scenario, [string]$Repository)
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
$global:secretTestFixtures = Get-Content -Raw -LiteralPath $Fixture | ConvertFrom-Json
$global:secretTestSource = $null
$global:secretTestReads = @{}
$global:secretTestAnnotations = 0
$global:secretTestWrites = 0
function Start-Sleep { [Threading.Thread]::Sleep(10) }
function kubectl {
    $command = @($args)
    $incoming = @($input) -join "`n"
    $global:LASTEXITCODE = 0
    if ($command[0] -eq 'config' -and $command[1] -eq 'current-context') { return 'test-secrets' }
    if ($command[0] -cne '--context' -or $command[1] -cne 'test-secrets' -or $command[2] -notmatch '^--request-timeout=\d+s$') { throw 'Wrong cluster context or timeout' }
    $requestSeconds = [int]([regex]::Match($command[2], '\d+').Value)
    $command = @($command | Select-Object -Skip 3)
    $namespace = ''
    if ($command[0] -eq '-n') { $namespace = $command[1]; $command = @($command | Select-Object -Skip 2) }
    switch ($command[0]) {
        kustomize {
            $group = Split-Path -Leaf $command[1]
            foreach ($resource in $global:secretTestFixtures.$group) {
                if ($Scenario -eq 'missing-input' -and $resource.kind -eq 'ExternalSecret') { $resource.spec.data[0].remoteRef.property = 'MISSING_INPUT' }
                $resource | ConvertTo-Json -Depth 40 -Compress
            }
            return
        }
        create {
            if ($command[1] -cne '--dry-run=client' -or $command[-1] -cne "jsonpath={@}{'\n'}") { throw 'Expected offline JSON Lines decode' }
            return $incoming
        }
        apply {
            $global:secretTestWrites++
            if ($command[-1] -eq '-') {
                $manifest = $incoming | ConvertFrom-Json
                if ($manifest.kind -eq 'Secret') {
                    if ($Scenario -eq 'native-error') { throw 'SECRET_MARKER' }
                    if ($Scenario -eq 'apply-failure') { $global:LASTEXITCODE = 1; return }
                    $global:secretTestSource = $manifest
                    if ($manifest.data.BOOTSTRAP_ADMIN_NAME -cne $global:secretTestFixtures.'expected-admin-name') { throw 'Input Unicode encoding changed' }
                }
            }
            return 'applied'
        }
        wait {
            if ($Scenario -eq 'store-delay' -and $requestSeconds -lt 15) { $global:LASTEXITCODE = 1; return }
            return 'ready'
        }
        annotate {
            if (-not $global:secretTestSource -or $command[2] -notmatch '^force-sync=\d+$') { throw 'Expected source before explicit synchronization' }
            if ($Scenario -eq 'trigger-failure') { $global:LASTEXITCODE = 1; return }
            $global:secretTestAnnotations++
            return 'annotated'
        }
        get {
            $name = $command[2]
            if ($namespace -eq 'chaimir-secrets') {
                if ($Scenario -eq 'concurrent-source') { ($global:secretTestSource.data.PSObject.Properties | Select-Object -First 1).Value = 'Y2hhbmdlZA==' }
                return ($global:secretTestSource | ConvertTo-Json -Depth 40 -Compress)
            }
            $mapping = @($global:secretTestFixtures.'external-secret' + $global:secretTestFixtures.'external-secret-middleware') |
                Where-Object { $_.metadata.namespace -eq $namespace -and ($_.metadata.name -eq $name -or $_.spec.target.name -eq $name) } |
                Select-Object -First 1
            if (-not $mapping) { throw 'Unknown target mapping' }
            $uid = "uid-$namespace-$($mapping.metadata.name)"
            if ($command[1] -eq 'externalsecret') {
                $ready = if ($Scenario -eq 'not-ready') { 'False' } else { 'True' }
                return (@{ metadata = @{ uid = $uid }; status = @{ conditions = @(@{ type = 'Ready'; status = $ready }) } } | ConvertTo-Json -Depth 10 -Compress)
            }
            $key = "$namespace/$name"
            if (-not $global:secretTestReads.ContainsKey($key)) { $global:secretTestReads[$key] = 0 }
            $global:secretTestReads[$key]++
            if ($Scenario -eq 'slow-response' -and $global:secretTestReads[$key] -eq 1) { [Threading.Thread]::Sleep(1200) }
            if ($Scenario -eq 'missing-target' -and $global:secretTestReads[$key] -eq 1) { return }
            if ($Scenario -eq 'invalid-response') { return 'not-json-SECRET_MARKER' }
            $data = @{}
            foreach ($field in $mapping.spec.data) { $data[$field.secretKey] = $global:secretTestSource.data.($field.remoteRef.property) }
            if ($Scenario -eq 'stale-ready' -or ($Scenario -eq 'delayed' -and $global:secretTestReads[$key] -eq 1)) {
                foreach ($field in @($data.Keys)) { $data[$field] = 'c3RhbGU=' }
            }
            if ($Scenario -eq 'extra-field') { $data['RETIRED_FIELD'] = 'b2xk' }
            $type = if ($mapping.spec.target.template.type) { $mapping.spec.target.template.type } else { 'Opaque' }
            if ($Scenario -eq 'wrong-type') { $type = 'wrong-type' }
            if ($Scenario -eq 'wrong-owner') { $uid = 'other-owner' }
            return (@{ type = $type; data = $data; metadata = @{ ownerReferences = @(@{ uid = $uid; controller = $true }) } } | ConvertTo-Json -Depth 40 -Compress)
        }
    }
    throw 'Unexpected kubectl command'
}
$status = 0
try {
    & (Join-Path $Repository 'deploy/scripts/configure-secret-source.ps1') `
        -SecretContractPath (Join-Path (Split-Path -Parent $Fixture) 'contract.env') `
        -SecretEnvPath (Join-Path (Split-Path -Parent $Fixture) 'input.env') `
        -PostgresCertificatePath (Join-Path (Split-Path -Parent $Fixture) 'postgres.crt') `
        -PostgresPrivateKeyPath (Join-Path (Split-Path -Parent $Fixture) 'postgres.key') `
        -TimeoutSeconds 1
} catch {
    $status = 1
    [Console]::Error.WriteLine($_.Exception.Message)
}
$summary = @{ writes = $global:secretTestWrites; annotations = $global:secretTestAnnotations; reads = $global:secretTestReads }
Write-Output ('TEST_RESULT=' + ($summary | ConvertTo-Json -Depth 5 -Compress))
exit $status
"""


class SecretSourceTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if not POWERSHELL:
            raise RuntimeError("PowerShell is required for secret synchronization tests")
        cls.temp = tempfile.TemporaryDirectory(prefix="chaimir-secret-test-")
        cls.work = Path(cls.temp.name)
        fixtures = {}
        for group in ("kubernetes-secret-store", "external-secret", "external-secret-middleware"):
            rendered = subprocess.run(["kubectl", "kustomize", str(ROOT / "deploy/config" / group)], check=True, capture_output=True, text=True)
            fixtures[group] = list(yaml.safe_load_all(rendered.stdout))
        cls.mapping_count = len(fixtures["external-secret"]) + len(fixtures["external-secret-middleware"])
        fixtures["expected-admin-name"] = base64.b64encode("NOT_A_CREDENTIAL_测试管理员".encode()).decode()
        (cls.work / "fixture.json").write_text(json.dumps(fixtures), encoding="utf-8")
        keys = [line.split("=", 1)[0].strip() for line in (ROOT / "deploy/config/secret.env.example").read_text(encoding="utf-8-sig").splitlines() if line.strip() and not line.lstrip().startswith("#")]
        cls.marker = "NOT_A_CREDENTIAL_TEST_INPUT"
        content = "\n".join(f"{key}=" + ("NOT_A_CREDENTIAL_测试管理员" if key == "BOOTSTRAP_ADMIN_NAME" else cls.marker) for key in keys)
        for name in ("contract.env", "input.env"):
            (cls.work / name).write_text(content, encoding="utf-8")
        for name in ("postgres.crt", "postgres.key"):
            (cls.work / name).write_text(cls.marker, encoding="ascii")
        (cls.work / "harness.ps1").write_text(HARNESS, encoding="utf-8-sig")

    @classmethod
    def tearDownClass(cls):
        cls.temp.cleanup()

    def run_scenario(self, scenario, success):
        process = subprocess.run([POWERSHELL, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", str(self.work / "harness.ps1"), "-Fixture", str(self.work / "fixture.json"), "-Scenario", scenario, "-Repository", str(ROOT)], capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=30)
        output = process.stdout + process.stderr
        self.assertEqual(process.returncode == 0, success, output)
        self.assertNotIn(self.marker, output)
        self.assertNotIn(base64.b64encode(self.marker.encode()).decode(), output)
        self.assertNotIn("SECRET_MARKER", output)
        if not success:
            if scenario in ("stale-ready", "wrong-owner", "wrong-type", "not-ready", "extra-field", "slow-response"):
                self.assertIn("等待本次密钥同步超时", output)
            elif scenario == "concurrent-source":
                self.assertIn("密钥源在同步期间发生变化", output)
            elif scenario == "missing-input":
                self.assertIn("密钥映射无法从本次输入推导", output)
            elif scenario in ("apply-failure", "native-error"):
                self.assertIn("更新密钥源失败", output)
            elif scenario == "trigger-failure":
                self.assertIn("触发密钥同步失败", output)
            elif scenario == "invalid-response":
                self.assertIn("响应不是有效 JSON", output)
        summary = next(line.removeprefix("TEST_RESULT=") for line in process.stdout.splitlines() if line.startswith("TEST_RESULT="))
        return json.loads(summary)

    def test_native_client_json_lines_format(self):
        config = self.work / "empty-kubeconfig.json"
        config.write_text(json.dumps({"apiVersion": "v1", "kind": "Config", "clusters": [], "contexts": [], "users": []}), encoding="utf-8")
        result = subprocess.run([
            "kubectl", "--kubeconfig", str(config), "--server=https://127.0.0.1:1", "--request-timeout=1s", "--token=offline-client-probe",
            "create", "configmap", "json-lines-probe", "--dry-run=client", "--from-literal=probe=ok",
            "-o", "jsonpath={@}{'\\n'}",
        ], capture_output=True, text=True, timeout=10)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(result.stdout.splitlines()), 1)
        self.assertEqual(json.loads(result.stdout)["data"], {"probe": "ok"})

    def test_current_input_is_synchronized(self):
        summary = self.run_scenario("current", True)
        self.assertEqual(summary["annotations"], self.mapping_count)
        self.assertTrue(all(count == 1 for count in summary["reads"].values()))

    def test_store_wait_covers_initial_readiness_delay(self):
        self.run_scenario("store-delay", True)

    def test_old_ready_does_not_acknowledge_stale_data(self):
        self.run_scenario("stale-ready", False)

    def test_delayed_target_recovers(self):
        summary = self.run_scenario("delayed", True)
        self.assertTrue(all(count >= 2 for count in summary["reads"].values()))

    def test_not_yet_created_target_recovers(self):
        self.run_scenario("missing-target", True)

    def test_ownership_type_readiness_and_retired_fields_are_checked(self):
        for scenario in ("wrong-owner", "wrong-type", "not-ready", "extra-field"):
            with self.subTest(scenario=scenario):
                self.run_scenario(scenario, False)

    def test_late_matching_response_does_not_report_success(self):
        self.run_scenario("slow-response", False)

    def test_changed_source_is_rejected(self):
        self.run_scenario("concurrent-source", False)

    def test_failures_and_malformed_responses_do_not_report_success(self):
        for scenario in ("apply-failure", "native-error", "trigger-failure", "invalid-response"):
            with self.subTest(scenario=scenario):
                self.run_scenario(scenario, False)

    def test_unknown_input_fails_before_writes(self):
        summary = self.run_scenario("missing-input", False)
        self.assertEqual(summary["writes"], 0)


if __name__ == "__main__":
    unittest.main()
