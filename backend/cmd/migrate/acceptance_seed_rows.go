// acceptance_seed_rows 按模块写入验收测试所需的业务夹具数据。
package main

import (
	"context"

	"fmt"
	"strings"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/modules/content"
	"chaimir/internal/modules/contest"
	"chaimir/internal/modules/experiment"
	"chaimir/internal/modules/judge"

	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/jsonx"

	"chaimir/internal/platform/storage"
	"chaimir/pkg/crypto"

	"github.com/jackc/pgx/v5"
)

const (
	acceptanceExperimentYear = 2026
	// 验收仿真会话挂在这个内置场景上,它由 sim.SyncBuiltinPackages 入库,此处只按 code 定位。
	acceptanceSimPackageCode    = "builtin__runtime-gas-metering"
	acceptanceSimPackageVersion = "1.0.0"
	acceptanceBattleItemCode    = "battle-reentrancy-duel"
)

func acceptanceContestSource(kind string, id int64) string {
	return fmt.Sprintf("contest:%04d:%s:%d", acceptanceExperimentYear, kind, id)
}

func acceptanceExperimentRefs() (sourceRef, scopeRef string) {
	id := acceptanceIDs.ExperimentInstance
	sourceRef = experiment.InstanceSourceRef(id, acceptanceExperimentYear)
	return sourceRef, experiment.InstanceScopeRef(sourceRef, id)
}

type acceptanceExperimentCheckpoint struct {
	submissionID, taskID int64
	id                   string
	score                int
	actual, assertion    string
}

func acceptanceExperimentCheckpoints() []acceptanceExperimentCheckpoint {
	return []acceptanceExperimentCheckpoint{
		{acceptanceIDs.CheckpointSubmissionA, acceptanceIDs.ExperimentJudgeTaskA, "withdraw-guard", 60, "公开测试套件中的存取款断言全部通过", "withdraw balance cannot be drained twice"},
		{acceptanceIDs.CheckpointSubmissionB, acceptanceIDs.ExperimentJudgeTaskB, "attack-regression", 40, "修复版本的攻击回归断言全部通过", "修复后攻击交易回滚"},
	}
}

// acceptanceContestComposition 返回解题赛、攻防赛和漏洞预验证共用的唯一运行时声明。
// 访问配置由调用方明确传入,镜像版本继续从受控证明清单推导,不维护第二套版本号。
func acceptanceContestComposition(refs acceptanceMaterialRefs, id string, profile contracts.SandboxAccessProfile) contracts.SandboxCompositionSpec {
	return contracts.SandboxCompositionSpec{
		ID: id,
		Runtimes: []contracts.CompositionRuntimeRef{{
			InstanceCode: "source-chain",
			Code:         "evm-foundry",
			ImageVersion: refs.FoundryVersion,
		}},

		AccessProfile: profile,
		InitCodeRef:   refs.InitCodeRef,
		InitScriptRef: refs.InitScriptRef,
	}
}

// seedTenantQuotaRow 写入租户沙箱配额,确保沙箱统计和创建流程使用真实配额表。
func seedTenantQuotaRow(ctx context.Context, tx pgx.Tx) error {
	return execJSON(ctx, tx, `
INSERT INTO tenant_quota (
	tenant_id, max_concurrent_sandbox, max_cpu, max_memory_mb,
	idle_timeout_min, max_lifetime_min, max_keepalive_min, max_snapshot_retention_min
) VALUES (
	$1,30,64,131072,45,240,120,10080
)
ON CONFLICT (tenant_id) DO UPDATE SET
	max_concurrent_sandbox=EXCLUDED.max_concurrent_sandbox,
	max_cpu=EXCLUDED.max_cpu,
	max_memory_mb=EXCLUDED.max_memory_mb,
	idle_timeout_min=EXCLUDED.idle_timeout_min,
	max_lifetime_min=EXCLUDED.max_lifetime_min,
	max_keepalive_min=EXCLUDED.max_keepalive_min,
	max_snapshot_retention_min=EXCLUDED.max_snapshot_retention_min`,
		acceptanceIDs.TenantID)
}

// seedSandboxRows 写入历史沙箱和工具行,用于沙箱详情、鉴权和历史记录查询。
func seedSandboxRows(ctx context.Context, tx pgx.Tx, refs acceptanceMaterialRefs, env acceptanceEnvironments) error {
	sourceRef, scopeRef := acceptanceExperimentRefs()
	archive, err := acceptanceExperimentArchive()
	if err != nil {
		return err
	}
	codeKey, err := acceptanceSandboxWorkspaceKey()
	if err != nil {
		return err
	}
	codeHash, err := crypto.DecodeSHA256Hex(crypto.SHA256Hex(archive))
	if err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO sandbox (
	id, tenant_id, source_ref, scope_ref, composition_digest, access_profile, owner_account_id, phase, status,
	snapshot_enabled, code_storage_key, code_hash, init_code_ref, init_script_ref, snapshot_ref, snapshot_domains,
	snapshot_created_at, snapshot_expire_at, keep_alive_until, expire_at
) VALUES (
		$1,$2,$11,$12,$8,1,$3,$4,$5,
		false,$9,$10,$6,$7,NULL,'[]'::jsonb,
	NULL,NULL,NULL,now() + interval '2 hours'
)
ON CONFLICT (id) DO UPDATE SET source_ref=EXCLUDED.source_ref, scope_ref=EXCLUDED.scope_ref, composition_digest=EXCLUDED.composition_digest, access_profile=EXCLUDED.access_profile, owner_account_id=EXCLUDED.owner_account_id, phase=EXCLUDED.phase, status=EXCLUDED.status, snapshot_enabled=EXCLUDED.snapshot_enabled, code_storage_key=EXCLUDED.code_storage_key, code_hash=EXCLUDED.code_hash, init_code_ref=EXCLUDED.init_code_ref, init_script_ref=EXCLUDED.init_script_ref, snapshot_ref=EXCLUDED.snapshot_ref, snapshot_domains=EXCLUDED.snapshot_domains, snapshot_created_at=EXCLUDED.snapshot_created_at, snapshot_expire_at=EXCLUDED.snapshot_expire_at, keep_alive_until=EXCLUDED.keep_alive_until, expire_at=EXCLUDED.expire_at, updated_at=now()`,
		acceptanceIDs.Sandbox, acceptanceIDs.TenantID, acceptanceIDs.StudentA, contracts.SandboxPhaseFullyReady, contracts.SandboxStatusDestroyed, refs.InitCodeRef, refs.InitScriptRef, env.experiment.Digest, codeKey, codeHash, sourceRef, scopeRef); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `DELETE FROM sandbox_access_grant WHERE tenant_id=$1 AND sandbox_id=$2`, acceptanceIDs.TenantID, acceptanceIDs.Sandbox); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `INSERT INTO sandbox_access_grant (tenant_id, sandbox_id, account_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, acceptanceIDs.TenantID, acceptanceIDs.Sandbox, acceptanceIDs.StudentB); err != nil {
		return err
	}
	return seedAcceptanceContestSandboxRows(ctx, tx, env)
}

// seedAcceptanceContestSandboxRows 写入竞赛历史执行环境,引用与业务 source_ref 和组合快照保持一致。
// 历史环境已按真实生命周期清理,因此只作为判题结果和提交记录的可追溯引用,不会冒充当前运行资源。
func seedAcceptanceContestSandboxRows(ctx context.Context, tx pgx.Tx, env acceptanceEnvironments) error {
	items := []struct {
		id        int64
		sourceRef string
		access    int16
		snapshot  contracts.SandboxCompositionSnapshot
	}{
		{acceptanceIDs.SandboxContestSolve, acceptanceContestSource("submission", acceptanceIDs.SolveSubmission), 2, env.solve},
		{acceptanceIDs.SandboxBattle, acceptanceContestSource("battle", acceptanceIDs.BattleMatch), 3, env.battle},
	}
	for _, item := range items {
		snapshot := item.snapshot
		if err := execJSON(ctx, tx, `
INSERT INTO sandbox (
    id, tenant_id, source_ref, scope_ref, composition_digest, access_profile, owner_account_id, phase, status,
    snapshot_enabled, code_storage_key, code_hash, init_code_ref, init_script_ref, snapshot_ref, snapshot_domains,
    snapshot_created_at, snapshot_expire_at, keep_alive_until, expire_at
) VALUES (
    $1,$2,$3,$3,$4,$5,$6,$7,$8,false,'',NULL,NULL,NULL,NULL,'[]'::jsonb,NULL,NULL,NULL,now() + interval '2 hours'
)
ON CONFLICT (id) DO UPDATE SET source_ref=EXCLUDED.source_ref, scope_ref=EXCLUDED.scope_ref, composition_digest=EXCLUDED.composition_digest,
    access_profile=EXCLUDED.access_profile, owner_account_id=EXCLUDED.owner_account_id,
    phase=EXCLUDED.phase, status=EXCLUDED.status,
    snapshot_enabled=EXCLUDED.snapshot_enabled, code_storage_key=EXCLUDED.code_storage_key, code_hash=NULL, init_code_ref=NULL,
    init_script_ref=NULL, snapshot_ref=NULL, snapshot_domains='[]'::jsonb, snapshot_created_at=NULL, snapshot_expire_at=NULL,
    keep_alive_until=NULL, expire_at=EXCLUDED.expire_at, updated_at=now()`,
			item.id, acceptanceIDs.TenantID, item.sourceRef, snapshot.Digest, item.access, acceptanceIDs.StudentA,
			contracts.SandboxPhaseFullyReady, contracts.SandboxStatusDestroyed); err != nil {
			return err
		}
		if err := execJSON(ctx, tx, `DELETE FROM sandbox_access_grant WHERE tenant_id=$1 AND sandbox_id=$2`, acceptanceIDs.TenantID, item.id); err != nil {
			return err
		}
	}
	return nil
}

// seedJudgeRows 写入教学与对抗赛的已完成判题任务和脱敏结果,用于详情、重判与回放测试。
func seedJudgeRows(ctx context.Context, tx pgx.Tx, refs acceptanceMaterialRefs, env acceptanceEnvironments) error {
	contestSubmissionHash, err := acceptanceContestAssetHash(refs.ContestSubmissionRef, refs)
	if err != nil {
		return err
	}
	experimentCode, err := acceptanceExperimentArchive()
	if err != nil {
		return err
	}
	experimentCodeHash := crypto.SHA256Hex(experimentCode)
	experimentCodeDigest, err := crypto.DecodeSHA256Hex(experimentCodeHash)
	if err != nil {
		return err
	}
	var contestVersionHash, battleVersionHash string
	if err := tx.QueryRow(ctx, `SELECT encode(version_hash, 'hex') FROM content_item WHERE tenant_id=$1 AND code=$2 AND version=$3`, acceptanceIDs.TenantID, "ctf-reentrancy-vault", "1.0.0").Scan(&contestVersionHash); err != nil {
		return fmt.Errorf("读取解题赛内容版本摘要失败: %w", err)
	}
	if err := tx.QueryRow(ctx, `SELECT encode(version_hash, 'hex') FROM content_item WHERE tenant_id=$1 AND code=$2 AND version=$3`, acceptanceIDs.TenantID, acceptanceBattleItemCode, "1.0.0").Scan(&battleVersionHash); err != nil {
		return fmt.Errorf("读取攻防赛内容版本摘要失败: %w", err)
	}
	instanceSource, _ := acceptanceExperimentRefs()
	for _, checkpoint := range acceptanceExperimentCheckpoints() {
		sourceRef := experiment.JudgeSubmissionSourceRef(instanceSource, checkpoint.submissionID, checkpoint.id)
		sanitizedRef := refs.ExperimentSanitizedARef
		if checkpoint.taskID == acceptanceIDs.ExperimentJudgeTaskB {
			sanitizedRef = refs.ExperimentSanitizedBRef
		}
		task := env.testcase
		task.ItemCode, task.ItemVersion, task.VersionHash = "ctf-reentrancy-vault", "1.0.0", contestVersionHash
		task.TraceID, task.SuiteRef = "trace-acceptance-experiment-"+checkpoint.id, refs.JudgeSuiteRef
		task.SanitizedCodeArchiveName, task.SanitizedCodeArchiveRef = "submission.tar", sanitizedRef
		task.MaxScore = int32(checkpoint.score)
		input, err := jsonb(task)
		if err != nil {
			return fmt.Errorf("编码实验检查点判题输入快照失败: %w", err)
		}
		if err := execJSON(ctx, tx, `
INSERT INTO judge_task (
    id, tenant_id, judger_id, source_ref, source_owner_id, source_course_id, source_scope,
    submitter_tenant_id, submitter_id, problem_ref, code_storage_key, code_hash, input_snapshot, composition_digest,
    target_sandbox_id, priority, status, retry_count, max_retries, created_at
) VALUES (
    $1,$2,(SELECT id FROM judger WHERE code='testcase-evm'),$3,$4,$5,2,$2,$6,'ctf-reentrancy-vault:1.0.0',
		$7,$8,$9,$12,NULL,5,$10,0,1,make_date($11, 6, 19)
)
ON CONFLICT (tenant_id, source_ref, problem_ref) DO UPDATE SET judger_id=EXCLUDED.judger_id, source_owner_id=EXCLUDED.source_owner_id, source_course_id=EXCLUDED.source_course_id, source_scope=EXCLUDED.source_scope, submitter_tenant_id=EXCLUDED.submitter_tenant_id, submitter_id=EXCLUDED.submitter_id, code_storage_key=EXCLUDED.code_storage_key, code_hash=EXCLUDED.code_hash, input_snapshot=EXCLUDED.input_snapshot, composition_digest=EXCLUDED.composition_digest, target_sandbox_id=EXCLUDED.target_sandbox_id, priority=EXCLUDED.priority, status=EXCLUDED.status, retry_count=EXCLUDED.retry_count, max_retries=EXCLUDED.max_retries, updated_at=now()`,
			checkpoint.taskID, acceptanceIDs.TenantID, sourceRef, acceptanceIDs.StudentA, acceptanceIDs.Course, acceptanceIDs.StudentA, refs.InitCodeRef, experimentCodeDigest, input, contracts.JudgeTaskStatusDone, acceptanceExperimentYear, task.CompositionSnapshot.Digest); err != nil {
			return err
		}
		checkpointDetails, err := jsonb([]contracts.JudgeResultDetail{{Case: checkpoint.id, Passed: true, ExpectedLabel: "实验检查点通过", Actual: checkpoint.actual}})
		if err != nil {
			return fmt.Errorf("编码实验检查点判题结果失败: %w", err)
		}
		if err := execJSON(ctx, tx, `
INSERT INTO judge_result (task_id, tenant_id, version, passed, score, max_score, details, judge_sandbox_id, judged_at, is_rejudge)
		VALUES ($1,$2,1,true,$3,$4,$5,910000000000001021,now(),false)
ON CONFLICT (tenant_id, task_id, version) DO UPDATE SET passed=EXCLUDED.passed, score=EXCLUDED.score, max_score=EXCLUDED.max_score, details=EXCLUDED.details, judge_sandbox_id=EXCLUDED.judge_sandbox_id, judged_at=EXCLUDED.judged_at, is_rejudge=EXCLUDED.is_rejudge`,
			checkpoint.taskID, acceptanceIDs.TenantID, checkpoint.score, checkpoint.score, checkpointDetails); err != nil {
			return err
		}
	}
	solve := env.testcase
	solve.ItemCode, solve.ItemVersion, solve.VersionHash = "ctf-reentrancy-vault", "1.0.0", contestVersionHash
	solve.TraceID, solve.SuiteRef = "trace-acceptance-contest-solve", refs.JudgeSuiteRef
	solve.SanitizedCodeArchiveName, solve.SanitizedCodeArchiveRef = "submission.tar", refs.ContestSanitizedRef
	solve.MaxScore, solve.Expectation = 100, map[string]any{"public": true}
	contestSubmissionDigest, err := crypto.DecodeSHA256Hex(contestSubmissionHash)
	if err != nil {
		return err
	}
	contestSolveInput, err := jsonb(solve)
	if err != nil {
		return fmt.Errorf("编码解题赛判题输入快照失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
INSERT INTO judge_task (
    id, tenant_id, judger_id, source_ref, source_owner_id, source_course_id, source_scope,
    submitter_tenant_id, submitter_id, problem_ref, code_storage_key, code_hash, input_snapshot, composition_digest,
    target_sandbox_id, priority, status, retry_count, max_retries
) VALUES (
	$1,$2,(SELECT id FROM judger WHERE code='testcase-evm'),$10,$3,0,3,$2,$4,'ctf-reentrancy-vault:1.0.0',
	$5,$6,$7,$9,NULL,8,$8,0,1
)
ON CONFLICT (tenant_id, source_ref, problem_ref) DO UPDATE SET judger_id=EXCLUDED.judger_id, source_owner_id=EXCLUDED.source_owner_id, source_course_id=EXCLUDED.source_course_id, source_scope=EXCLUDED.source_scope, submitter_tenant_id=EXCLUDED.submitter_tenant_id, submitter_id=EXCLUDED.submitter_id, code_storage_key=EXCLUDED.code_storage_key, code_hash=EXCLUDED.code_hash, input_snapshot=EXCLUDED.input_snapshot, composition_digest=EXCLUDED.composition_digest, target_sandbox_id=EXCLUDED.target_sandbox_id, priority=EXCLUDED.priority, status=EXCLUDED.status, retry_count=EXCLUDED.retry_count, max_retries=EXCLUDED.max_retries, updated_at=now()`,
		acceptanceIDs.ContestJudgeTask, acceptanceIDs.TenantID, acceptanceIDs.TeacherMain, acceptanceIDs.StudentA, refs.ContestSubmissionRef, contestSubmissionDigest, contestSolveInput, contracts.JudgeTaskStatusDone, solve.CompositionSnapshot.Digest, acceptanceContestSource("submission", acceptanceIDs.SolveSubmission)); err != nil {
		return err
	}
	contestSolveDetails, err := jsonb([]contracts.JudgeResultDetail{{Case: "public-visible-tests", Passed: true, ExpectedLabel: "公开判题套件通过", Actual: "全部公开断言通过"}})
	if err != nil {
		return fmt.Errorf("编码解题赛判题结果详情失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
INSERT INTO judge_result (task_id, tenant_id, version, passed, score, max_score, details, judge_sandbox_id, judged_at, is_rejudge)
		VALUES ($1,$2,1,true,100,100,$3,910000000000001031,now(),false)
ON CONFLICT (tenant_id, task_id, version) DO UPDATE SET passed=EXCLUDED.passed, score=EXCLUDED.score, max_score=EXCLUDED.max_score, details=EXCLUDED.details, judge_sandbox_id=EXCLUDED.judge_sandbox_id, judged_at=EXCLUDED.judged_at, is_rejudge=EXCLUDED.is_rejudge`,
		acceptanceIDs.ContestJudgeTask, acceptanceIDs.TenantID, contestSolveDetails); err != nil {
		return err
	}
	battle := env.onchain
	battle.ItemCode, battle.ItemVersion, battle.VersionHash = acceptanceBattleItemCode, "1.0.0", battleVersionHash
	battle.TraceID = "trace-acceptance-battle-judge"
	battle.SandboxSourceRef, battle.SandboxCompositionDigest = acceptanceContestSource("battle", acceptanceIDs.BattleMatch), env.battle.Digest
	battle.MaxScore, battle.Expectation = 1, acceptanceBattleJudgeExpectation()
	battleSnapshot, err := jsonb(battle)
	if err != nil {
		return fmt.Errorf("编码对抗判题输入快照失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
INSERT INTO judge_task (
	id, tenant_id, judger_id, source_ref, source_owner_id, source_course_id, source_scope,
	submitter_tenant_id, submitter_id, problem_ref, code_storage_key, code_hash, input_snapshot, composition_digest,
	target_sandbox_id, priority, status, retry_count, max_retries
) VALUES (
	$1,$2,(SELECT id FROM judger WHERE code='onchain-assert'),$9,$3,0,3,$2,$4,$7,
	'',NULL,$5,$8,910000000000001041,5,$6,0,0
)

ON CONFLICT (tenant_id, source_ref, problem_ref) DO UPDATE SET judger_id=EXCLUDED.judger_id, source_owner_id=EXCLUDED.source_owner_id, source_course_id=EXCLUDED.source_course_id, source_scope=EXCLUDED.source_scope, submitter_tenant_id=EXCLUDED.submitter_tenant_id, submitter_id=EXCLUDED.submitter_id, code_storage_key=EXCLUDED.code_storage_key, code_hash=EXCLUDED.code_hash, input_snapshot=EXCLUDED.input_snapshot, composition_digest=EXCLUDED.composition_digest, target_sandbox_id=EXCLUDED.target_sandbox_id, priority=EXCLUDED.priority, status=EXCLUDED.status, retry_count=EXCLUDED.retry_count, max_retries=EXCLUDED.max_retries, updated_at=now()`,
		acceptanceIDs.BattleJudgeTask, acceptanceIDs.TenantID, acceptanceIDs.TeacherMain, acceptanceIDs.StudentA, battleSnapshot, contracts.JudgeTaskStatusDone, acceptanceBattleItemCode+":1.0.0", battle.CompositionSnapshot.Digest, acceptanceContestSource("battle", acceptanceIDs.BattleMatch)); err != nil {
		return err
	}
	battleDetails, err := jsonb([]contracts.JudgeResultDetail{{Case: "攻击触发二次重入提款", Passed: true, ExpectedLabel: "攻击触发第二次提款,攻方获胜", Actual: "attack_win", Hint: "攻击交易完成并触发第二次提款,攻方获胜"}})
	if err != nil {
		return fmt.Errorf("编码对抗判题结果详情失败: %w", err)
	}
	battleReplay, err := jsonb(contracts.JudgeReplayTrace{Actions: acceptanceBattleReplayActions()})
	if err != nil {
		return fmt.Errorf("编码对抗判题回放轨迹失败: %w", err)
	}
	return execJSON(ctx, tx, `
INSERT INTO judge_result (task_id, tenant_id, version, passed, score, max_score, details, replay_trace, judge_sandbox_id, judged_at, is_rejudge)
	VALUES ($1,$2,1,true,1,1,$3,$4,910000000000001041,now() - interval '10 minutes',false)
ON CONFLICT (tenant_id, task_id, version) DO UPDATE SET passed=EXCLUDED.passed, score=EXCLUDED.score, max_score=EXCLUDED.max_score, details=EXCLUDED.details, replay_trace=EXCLUDED.replay_trace, judge_sandbox_id=EXCLUDED.judge_sandbox_id, judged_at=EXCLUDED.judged_at, is_rejudge=EXCLUDED.is_rejudge`,
		acceptanceIDs.BattleJudgeTask, acceptanceIDs.TenantID, battleDetails, battleReplay)
}

// seedContentRows 写入内容库、题库和试卷数据。
func seedContentRows(ctx context.Context, tx pgx.Tx, refs acceptanceMaterialRefs) error {
	bodyLab, err := jsonb(acceptanceExperimentTemplateBody(refs))
	if err != nil {
		return fmt.Errorf("编码实验内容正文失败: %w", err)
	}
	solveComposition := acceptanceContestComposition(refs, "contest:acceptance:solve", contracts.SandboxAccessContestSolve)
	battleComposition := acceptanceContestComposition(refs, "contest:acceptance:battle", contracts.SandboxAccessContestBattle)
	vulnComposition := acceptanceVulnerabilityComposition(refs)
	bodyContest, err := jsonb(map[string]any{
		"title":     "Reentrancy Vault 修复题",
		"scenario":  "给定存在外部调用顺序缺陷的简化金库合约,提交完整修复归档,使正常存取款继续可用并严格拒绝重入提款。",
		"statement": "请提交一个离线 Foundry 工程归档,必须包含 src/ReentrancyVault.sol。公开判题套件会验证正常存款、正常提款、重入尝试被拒绝以及既有资金不被改变;不得依赖网络或题外合约。",
		"objective": "完成 checks-effects-interactions 修复,保证提款状态先于外部转账更新,并保持余额账本与实际余额一致。",
		"submission_contract": map[string]any{
			"format":           "tar",
			"root_files":       []string{"foundry.toml", "src/ReentrancyVault.sol"},
			"required_sources": []string{"src/ReentrancyVault.sol"},
			"compiler":         "/usr/local/bin/solc-0.8.20",
			"offline":          true,
			"required_contract": map[string]any{
				"name":             "ReentrancyVault",
				"functions":        []string{"deposit() payable", "withdraw()"},
				"observable_state": []string{"balances(address)", "address.balance"},
			},
		},
		"init_contracts": []map[string]any{{
			"name":            "ReentrancyVault",
			"source_file":     "src/ReentrancyVault.sol",
			"initial_balance": "0",
			"initialization":  "由公开测试部署并通过 deposit 建立余额",
		}},
		"composition": solveComposition,
		"judge_config": map[string]any{
			"judger_code": "testcase-evm",
			"suite_ref":   refs.JudgeSuiteRef,
			"max_score":   100,
			"expectation": map[string]any{"public": true, "mode": "offline-public-suite"},
		},
	})
	if err != nil {
		return fmt.Errorf("编码竞赛题正文失败: %w", err)
	}
	bodyBattle, err := jsonb(map[string]any{
		"title":     "Reentrancy Vault 攻防对局题",
		"scenario":  "攻方提交攻击归档,守方提交防御归档;系统在隔离对局沙箱恢复双方参战物,执行真实部署、存款、攻击和提款交易,按攻击是否造成二次提款判定胜负。",
		"statement": "攻方必须提交可编译的攻击归档,守方必须提交可编译的防御归档。对局只使用题目锁定的 EVM 组合和离线工具链,回放保存全部链上动作、回执和材料摘要。攻击调用触发第二次提款表示攻方获胜;攻击调用可以正常完成但未发生第二次提款,且守方仍可正常提款,表示守方获胜。",
		"init_contracts": []map[string]any{{
			"name":        "VaultDefense",
			"role":        "defense",
			"source_file": "src/VaultDefense.sol",
			"functions":   []string{"deposit() payable", "withdraw()"},
		}, {
			"name":        "ReentrancyAttack",
			"role":        "attack",
			"source_file": "src/ReentrancyAttack.sol",
			"functions":   []string{"attack()"},
		}},
		"composition": battleComposition,
		"judge_config": map[string]any{
			"judger_code": "onchain-assert",
			"max_score":   1,
			"expectation": acceptanceBattleJudgeExpectation(),
		},
	})
	if err != nil {
		return fmt.Errorf("编码攻防题正文失败: %w", err)
	}
	bodyVuln, err := jsonb(acceptanceVulnerabilityDraftBody(vulnComposition))
	if err != nil {
		return fmt.Errorf("编码漏洞题正文失败: %w", err)
	}
	bodyTheory, err := jsonb(acceptanceTheoryBody())
	if err != nil {
		return fmt.Errorf("编码理论题正文失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
INSERT INTO content_category (id, tenant_id, parent_id, name, sort)
VALUES ($1,$2,NULL,'智能合约安全',10)
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, sort=EXCLUDED.sort`,
		acceptanceIDs.ContentCat, acceptanceIDs.TenantID); err != nil {
		return err
	}
	if err := upsertContentItem(ctx, tx, acceptanceIDs.ContentLab, "lab-reentrancy-foundry", "1.0.0", 1, "Foundry 可重入漏洞复现实验", 2, bodyLab, []string{"judge_config"}); err != nil {
		return err
	}
	if err := upsertContentItem(ctx, tx, acceptanceIDs.ContentContest, "ctf-reentrancy-vault", "1.0.0", 2, "Reentrancy Vault 修复题", 3, bodyContest, []string{"judge_config"}); err != nil {
		return err
	}
	if err := upsertContentItem(ctx, tx, acceptanceIDs.ContentBattle, acceptanceBattleItemCode, "1.0.0", 2, "Reentrancy Vault 攻防对局题", 3, bodyBattle, []string{"judge_config"}); err != nil {
		return err
	}
	if err := upsertContentItem(ctx, tx, acceptanceIDs.ContentVuln, "VULN-910000000000008042", "1.0.0", 2, "Vault withdraw 可重入漏洞", 1, bodyVuln, []string{"judge_config"}); err != nil {
		return err
	}
	if err := upsertContentItem(ctx, tx, acceptanceIDs.ContentTheory, "quiz-bft-safety-liveness", "1.0.0", 3, "BFT 安全性与活性理解题", 2, bodyTheory, []string{"answer", "explanation"}); err != nil {
		return err
	}
	criteria, err := jsonb(map[string]any{})
	if err != nil {
		return fmt.Errorf("编码试卷生成条件失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
INSERT INTO paper (id, tenant_id, name, author_id, gen_mode, gen_criteria)
VALUES ($1,$2,'区块链系统安全阶段测验',$3,1,$4)
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, author_id=EXCLUDED.author_id, gen_mode=EXCLUDED.gen_mode, gen_criteria=EXCLUDED.gen_criteria`,
		acceptanceIDs.Paper, acceptanceIDs.TenantID, acceptanceIDs.TeacherMain, criteria); err != nil {
		return err
	}
	for _, item := range []struct {
		itemID int64
		score  int
		seq    int
	}{
		{acceptanceIDs.ContentContest, 60, 1},
		{acceptanceIDs.ContentTheory, 40, 2},
	} {
		if err := execJSON(ctx, tx, `
INSERT INTO paper_item (tenant_id, paper_id, item_id, score, seq)
VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (tenant_id, paper_id, seq) DO UPDATE SET item_id=EXCLUDED.item_id, score=EXCLUDED.score`,
			acceptanceIDs.TenantID, acceptanceIDs.Paper, item.itemID, item.score, item.seq); err != nil {
			return err
		}
	}
	return nil
}

// acceptanceExperimentTemplateBody 构造可由 M7 引用的完整实验模板材料。
func acceptanceExperimentTemplateBody(refs acceptanceMaterialRefs) map[string]any {
	composition := acceptanceExperimentTemplateComposition(refs.FoundryVersion)
	return map[string]any{
		"description":     "使用 Foundry 在受控 EVM runtime 中复现可重入漏洞,完成 checks-effects-interactions 修复并提交实验报告。",
		"summary":         "使用 Foundry 复现可重入漏洞并完成修复。",
		"steps":           []string{"审计 withdraw 调用顺序", "编写攻击合约", "应用 checks-effects-interactions 修复"},
		"composition":     composition,
		"init_code_ref":   refs.InitCodeRef,
		"init_script_ref": refs.InitScriptRef,
		"sim_package_ref": map[string]any{"code": acceptanceSimPackageCode, "version": acceptanceSimPackageVersion},
		"judge_config": map[string]any{
			"checkpoints": []map[string]any{
				{"id": "withdraw-guard", "judger_code": "testcase-evm", "item_code": "ctf-reentrancy-vault", "item_version": "1.0.0", "score": 60, "mode": "fresh"},
				{"id": "attack-regression", "judger_code": "testcase-evm", "item_code": "ctf-reentrancy-vault", "item_version": "1.0.0", "score": 40, "mode": "fresh"},
			},
		},
	}
}

// acceptanceExperimentTemplateComposition 返回验收实验模板、实例和历史沙箱的共同组合声明。
func acceptanceExperimentTemplateComposition(foundryVersion string) contracts.SandboxCompositionSpec {
	return contracts.SandboxCompositionSpec{
		ID: "lab-foundry",
		Runtimes: []contracts.CompositionRuntimeRef{{
			InstanceCode: "source-chain",
			Code:         "evm-foundry",
			ImageVersion: foundryVersion,
		}},

		Tools:         []contracts.CompositionComponentRef{{Code: "code-server", Selection: "explicit"}},
		AccessProfile: contracts.SandboxAccessExperiment,
	}
}

// acceptanceTheoryBody 构造符合题库最终理论题契约的完整题面和答案材料。
func acceptanceTheoryBody() map[string]any {
	return map[string]any{
		"statement":   "在部分节点作恶时,拜占庭容错共识需要优先保证哪项性质?",
		"q_type":      "single_choice",
		"max_score":   40,
		"options":     []string{"只提高出块速度", "在部分节点作恶时仍保持一致性", "取消交易签名", "跳过网络传播"},
		"answer":      "在部分节点作恶时仍保持一致性",
		"explanation": "安全性要求诚实节点对同一高度保持一致状态;活性则要求在网络条件满足时继续推进,两者不能通过取消签名或跳过传播获得。",
	}
}

// upsertContentItem 幂等写入内容条目及正文。
func upsertContentItem(ctx context.Context, tx pgx.Tx, id int64, code, version string, itemType int16, title string, difficulty int16, body []byte, sensitive []string) error {
	decoded, err := jsonx.ObjectMapStrict(body)
	if err != nil {
		return err
	}
	item := content.Item{Code: code, Version: version, Type: itemType, Title: title, CategoryID: acceptanceIDs.ContentCat, Difficulty: difficulty, Tags: []string{"solidity", "security"}, KnowledgePoints: []string{"reentrancy", "smart-contract"}}
	versionHash, err := content.VersionHash(item, decoded, sensitive)
	if err != nil {
		return err
	}
	return execJSON(ctx, tx, `
INSERT INTO content_item (id, tenant_id, code, version, type, title, category_id, difficulty, tags, knowledge_points, author_id, author_type, visibility, status, version_hash, body, sensitive_fields)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,1,2,2,decode($12, 'hex'),$13,$14)
ON CONFLICT (id) DO UPDATE SET code=EXCLUDED.code, version=EXCLUDED.version, type=EXCLUDED.type, title=EXCLUDED.title, category_id=EXCLUDED.category_id, difficulty=EXCLUDED.difficulty, tags=EXCLUDED.tags, knowledge_points=EXCLUDED.knowledge_points, author_id=EXCLUDED.author_id, author_type=EXCLUDED.author_type, visibility=EXCLUDED.visibility, status=EXCLUDED.status, version_hash=EXCLUDED.version_hash, body=EXCLUDED.body, sensitive_fields=EXCLUDED.sensitive_fields, updated_at=now()`,
		id, acceptanceIDs.TenantID, item.Code, item.Version, item.Type, item.Title, item.CategoryID, item.Difficulty, item.Tags, item.KnowledgePoints, acceptanceIDs.TeacherMain, versionHash, body, sensitive)
}

// seedSemesterRows 在课程种子之前写入租户级学期事实。
func seedSemesterRows(ctx context.Context, tx pgx.Tx) error {
	return execJSON(ctx, tx, `
INSERT INTO semester (id, tenant_id, name, date_range, is_current)
VALUES ($1,$2,'2026-2027-1',daterange('2026-09-01'::date,'2027-01-15'::date,'[]'),true)
ON CONFLICT (tenant_id, name) DO UPDATE SET date_range=EXCLUDED.date_range, is_current=EXCLUDED.is_current`,
		acceptanceIDs.Semester, acceptanceIDs.TenantID)
}

// seedTeachingRows 写入课程、课节、作业、提交、讨论和课程成绩。
// 课程不写 cover_ref:种子只写库不往 ObjectStorage 放字节,编个引用会让封面「有引用但取不到」;
// 留空则走设计好的纸材质回落,真实封面在验收时经上传入口产生(同 seedAcceptanceTenant 的说明)。
func seedTeachingRows(ctx context.Context, tx pgx.Tx, refs acceptanceMaterialRefs) error {
	schedule, err := jsonb([]map[string]any{{"weekday": 2, "period": "13:30-15:05", "room": "链安实验室 A302"}})
	if err != nil {
		return fmt.Errorf("编码课程排课配置失败: %w", err)
	}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2027, 1, 15, 23, 59, 59, 0, time.UTC)
	if err := execJSON(ctx, tx, `
INSERT INTO course (id, tenant_id, teacher_id, name, description, type, difficulty, semester_id, credits, schedule, start_at, end_at, invite_code, status, visibility)
VALUES ($1,$2,$3,'区块链系统设计与安全实践','面向区块链工程专业的智能合约安全、链上验证与实验环境实践课程。',3,2,$4,3.0,$5,$6,$7,'CHAIN26A',3,1)
ON CONFLICT (id) DO UPDATE SET teacher_id=EXCLUDED.teacher_id, name=EXCLUDED.name, description=EXCLUDED.description, type=EXCLUDED.type, difficulty=EXCLUDED.difficulty, semester_id=EXCLUDED.semester_id, credits=EXCLUDED.credits, schedule=EXCLUDED.schedule, start_at=EXCLUDED.start_at, end_at=EXCLUDED.end_at, invite_code=EXCLUDED.invite_code, status=EXCLUDED.status, visibility=EXCLUDED.visibility, updated_at=now()`,
		acceptanceIDs.Course, acceptanceIDs.TenantID, acceptanceIDs.TeacherMain, acceptanceIDs.Semester, schedule, start, end); err != nil {
		return err
	}
	for _, chapter := range []struct {
		id    int64
		title string
		sort  int
	}{{acceptanceIDs.ChapterIntro, "区块链运行机制与智能合约安全基础", 1}, {acceptanceIDs.ChapterLab, "可重入漏洞复现、利用与修复", 2}} {
		if err := execJSON(ctx, tx, `
INSERT INTO chapter (id, tenant_id, course_id, title, sort)
VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (id) DO UPDATE SET course_id=EXCLUDED.course_id, title=EXCLUDED.title, sort=EXCLUDED.sort, is_deleted = false`,
			chapter.id, acceptanceIDs.TenantID, acceptanceIDs.Course, chapter.title, chapter.sort); err != nil {
			return err
		}
	}
	lessonIntro, err := jsonb(map[string]any{"markdown": "本节梳理交易、区块、状态机与合约调用的关系。"})
	if err != nil {
		return fmt.Errorf("编码导论课时内容失败: %w", err)
	}
	lessonLab, err := jsonb(map[string]any{"content_item_code": "lab-reentrancy-foundry", "content_item_version": "1.0.0"})
	if err != nil {
		return fmt.Errorf("编码实验课时内容失败: %w", err)
	}
	if err := upsertLesson(ctx, tx, acceptanceIDs.LessonIntro, acceptanceIDs.ChapterIntro, "交易生命周期与状态转换", 2, lessonIntro, 1); err != nil {
		return err
	}
	if err := upsertLesson(ctx, tx, acceptanceIDs.LessonLab, acceptanceIDs.ChapterLab, "Foundry 可重入漏洞实验", 4, lessonLab, 1); err != nil {
		return err
	}
	for _, studentID := range []int64{acceptanceIDs.StudentA, acceptanceIDs.StudentB, acceptanceIDs.StudentC} {
		if err := execJSON(ctx, tx, `
INSERT INTO course_member (tenant_id, course_id, student_id, join_mode)
VALUES ($1,$2,$3,1)
ON CONFLICT (tenant_id, course_id, student_id) DO UPDATE SET join_mode=EXCLUDED.join_mode`,
			acceptanceIDs.TenantID, acceptanceIDs.Course, studentID); err != nil {
			return err
		}
	}
	due := time.Date(2026, 10, 20, 23, 59, 59, 0, time.UTC)
	if err := execJSON(ctx, tx, `
INSERT INTO assignment (id, tenant_id, course_id, title, chapter_id, due_at, max_attempts, late_policy, late_penalty_kind, late_penalty_value, status)
VALUES ($1,$2,$3,'作业一: 拜占庭容错基础',$4,$5,3,2,2,10,1)
ON CONFLICT (id) DO UPDATE SET course_id=EXCLUDED.course_id, title=EXCLUDED.title, chapter_id=EXCLUDED.chapter_id, due_at=EXCLUDED.due_at, max_attempts=EXCLUDED.max_attempts, late_policy=EXCLUDED.late_policy, late_penalty_kind=EXCLUDED.late_penalty_kind, late_penalty_value=EXCLUDED.late_penalty_value`,
		acceptanceIDs.Assignment, acceptanceIDs.TenantID, acceptanceIDs.Course, acceptanceIDs.ChapterLab, due); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO assignment_item (tenant_id, assignment_id, item_id, score, seq)
VALUES ($1,$2,(SELECT id FROM content_item WHERE tenant_id=$1 AND code='quiz-bft-safety-liveness' AND version='1.0.0'),40,1)
ON CONFLICT (tenant_id, assignment_id, seq) DO UPDATE SET item_id=EXCLUDED.item_id, score=EXCLUDED.score`,
		acceptanceIDs.TenantID, acceptanceIDs.Assignment); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE assignment SET status=2 WHERE tenant_id=$1 AND id=$2 AND status=1`, acceptanceIDs.TenantID, acceptanceIDs.Assignment); err != nil {
		return err
	}
	submissionRef, err := jsonb(map[string]any{"answers": map[string]any{ids.Format(int64(acceptanceIDs.AssignmentItemSeq)): "在部分节点作恶时仍保持一致性"}})
	if err != nil {
		return fmt.Errorf("编码理论题作答失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
INSERT INTO submission (id, tenant_id, assignment_id, student_id, attempt_no, content_ref, comment, submitted_at)
VALUES ($1,$2,$3,$4,1,$5,'答案正确,符合拜占庭安全性要求。','2026-10-20 23:59:58+00')
ON CONFLICT (tenant_id, assignment_id, student_id, attempt_no) DO UPDATE SET content_ref=EXCLUDED.content_ref, comment=EXCLUDED.comment, submitted_at=EXCLUDED.submitted_at`,
		acceptanceIDs.SubmissionA, acceptanceIDs.TenantID, acceptanceIDs.Assignment, acceptanceIDs.StudentA, submissionRef); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO submission_judge_outbox(tenant_id,submission_id,assignment_item_seq,assignment_id,status,score,completed_at)
 VALUES($1,$2,$3,$4,3,40,'2026-10-20T23:59:59Z')
 ON CONFLICT(tenant_id,submission_id,assignment_item_seq) DO UPDATE SET status=3,score=40,completed_at=EXCLUDED.completed_at,last_error=NULL`,
		acceptanceIDs.TenantID, acceptanceIDs.SubmissionA, acceptanceIDs.AssignmentItemSeq, acceptanceIDs.Assignment); err != nil {
		return err
	}

	draft, err := jsonb(map[string]any{ids.Format(int64(acceptanceIDs.AssignmentItemSeq)): ""})
	if err != nil {
		return fmt.Errorf("编码作业草稿失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
INSERT INTO submission_draft (tenant_id, assignment_id, student_id, content)
VALUES ($1,$2,$3,$4)
ON CONFLICT (tenant_id, assignment_id, student_id) DO UPDATE SET content=EXCLUDED.content, updated_at=now()`,
		acceptanceIDs.TenantID, acceptanceIDs.Assignment, acceptanceIDs.StudentB, draft); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO lesson_progress (tenant_id, lesson_id, student_id, status, duration_sec)
VALUES ($1,$2,$3,3,1800)
ON CONFLICT (tenant_id, lesson_id, student_id) DO UPDATE SET status=EXCLUDED.status, duration_sec=EXCLUDED.duration_sec, updated_at=now()`,
		acceptanceIDs.TenantID, acceptanceIDs.LessonIntro, acceptanceIDs.StudentA); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO discussion_post (id, tenant_id, course_id, author_id, content, is_pinned)
VALUES ($1,$2,$3,$4,'重入攻击复现时请先确认验收链快照已重置,避免旧状态影响断言。',true)
ON CONFLICT (id) DO UPDATE SET content=EXCLUDED.content, is_pinned=EXCLUDED.is_pinned, is_deleted = false`,
		acceptanceIDs.Discussion, acceptanceIDs.TenantID, acceptanceIDs.Course, acceptanceIDs.TeacherAssist); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO announcement (id, tenant_id, course_id, title, content, is_pinned)
VALUES ($1,$2,$3,'实验环境维护窗口','本周五 22:00 至 23:00 将更新 Foundry 基础镜像,已启动环境不受影响。',true)
ON CONFLICT (id) DO UPDATE SET title=EXCLUDED.title, content=EXCLUDED.content, is_pinned=EXCLUDED.is_pinned`,
		acceptanceIDs.CourseNotice, acceptanceIDs.TenantID, acceptanceIDs.Course); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
UPDATE course_member SET review_rating=5, review_comment='实验步骤和链上验证目标清晰,适合复盘安全漏洞。',
    reviewed_at=COALESCE(reviewed_at,now())
WHERE tenant_id=$1 AND course_id=$2 AND student_id=$3`,
		acceptanceIDs.TenantID, acceptanceIDs.Course, acceptanceIDs.StudentA); err != nil {
		return err
	}

	// 上方课程 upsert 已持有行锁；重跑种子不触碰已锁定的成绩。
	var gradesLocked bool
	if err := tx.QueryRow(ctx, "SELECT grades_locked FROM course WHERE tenant_id=$1 AND id=$2",
		acceptanceIDs.TenantID, acceptanceIDs.Course).Scan(&gradesLocked); err != nil {
		return err
	}
	if gradesLocked {
		return nil
	}
	weights, err := jsonb([]map[string]any{{"source_type": 1, "source_ref": ids.Format(acceptanceIDs.Assignment), "weight": 100}})
	if err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `UPDATE course SET grade_weights=$3 WHERE tenant_id=$1 AND id=$2`,
		acceptanceIDs.TenantID, acceptanceIDs.Course, weights); err != nil {
		return err
	}

	return execJSON(ctx, tx, `
INSERT INTO course_grade (tenant_id, course_id, student_id, auto_total, override_total)
VALUES ($1,$2,$3,40.00,NULL)
ON CONFLICT (tenant_id, course_id, student_id) DO UPDATE SET auto_total=EXCLUDED.auto_total, override_total=EXCLUDED.override_total, updated_at=now()`,
		acceptanceIDs.TenantID, acceptanceIDs.Course, acceptanceIDs.StudentA)
}

// upsertLesson 幂等写入课程课节。
func upsertLesson(ctx context.Context, tx pgx.Tx, id, chapterID int64, title string, contentType int16, contentRef []byte, sort int) error {
	return execJSON(ctx, tx, `
INSERT INTO lesson (id, tenant_id, chapter_id, title, content_type, content_ref, sort)
VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT (id) DO UPDATE SET chapter_id=EXCLUDED.chapter_id, title=EXCLUDED.title, content_type=EXCLUDED.content_type, content_ref=EXCLUDED.content_ref, sort=EXCLUDED.sort, is_deleted = false`,
		id, acceptanceIDs.TenantID, chapterID, title, contentType, contentRef, sort)
}

// acceptanceExperimentComponents 构造与 M7 最终领域模型一致的验收组件 JSON。
func acceptanceExperimentComponents(envComposition contracts.SandboxCompositionSnapshot, refs acceptanceMaterialRefs) ([]byte, error) {
	envID := envComposition.Spec.ID
	return jsonb(map[string]any{
		"envs": []map[string]any{{
			"composition_digest":         envComposition.Digest,
			"init_code_ref":              refs.InitCodeRef,
			"init_script_ref":            refs.InitScriptRef,
			"snapshot_enabled":           false,
			"snapshot_retention_minutes": 0,
			"keep_alive":                 true,
			"keep_alive_minutes":         60,
		}},
		"checkpoints": []map[string]any{
			{"id": "withdraw-guard", "item_code": "ctf-reentrancy-vault", "item_version": "1.0.0", "score": 60, "mode": "fresh", "env_id": envID},
			{"id": "attack-regression", "item_code": "ctf-reentrancy-vault", "item_version": "1.0.0", "score": 40, "mode": "fresh", "env_id": envID},
		},
		"sims": []map[string]any{{
			"id": "gas-metering", "package_code": acceptanceSimPackageCode, "version": acceptanceSimPackageVersion,
			"seed": 2026061901, "params": map[string]any{"gas_limit": 42_000, "scenario": "classroom-demo"},
		}},
		"stages": []map[string]any{
			{"stage": 1, "title": "漏洞复现与修复", "description": "使用 Foundry 复现可重入攻击并完成修复。", "components": map[string]any{"envs": []string{envID}, "sims": []string{"gas-metering"}}},
		},
	})
}

// acceptanceVulnerabilityComposition 在编译快照前加入初始化，草稿与实际执行使用同一声明。
func acceptanceVulnerabilityComposition(refs acceptanceMaterialRefs) contracts.SandboxCompositionSpec {
	composition := acceptanceContestComposition(refs, "contest:acceptance:vulnerability", contracts.SandboxAccessVulnerabilityPrevalidate)
	composition.InitChainSteps = []contracts.CompositionChainStep{
		{RuntimeInstance: "source-chain", Op: "deploy", Payload: map[string]any{"contract_ref": "vault", "compile": true, "project_dir": "/workspace", "artifact": "out/ReentrancyVault.sol/ReentrancyVault.json"}},
		{RuntimeInstance: "source-chain", Op: "tx", Payload: map[string]any{"target_ref": "vault", "data": "0xd0e30db0", "value": "2000000000000000000"}},
		{RuntimeInstance: "source-chain", Op: "deploy", Payload: map[string]any{"contract_ref": "attack", "compile": true, "project_dir": "/workspace", "artifact": "out/ReentrancyProbe.sol/ReentrancyProbe.json", "constructor_args": []map[string]any{{"type": "address", "target_ref": "vault"}}}},
	}
	return composition
}

// acceptanceVulnerabilityDraftBody 构造题面、预验证攻击与断言；初始化由组合唯一提供。
func acceptanceVulnerabilityDraftBody(composition contracts.SandboxCompositionSpec) map[string]any {
	assertion := map[string]any{
		"label":          "攻击应触发两次重入回调",
		"target":         "counter:last",
		"field":          "value",
		"op":             "eq",
		"value":          2,
		"expected_label": "重入计数应为 2",
	}
	return map[string]any{
		"scenario":    "在受控 EVM runtime 中验证可重入漏洞修复前后的链上行为。",
		"statement":   "阅读 src/ReentrancyVault.sol 与 src/ReentrancyProbe.sol,在受控实验环境中复现先转账后更新余额导致的重入漏洞。初始化将部署金库并注入 2 ETH,再部署攻击探针。正向用例向探针投入 1 ETH 并调用 attack(),预期重入计数为 2;反向用例不执行攻击,计数应为 0。根据链上断言与交易回放确认两种状态,再按检查、更新状态、外部交互的顺序修复金库并重新验证。",
		"contract":    "src/ReentrancyVault.sol",
		"weakness":    "external call before balance update",
		"composition": composition,
		"positive_steps": []map[string]any{
			{"op": "tx", "payload": map[string]any{"target_ref": "attack", "data": "0x9e5faafc", "value": "1000000000000000000"}},
		},
		"assertions": []map[string]any{assertion},
		"judge_config": map[string]any{
			"judger_code": "onchain-assert",
			"max_score":   100,
			"expectation": map[string]any{"assertions": []map[string]any{assertion}},
		},
	}
}

// acceptanceVulnerabilityPrevalidateDetail 构造与真实预验证接口一致的双向断言结果。
// 题面断言和执行结果是两个不同的数据契约,不能把题面配置直接当成验证结果返回。
func acceptanceVulnerabilityPrevalidateDetail() map[string]any {
	return map[string]any{
		"positive": map[string]any{
			"passed": true,
			"assertions": []map[string]any{{
				"case":           "攻击应触发两次重入回调",
				"passed":         true,
				"expected_label": "重入计数应为 2",
				"actual":         "2",
				"hint":           "",
			}},
		},
		"negative": map[string]any{
			"passed": true,
			"assertions": []map[string]any{{
				"case":           "攻击应触发两次重入回调",
				"passed":         true,
				"expected_label": "重入计数应为 2",
				"actual":         "0",
				"hint":           "",
			}},
		},
	}
}

// acceptanceBattleJudgeExpectation 统一对抗赛公开正文和已完成判题快照的链上步骤与胜负断言。
func acceptanceBattleJudgeExpectation() map[string]any {
	return map[string]any{
		"chain_steps": acceptanceBattleChainSteps(),
		"assertions": []map[string]any{{
			"label":          "攻击应触发二次重入提款",
			"target":         "counter:last",
			"field":          "value",
			"op":             "eq",
			"value":          2,
			"expected_label": "攻击触发第二次提款,攻方获胜",
		}},
	}
}

// acceptanceBattleChainSteps 构造由 M3 在对局沙箱中真实执行的完整攻防序列。
func acceptanceBattleChainSteps() []map[string]any {
	return []map[string]any{
		{"op": "deploy", "payload": map[string]any{"contract_ref": "defense", "compile": true, "project_dir": "/workspace/battle/defense", "artifact": "out/VaultDefense.sol/VaultDefense.json"}},
		{"op": "tx", "payload": map[string]any{"target_ref": "defense", "data": "0xd0e30db0", "value": "1000000000000000000"}},
		{"op": "deploy", "payload": map[string]any{"contract_ref": "attack", "compile": true, "project_dir": "/workspace/battle/attack", "artifact": "out/ReentrancyAttack.sol/ReentrancyAttack.json", "constructor_args": []map[string]any{{"type": "address", "target_ref": "defense"}}}},
		{"op": "tx", "payload": map[string]any{"target_ref": "attack", "data": "0x9e5faafc", "value": "1000000000000000000"}},
		{"op": "tx", "payload": map[string]any{"target_ref": "defense", "data": "0x3ccfd60b"}},
	}
}

// seedExperimentRows 写入实验定义、分组、实例、检查点和报告。
func seedExperimentRows(ctx context.Context, tx pgx.Tx, refs acceptanceMaterialRefs, envComposition contracts.SandboxCompositionSnapshot, reportBucket string) error {
	groupConfig, err := jsonb(map[string]any{"size": 2, "roles": []string{"leader", "member"}})
	if err != nil {
		return fmt.Errorf("编码实验分组配置失败: %w", err)
	}
	components, err := acceptanceExperimentComponents(envComposition, refs)
	if err != nil {
		return fmt.Errorf("编码实验组件配置失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
	INSERT INTO experiment (id, tenant_id, course_id, author_id, template_item_id, name, description, components, collab_mode, group_config, require_report, wizard_step, status)
	VALUES ($1,$2,$3,$4,(SELECT id FROM content_item WHERE tenant_id=$2 AND code='lab-reentrancy-foundry' AND version='1.0.0'),'可重入漏洞攻防实验','学生需要复现攻击、完成修复并提交报告。',$5,2,$6,true,4,2)
	ON CONFLICT (id) DO UPDATE SET course_id=EXCLUDED.course_id, author_id=EXCLUDED.author_id, template_item_id=EXCLUDED.template_item_id, name=EXCLUDED.name, description=EXCLUDED.description, components=EXCLUDED.components, collab_mode=EXCLUDED.collab_mode, group_config=EXCLUDED.group_config, require_report=EXCLUDED.require_report, wizard_step=EXCLUDED.wizard_step, status=EXCLUDED.status, updated_at=now()`,
		acceptanceIDs.Experiment, acceptanceIDs.TenantID, acceptanceIDs.Course, acceptanceIDs.TeacherMain, components, groupConfig); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO experiment_group (id, tenant_id, experiment_id, name)
VALUES ($1,$2,$3,'第一小组: Vault 审计')
ON CONFLICT (id) DO UPDATE SET experiment_id=EXCLUDED.experiment_id, name=EXCLUDED.name`,
		acceptanceIDs.ExperimentGroup, acceptanceIDs.TenantID, acceptanceIDs.Experiment); err != nil {
		return err
	}
	for _, member := range []struct {
		studentID int64
		role      string
	}{{acceptanceIDs.StudentA, "leader"}, {acceptanceIDs.StudentB, "member"}} {
		if err := execJSON(ctx, tx, `
INSERT INTO group_member (tenant_id, group_id, student_id, role)
VALUES ($1,$2,$3,$4)
ON CONFLICT (tenant_id, group_id, student_id) DO UPDATE SET role=EXCLUDED.role`,
			acceptanceIDs.TenantID, acceptanceIDs.ExperimentGroup, member.studentID, member.role); err != nil {
			return err
		}
	}
	sandboxRefs, err := jsonb([]experiment.SandboxRef{{
		ComponentID:      envComposition.Spec.ID,
		Stage:            1,
		SandboxID:        ids.ID(acceptanceIDs.Sandbox),
		RuntimeInstances: envComposition.Spec.RuntimeInstances(),
		Tools: []experiment.SandboxToolDTO{{
			Code:     "code-server",
			Kind:     3,
			Endpoint: "/api/v1/sandbox/sandboxes/910000000000001021/tools/code-server/",
			Status:   1,
		}},
	}})
	if err != nil {
		return fmt.Errorf("编码实验沙箱引用失败: %w", err)
	}
	// 使用实验模块的稳定引用类型生成快照,避免验收数据绕过正式 JSON 契约后发生字段漂移。
	simRefs, err := jsonb([]experiment.SimSessionRef{{
		ComponentID: "gas-metering",
		Stage:       1,
		SessionID:   ids.ID(acceptanceIDs.SimSession),
		PackageCode: acceptanceSimPackageCode,
		Version:     acceptanceSimPackageVersion,
		Compute:     "browser",
	}})
	if err != nil {
		return fmt.Errorf("编码实验仿真引用失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
	INSERT INTO experiment_instance (id, tenant_id, experiment_id, owner_account_id, group_id, generation_id, sandbox_refs, sim_session_refs, status, started_at, finished_at)
		VALUES ($1,$2,$3,$4,$5,$1,$6,$7,4,$8,now())
	ON CONFLICT (id) DO UPDATE SET experiment_id=EXCLUDED.experiment_id, owner_account_id=EXCLUDED.owner_account_id, group_id=EXCLUDED.group_id, generation_id=EXCLUDED.generation_id, started_at=EXCLUDED.started_at, sandbox_refs=EXCLUDED.sandbox_refs, sim_session_refs=EXCLUDED.sim_session_refs, status=EXCLUDED.status, finished_at=EXCLUDED.finished_at, last_active_at=now()`,
		acceptanceIDs.ExperimentInstance, acceptanceIDs.TenantID, acceptanceIDs.Experiment, acceptanceIDs.StudentA, acceptanceIDs.ExperimentGroup, sandboxRefs, simRefs, time.Date(acceptanceExperimentYear, time.January, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		return err
	}
	for _, checkpoint := range acceptanceExperimentCheckpoints() {
		detail, err := jsonb(map[string]any{"assertion": checkpoint.assertion, "passed_cases": 8, "total_cases": 8})
		if err != nil {
			return fmt.Errorf("编码实验检查点 %s 详情失败: %w", checkpoint.id, err)
		}
		if err := execJSON(ctx, tx, `
INSERT INTO checkpoint_result (submission_id, tenant_id, instance_id, checkpoint_id, judge_task_id, passed, score, detail_ref, binding_output)
VALUES ($1,$2,$3,$4,$5,true,$6,$7,$8)
ON CONFLICT (tenant_id, instance_id, checkpoint_id) DO UPDATE SET judge_task_id=EXCLUDED.judge_task_id, passed=EXCLUDED.passed, score=EXCLUDED.score, detail_ref=EXCLUDED.detail_ref, binding_output=EXCLUDED.binding_output, judged_at=now()`,
			checkpoint.submissionID, acceptanceIDs.TenantID, acceptanceIDs.ExperimentInstance, checkpoint.id, checkpoint.taskID, checkpoint.score, judge.ResultRef(checkpoint.taskID, acceptanceExperimentYear), detail); err != nil {
			return err
		}
	}
	reportRef, err := acceptanceExperimentReportRef(reportBucket)
	if err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO experiment_report (tenant_id, instance_id, student_id, content_ref, manual_score, comment)
VALUES ($1,$2,$3,$4,28.50,'报告对调用栈和余额变化分析完整。')
ON CONFLICT (tenant_id, instance_id, student_id) DO UPDATE SET content_ref=EXCLUDED.content_ref, manual_score=EXCLUDED.manual_score, comment=EXCLUDED.comment, submitted_at=now()`,
		acceptanceIDs.TenantID, acceptanceIDs.ExperimentInstance, acceptanceIDs.StudentA, reportRef); err != nil {
		return err
	}
	return execJSON(ctx, tx, `
INSERT INTO experiment_event_outbox (id,tenant_id,experiment_id,aggregate_id,event_revision,subject,payload)
SELECT $1,e.tenant_id,e.id,i.id,1,1,
    jsonb_build_object('event_id',$1::bigint::text,'tenant_id',e.tenant_id,'trace_id','trace-acceptance-experiment-score',
        'experiment_id',e.id,'experiment_name',e.name,'course_id',COALESCE(e.course_id,0),
        'source_revision',(extract(epoch FROM e.updated_at)*1000000)::bigint,'available',e.status=2 ,
        'instance_id',i.id,'student_id',i.owner_account_id,
        'student_ids',CASE WHEN i.group_id IS NULL THEN jsonb_build_array(i.owner_account_id)
            ELSE (SELECT jsonb_agg(g.student_id ORDER BY g.student_id) FROM group_member g WHERE g.tenant_id=i.tenant_id AND g.group_id=i.group_id) END,
        'score',COALESCE((SELECT score FROM experiment_instance_score WHERE tenant_id=i.tenant_id AND instance_id=i.id),0),'score_revision',1,'scored_at',i.finished_at,
        'source_max_score',COALESCE((SELECT sum((cp->>'score')::numeric) FROM jsonb_array_elements(e.components->'checkpoints') cp),0)+CASE WHEN e.require_report THEN 100 ELSE 0 END,
        'max_score',COALESCE((SELECT sum((cp->>'score')::numeric) FROM jsonb_array_elements(e.components->'checkpoints') cp),0)
            +CASE WHEN e.require_report THEN 100*CASE WHEN i.group_id IS NULL THEN 1 ELSE (SELECT count(*) FROM group_member g WHERE g.tenant_id=i.tenant_id AND g.group_id=i.group_id) END ELSE 0 END,
        'pending',EXISTS(SELECT 1 FROM experiment_report r WHERE r.tenant_id=i.tenant_id AND r.instance_id=i.id AND r.manual_score IS NULL))
FROM experiment e JOIN experiment_instance i ON i.tenant_id=e.tenant_id AND i.experiment_id=e.id
WHERE e.tenant_id=$2 AND e.id=$3 AND i.id=$4
ON CONFLICT DO NOTHING`,
		acceptanceIDs.ExperimentEventOutbox, acceptanceIDs.TenantID, acceptanceIDs.Experiment, acceptanceIDs.ExperimentInstance)
}

// seedSimRows 写入验收用的仿真会话、动作、检查点和分享码。
//
// 内置仿真包不在此写入:它是平台交付物,由 `sim.SyncBuiltinPackages` 从
// `@chaimir/sim-sdk` 导出的清单入库(见 cmd/migrate/main.go 的 seed)。验收夹具只按 code
// 定位已入库的包 —— 在这里再抄一份包清单会与前端标准库漂移(曾漂移出 6 个包与三个错键名)。
func seedSimRows(ctx context.Context, tx pgx.Tx) error {
	sourceRef, scopeRef := acceptanceExperimentRefs()
	var packageID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM sim_package WHERE code = $1 AND version = $2`,
		acceptanceSimPackageCode, acceptanceSimPackageVersion).Scan(&packageID); err != nil {
		return fmt.Errorf("验收夹具需要内置仿真包 %s@%s,请先执行 migrate-and-seed: %w", acceptanceSimPackageCode, acceptanceSimPackageVersion, err)
	}
	params, err := jsonb(map[string]any{"gas_limit": 42_000, "scenario": "classroom-demo"})
	if err != nil {
		return fmt.Errorf("编码仿真初始化参数失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
	INSERT INTO sim_session (id, tenant_id, package_id, source_ref, scope_ref, owner_account_id, seed, init_params, status)
	VALUES ($1,$2,$3,$6,$7,$4,2026061901,$5,1)
	ON CONFLICT (id) DO UPDATE SET package_id=EXCLUDED.package_id, source_ref=EXCLUDED.source_ref, scope_ref=EXCLUDED.scope_ref, owner_account_id=EXCLUDED.owner_account_id, seed=EXCLUDED.seed, init_params=EXCLUDED.init_params, status=EXCLUDED.status`,
		acceptanceIDs.SimSession, acceptanceIDs.TenantID, packageID, acceptanceIDs.StudentA, params, sourceRef, scopeRef); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `DELETE FROM sim_session_access_grant WHERE tenant_id=$1 AND session_id=$2`, acceptanceIDs.TenantID, acceptanceIDs.SimSession); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `INSERT INTO sim_session_access_grant (tenant_id, session_id, account_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, acceptanceIDs.TenantID, acceptanceIDs.SimSession, acceptanceIDs.StudentB); err != nil {
		return err
	}
	payload, err := jsonb(map[string]any{})
	if err != nil {
		return fmt.Errorf("编码仿真动作载荷失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
INSERT INTO sim_action_log (tenant_id, session_id, seq, at_tick, event_type, payload)
VALUES ($1,$2,1,1,'advance',$3)
ON CONFLICT (tenant_id, session_id, seq) DO UPDATE SET at_tick=EXCLUDED.at_tick, event_type=EXCLUDED.event_type, payload=EXCLUDED.payload`,
		acceptanceIDs.TenantID, acceptanceIDs.SimSession, payload); err != nil {
		return err
	}
	return execJSON(ctx, tx, `
INSERT INTO sim_share (tenant_id, session_id, code, expire_at)
VALUES ($1,$2,'GASMETER26',now() + interval '30 days')
ON CONFLICT (code) DO UPDATE SET session_id=EXCLUDED.session_id, expire_at=EXCLUDED.expire_at`,
		acceptanceIDs.TenantID, acceptanceIDs.SimSession)
}

// seedApplicationRows 写入平台入驻审核页所需的待审核、已驳回和已开通申请。
// 这些是平台层全局夹具,只在 SaaS 验收种子中写入,不进入学校私有化数据。
func seedApplicationRows(ctx context.Context, tx pgx.Tx, cipher *crypto.Cipher, hmacKey []byte) error {
	var reviewerID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM platform_admin WHERE status = 1 ORDER BY id LIMIT 1`).Scan(&reviewerID); err != nil {
		return fmt.Errorf("读取入驻申请验收审核人失败: %w", err)
	}
	applications := []struct {
		id, tenantID                          int64
		school, contact, phone, email, reason string
		typ, status                           int16
	}{
		{acceptanceIDs.ApplicationPending, 0, "东陆区块链职业学院", "周宁", "13900001401", "apply-pending@acceptance.chaimir.io", "", 2, 1},
		{acceptanceIDs.ApplicationRejected, 0, "南岭智能工程学院", "陈默", "13900001402", "apply-rejected@acceptance.chaimir.io", "联系人信息未能完成核验,请补充材料后重新提交。", 1, 3},
		{acceptanceIDs.ApplicationApproved, acceptanceIDs.TenantID, "华东链安实验学院", "林老师", "13900001403", "apply-approved@acceptance.chaimir.io", "", 1, 2},
	}
	for _, application := range applications {
		reviewedBy := int64(0)
		if application.status != 1 {
			reviewedBy = reviewerID
		}
		phoneEnc, phoneHash, err := crypto.ProtectPhone(cipher, hmacKey, application.phone)
		if err != nil {
			return err
		}
		emailEnc, err := cipher.Encrypt([]byte(application.email))
		if err != nil {
			return err
		}
		emailHash, err := crypto.HMACSHA256(hmacKey, strings.ToLower(application.email))
		if err != nil {
			return err
		}
		if err := execJSON(ctx, tx, `
INSERT INTO tenant_application (id, school_name, school_type, contact_name, contact_phone_enc, contact_phone_hash, contact_email_enc, contact_email_hash, status, reject_reason, reviewed_by, tenant_id, reviewed_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10::varchar,''),NULLIF($11::bigint,0),NULLIF($12::bigint,0),CASE WHEN $9::smallint=1 THEN NULL ELSE now() END)
ON CONFLICT (id) DO UPDATE SET school_name=EXCLUDED.school_name, school_type=EXCLUDED.school_type,
contact_name=EXCLUDED.contact_name, contact_phone_enc=EXCLUDED.contact_phone_enc,
contact_phone_hash=EXCLUDED.contact_phone_hash, contact_email_enc=EXCLUDED.contact_email_enc,
contact_email_hash=EXCLUDED.contact_email_hash, status=EXCLUDED.status, reject_reason=EXCLUDED.reject_reason,
reviewed_by=EXCLUDED.reviewed_by, tenant_id=EXCLUDED.tenant_id, reviewed_at=EXCLUDED.reviewed_at`,
			application.id, application.school, application.typ, application.contact, phoneEnc, phoneHash,
			emailEnc, emailHash, application.status, application.reason, reviewedBy, application.tenantID); err != nil {
			return err
		}
	}
	return nil
}

// seedContestRows 写入解题赛、队伍、提交、榜单和漏洞题素材。
func seedContestRows(ctx context.Context, tx pgx.Tx, refs acceptanceMaterialRefs, env acceptanceEnvironments) error {
	solveSnapshot, battleSnapshot := env.solve, env.battle
	contestSubmissionRef, err := storage.ParseObjectRef(refs.ContestSubmissionRef)
	if err != nil {
		return fmt.Errorf("解析解题赛提交对象引用失败: %w", err)
	}
	battleEntryAHash, err := acceptanceContestAssetHash(refs.BattleEntryARef, refs)
	if err != nil {
		return err
	}
	battleEntryBHash, err := acceptanceContestAssetHash(refs.BattleEntryBRef, refs)
	if err != nil {
		return err
	}
	battleEntryADigest, err := crypto.DecodeSHA256Hex(battleEntryAHash)
	if err != nil {
		return err
	}
	battleEntryBDigest, err := crypto.DecodeSHA256Hex(battleEntryBHash)
	if err != nil {
		return err
	}
	signupStart := time.Date(2026, 8, 1, 8, 0, 0, 0, time.UTC)
	signupEnd := time.Date(2026, 8, 30, 18, 0, 0, 0, time.UTC)
	start := time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 31, 17, 0, 0, 0, time.UTC)
	if err := execJSON(ctx, tx, `
INSERT INTO contest (id, tenant_id, organizer_id, name, mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status)
VALUES ($1,$2,$3,'2026 链安新生攻防挑战赛',1,1,$4,$5,$6,$7,30,1)
ON CONFLICT (id) DO UPDATE SET organizer_id=EXCLUDED.organizer_id, name=EXCLUDED.name, mode=EXCLUDED.mode, team_mode=EXCLUDED.team_mode, signup_start=EXCLUDED.signup_start, signup_end=EXCLUDED.signup_end, start_at=EXCLUDED.start_at, end_at=EXCLUDED.end_at, freeze_minutes=EXCLUDED.freeze_minutes, status=EXCLUDED.status, updated_at=now()`,
		acceptanceIDs.Contest, acceptanceIDs.TenantID, acceptanceIDs.TeacherMain, signupStart, signupEnd, start, end); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
	INSERT INTO contest_problem (tenant_id, contest_id, item_id, score, seq, composition_digest)
	VALUES ($1,$2,(SELECT id FROM content_item WHERE tenant_id=$1 AND code='ctf-reentrancy-vault' AND version='1.0.0'),500,1,$3)
	ON CONFLICT (tenant_id, contest_id, item_id) DO UPDATE SET score=EXCLUDED.score, seq=EXCLUDED.seq, composition_digest=EXCLUDED.composition_digest`,
		acceptanceIDs.TenantID, acceptanceIDs.Contest, solveSnapshot.Digest); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO contest_problem (tenant_id, contest_id, item_id, score, seq)
VALUES ($1,$2,(SELECT id FROM content_item WHERE tenant_id=$1 AND code='quiz-bft-safety-liveness' AND version='1.0.0'),40,2)
ON CONFLICT (tenant_id, contest_id, item_id) DO UPDATE SET score=EXCLUDED.score, seq=EXCLUDED.seq`,
		acceptanceIDs.TenantID, acceptanceIDs.Contest); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `UPDATE contest SET status=3 WHERE tenant_id=$1 AND id=$2`, acceptanceIDs.TenantID, acceptanceIDs.Contest); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO team (id, tenant_id, contest_id, name, invite_code, status)
VALUES ($1,$2,$3,'赵一航个人队','ZA2026',2)
ON CONFLICT (id) DO UPDATE SET contest_id=EXCLUDED.contest_id, name=EXCLUDED.name, invite_code=EXCLUDED.invite_code, status=EXCLUDED.status`,
		acceptanceIDs.TeamA, acceptanceIDs.TenantID, acceptanceIDs.Contest); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO team_member (tenant_id, team_id, account_id, member_tenant_id, is_leader)
VALUES ($1,$2,$3,$1,true)
ON CONFLICT (tenant_id, team_id, member_tenant_id, account_id) DO UPDATE SET is_leader=EXCLUDED.is_leader`,
		acceptanceIDs.TenantID, acceptanceIDs.TeamA, acceptanceIDs.StudentA); err != nil {
		return err
	}
	contentRef, err := jsonb(map[string]any{"bucket": contestSubmissionRef.Bucket, "key": contestSubmissionRef.Key})
	if err != nil {
		return fmt.Errorf("编码竞赛提交内容引用失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
	INSERT INTO solve_submission (id, tenant_id, contest_id, problem_seq, team_id, submitter_tenant_id, submitter_id, content_ref, judge_task_id, judge_status, passed, score, sandbox_id, submitted_at)
		VALUES ($1,$2,$3,$4,$5,$2,$6,$7,$8,2,true,500,910000000000001031,'2026-01-01T00:00:00Z')
	ON CONFLICT (id) DO UPDATE SET submitter_tenant_id=EXCLUDED.submitter_tenant_id, submitter_id=EXCLUDED.submitter_id, content_ref=EXCLUDED.content_ref, judge_task_id=EXCLUDED.judge_task_id, judge_status=EXCLUDED.judge_status, passed=EXCLUDED.passed, score=EXCLUDED.score, sandbox_id=EXCLUDED.sandbox_id`,
		acceptanceIDs.SolveSubmission, acceptanceIDs.TenantID, acceptanceIDs.Contest, int32(1), acceptanceIDs.TeamA, acceptanceIDs.StudentA, contentRef, acceptanceIDs.ContestJudgeTask); err != nil {
		return err
	}
	snapshotAt := end
	ranking, err := jsonb([]map[string]any{{"rank": 1, "team_id": ids.Format(acceptanceIDs.TeamA), "score": 500, "solved_count": 1, "last_solve_at": snapshotAt}})
	if err != nil {
		return fmt.Errorf("编码竞赛排行榜快照失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
UPDATE contest SET archived_ranking=$3, archived_at=now() WHERE tenant_id=$1 AND id=$2`,
		acceptanceIDs.TenantID, acceptanceIDs.Contest, ranking); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO contest (id, tenant_id, organizer_id, name, mode, match_mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status)
VALUES ($1,$2,$3,'2026 链安攻防验收赛',2,2,1,$4,$5,$6,$7,0,1)
ON CONFLICT (id) DO UPDATE SET organizer_id=EXCLUDED.organizer_id, name=EXCLUDED.name, mode=EXCLUDED.mode, match_mode=EXCLUDED.match_mode, team_mode=EXCLUDED.team_mode, signup_start=EXCLUDED.signup_start, signup_end=EXCLUDED.signup_end, start_at=EXCLUDED.start_at, end_at=EXCLUDED.end_at, freeze_minutes=EXCLUDED.freeze_minutes, status=EXCLUDED.status, updated_at=now()`,
		acceptanceIDs.BattleContest, acceptanceIDs.TenantID, acceptanceIDs.TeacherMain,
		time.Date(2026, 8, 1, 8, 0, 0, 0, time.UTC), time.Date(2026, 8, 30, 18, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 31, 17, 0, 0, 0, time.UTC)); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
	INSERT INTO contest_problem (tenant_id, contest_id, item_id, score, battle_rule, seq, composition_digest)
	VALUES ($1,$2,(SELECT id FROM content_item WHERE tenant_id=$1 AND code=$4 AND version='1.0.0'),100,1,1,$3)
	ON CONFLICT (tenant_id, contest_id, item_id) DO UPDATE SET score=EXCLUDED.score, battle_rule=EXCLUDED.battle_rule, seq=EXCLUDED.seq, composition_digest=EXCLUDED.composition_digest`,
		acceptanceIDs.TenantID, acceptanceIDs.BattleContest, battleSnapshot.Digest, acceptanceBattleItemCode); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `UPDATE contest SET status=3 WHERE tenant_id=$1 AND id=$2`, acceptanceIDs.TenantID, acceptanceIDs.BattleContest); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO team (id, tenant_id, contest_id, name, invite_code, status)
VALUES ($1,$2,$3,'回放验收队 A','RPA2026',2)
ON CONFLICT (id) DO UPDATE SET contest_id=EXCLUDED.contest_id, name=EXCLUDED.name, invite_code=EXCLUDED.invite_code, status=EXCLUDED.status`,
		acceptanceIDs.BattleTeamA, acceptanceIDs.TenantID, acceptanceIDs.BattleContest); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO team (id, tenant_id, contest_id, name, invite_code, status)
VALUES ($1,$2,$3,'回放验收队 B','RPB2026',2)
ON CONFLICT (id) DO UPDATE SET contest_id=EXCLUDED.contest_id, name=EXCLUDED.name, invite_code=EXCLUDED.invite_code, status=EXCLUDED.status`,
		acceptanceIDs.BattleTeamB, acceptanceIDs.TenantID, acceptanceIDs.BattleContest); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO team_member (tenant_id, team_id, account_id, member_tenant_id, is_leader)
VALUES ($1,$2,$3,$1,true)
ON CONFLICT (tenant_id, team_id, member_tenant_id, account_id) DO UPDATE SET is_leader=EXCLUDED.is_leader`,
		acceptanceIDs.TenantID, acceptanceIDs.BattleTeamA, acceptanceIDs.StudentA); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO team_member (tenant_id, team_id, account_id, member_tenant_id, is_leader)
VALUES ($1,$2,$3,$1,true)
ON CONFLICT (tenant_id, team_id, member_tenant_id, account_id) DO UPDATE SET is_leader=EXCLUDED.is_leader`,
		acceptanceIDs.TenantID, acceptanceIDs.BattleTeamB, acceptanceIDs.StudentB); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO battle_entry (id, tenant_id, contest_id, problem_seq, team_id, role, artifact_ref, artifact_hash, version_no, submitted_at)
	VALUES ($1,$2,$3,$4,$5,2, $6,$7,1,now() - interval '20 minutes')
	ON CONFLICT (id) DO UPDATE SET contest_id=EXCLUDED.contest_id, problem_seq=EXCLUDED.problem_seq, team_id=EXCLUDED.team_id, role=EXCLUDED.role, artifact_ref=EXCLUDED.artifact_ref, artifact_hash=EXCLUDED.artifact_hash, version_no=EXCLUDED.version_no, submitted_at=EXCLUDED.submitted_at`,
		acceptanceIDs.BattleEntryA, acceptanceIDs.TenantID, acceptanceIDs.BattleContest, int32(1), acceptanceIDs.BattleTeamA, refs.BattleEntryARef, battleEntryADigest); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO battle_entry (id, tenant_id, contest_id, problem_seq, team_id, role, artifact_ref, artifact_hash, version_no, submitted_at)
	VALUES ($1,$2,$3,$4,$5,1, $6,$7,1,now() - interval '19 minutes')
	ON CONFLICT (id) DO UPDATE SET contest_id=EXCLUDED.contest_id, problem_seq=EXCLUDED.problem_seq, team_id=EXCLUDED.team_id, role=EXCLUDED.role, artifact_ref=EXCLUDED.artifact_ref, artifact_hash=EXCLUDED.artifact_hash, version_no=EXCLUDED.version_no, submitted_at=EXCLUDED.submitted_at`,
		acceptanceIDs.BattleEntryB, acceptanceIDs.TenantID, acceptanceIDs.BattleContest, int32(1), acceptanceIDs.BattleTeamB, refs.BattleEntryBRef, battleEntryBDigest); err != nil {
		return err
	}
	// 历史夹具固定为 A 攻方胜;胜负、积分变化和榜单共用这一份历史结果。
	// 这些数值描述该历史对局,不替代正式撮合读取的环境配置或真实比赛验收。
	outcome := contest.BattleScoreDeltaDTO{
		TeamAID: ids.ID(acceptanceIDs.BattleTeamA), TeamBID: ids.ID(acceptanceIDs.BattleTeamB),
		RatingABefore: 1200, RatingBBefore: 1200, RatingAAfter: 1216, RatingBAfter: 1184,
		DeltaA: 16, DeltaB: -16, KFactor: 32, Result: contest.BattleResultAWin,
	}
	if err := execJSON(ctx, tx, `
	INSERT INTO battle_match (id, tenant_id, contest_id, problem_seq, entry_a_id, entry_b_id, sandbox_id, judge_task_id, result, rating_a_before, rating_b_before, rating_delta, k_factor, replay_ref, status, matched_at, finished_at)
	VALUES ($1,$2,$3,$4,$5,$6,910000000000001041,$7,$8,$9,$10,$11,$12,NULL,3,'2026-01-01T00:00:00Z','2026-01-01T00:08:00Z')
	ON CONFLICT (id) DO UPDATE SET contest_id=EXCLUDED.contest_id, problem_seq=EXCLUDED.problem_seq, entry_a_id=EXCLUDED.entry_a_id, entry_b_id=EXCLUDED.entry_b_id, sandbox_id=EXCLUDED.sandbox_id, judge_task_id=EXCLUDED.judge_task_id, result=EXCLUDED.result, rating_a_before=EXCLUDED.rating_a_before, rating_b_before=EXCLUDED.rating_b_before, rating_delta=EXCLUDED.rating_delta, k_factor=EXCLUDED.k_factor, status=EXCLUDED.status, matched_at=EXCLUDED.matched_at, finished_at=EXCLUDED.finished_at`,
		acceptanceIDs.BattleMatch, acceptanceIDs.TenantID, acceptanceIDs.BattleContest, int32(1), acceptanceIDs.BattleEntryA, acceptanceIDs.BattleEntryB, acceptanceIDs.BattleJudgeTask, outcome.Result, outcome.RatingABefore, outcome.RatingBBefore, outcome.DeltaA, outcome.KFactor); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
	INSERT INTO battle_rating (tenant_id, contest_id, team_id, score)
	VALUES ($1,$2,$3,$4)
	ON CONFLICT (tenant_id, contest_id, team_id) DO UPDATE SET score=EXCLUDED.score`,
		acceptanceIDs.TenantID, acceptanceIDs.BattleContest, acceptanceIDs.BattleTeamA, outcome.RatingAAfter); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
	INSERT INTO battle_rating (tenant_id, contest_id, team_id, score)
	VALUES ($1,$2,$3,$4)
	ON CONFLICT (tenant_id, contest_id, team_id) DO UPDATE SET score=EXCLUDED.score`,
		acceptanceIDs.TenantID, acceptanceIDs.BattleContest, acceptanceIDs.BattleTeamB, outcome.RatingBAfter); err != nil {
		return err
	}
	sourceConfig, err := jsonb(map[string]any{"source": "teacher-curated", "license": "internal-training"})
	if err != nil {
		return fmt.Errorf("编码竞赛来源配置失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
INSERT INTO vuln_source (id, tenant_id, type, name, config, default_level, enabled, last_sync_at)
VALUES ($1,$2,3,'校内智能合约漏洞案例库',$3,2,true,now())
ON CONFLICT (id) DO UPDATE SET type=EXCLUDED.type, name=EXCLUDED.name, config=EXCLUDED.config, default_level=EXCLUDED.default_level, enabled=EXCLUDED.enabled, last_sync_at=EXCLUDED.last_sync_at
WHERE vuln_source.tenant_id IS NOT DISTINCT FROM EXCLUDED.tenant_id`,
		acceptanceIDs.VulnSource, acceptanceIDs.TenantID, sourceConfig); err != nil {
		return err
	}
	draftBody, err := jsonb(map[string]any{})
	if err != nil {
		return fmt.Errorf("编码竞赛草稿正文失败: %w", err)
	}
	prevalidateDetail, err := jsonb(acceptanceVulnerabilityPrevalidateDetail())
	if err != nil {
		return fmt.Errorf("编码漏洞题预验证详情失败: %w", err)
	}
	return execJSON(ctx, tx, `
INSERT INTO vuln_problem (id, tenant_id, source_id, external_ref, title, level, runtime_mode, draft_body, prevalidate_status, prevalidate_detail, composition_digest, content_item_id)
VALUES ($1,$2,$3,'CL-REENTRANCY-2026-001','Vault withdraw 可重入漏洞',1,1,$4,2,$5,NULL,(SELECT id FROM content_item WHERE tenant_id=$2 AND code='VULN-910000000000008042' AND version='1.0.0'))
ON CONFLICT (id) DO UPDATE SET source_id=EXCLUDED.source_id, external_ref=EXCLUDED.external_ref, title=EXCLUDED.title, level=EXCLUDED.level, runtime_mode=EXCLUDED.runtime_mode, draft_body=EXCLUDED.draft_body, prevalidate_status=EXCLUDED.prevalidate_status, prevalidate_detail=EXCLUDED.prevalidate_detail, composition_digest=EXCLUDED.composition_digest, content_item_id=EXCLUDED.content_item_id, updated_at=now()`,
		acceptanceIDs.VulnProblem, acceptanceIDs.TenantID, acceptanceIDs.VulnSource, draftBody, prevalidateDetail)
}

// seedContestReplayRows 绑定已写入对象存储的历史回放归档引用。
func seedContestReplayRows(ctx context.Context, tx pgx.Tx, replayRef string) error {
	return execJSON(ctx, tx, `
UPDATE battle_match
SET replay_ref=$2
WHERE tenant_id=$1 AND id=$3`, acceptanceIDs.TenantID, replayRef, acceptanceIDs.BattleMatch)
}

// seedNotifyRows 写入公告、站内信、偏好和已读状态。
func seedNotifyRows(ctx context.Context, tx pgx.Tx) error {
	if err := execJSON(ctx, tx, `
INSERT INTO system_announcement (id, tenant_id, title, content, target_roles, publisher_id, expire_at)
VALUES ($1,$2,'链安实验周安排','本周实验重点为可重入漏洞复现、链上断言和修复报告提交。',NULL,$3,now() + interval '45 days')
ON CONFLICT (id) DO UPDATE SET title=EXCLUDED.title, content=EXCLUDED.content, target_roles=EXCLUDED.target_roles, publisher_id=EXCLUDED.publisher_id, expire_at=EXCLUDED.expire_at`,
		acceptanceIDs.SystemAnnouncement, acceptanceIDs.TenantID, acceptanceIDs.SchoolAdmin); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO notification (id, tenant_id, receiver_id, type, title, content, link, source_ref)
VALUES ($1,$2,$3,'assignment.published','新作业已发布','区块链系统设计与安全实践发布了作业一,请在截止前完成。','/student/courses/910000000000005001/assignments/910000000000005031','assignment:2026:published:acceptance')
ON CONFLICT (id) DO UPDATE SET receiver_id=EXCLUDED.receiver_id, type=EXCLUDED.type, title=EXCLUDED.title, content=EXCLUDED.content, link=EXCLUDED.link, is_read=FALSE, is_deleted = false`,
		acceptanceIDs.NotificationA, acceptanceIDs.TenantID, acceptanceIDs.StudentA); err != nil {
		return err
	}
	return execJSON(ctx, tx, `
INSERT INTO announcement_read (tenant_id, announcement_id, account_id)
VALUES ($1,$2,$3)
ON CONFLICT (tenant_id, announcement_id, account_id) DO NOTHING`,
		acceptanceIDs.TenantID, acceptanceIDs.SystemAnnouncement, acceptanceIDs.StudentA)
}

func seedContentUsageRows(ctx context.Context, tx pgx.Tx) error {
	return execJSON(ctx, tx, `
WITH refs AS (
    SELECT a.tenant_id, 'teaching.assignment'::text AS scope,
           format('teaching:%s:assignment:%s', extract(year FROM a.created_at)::int, a.id) AS source,
           content.code, content.version
    FROM assignment a JOIN assignment_item i ON i.tenant_id=a.tenant_id AND i.assignment_id=a.id
    JOIN content_item content ON content.tenant_id=i.tenant_id AND content.id=i.item_id
    WHERE a.tenant_id=$1 AND a.id=$2
    UNION
    SELECT e.tenant_id, 'experiment.definition',
           format('experiment:%s:definition:%s', extract(year FROM e.created_at)::int, e.id), content.code, content.version
    FROM experiment e JOIN content_item content ON content.tenant_id=e.tenant_id AND content.id=e.template_item_id
    WHERE e.tenant_id=$1 AND e.id=$3
    UNION
    SELECT e.tenant_id, 'experiment.definition',
           format('experiment:%s:definition:%s', extract(year FROM e.created_at)::int, e.id), cp->>'item_code', cp->>'item_version'
    FROM experiment e CROSS JOIN LATERAL jsonb_array_elements(e.components->'checkpoints') cp
    WHERE e.tenant_id=$1 AND e.id=$3
    UNION
    SELECT c.tenant_id, 'contest.contest',
           format('contest:%s:contest:%s', extract(year FROM c.created_at)::int, c.id), content.code, content.version
    FROM contest c JOIN contest_problem p ON p.tenant_id=c.tenant_id AND p.contest_id=c.id
    JOIN content_item content ON content.tenant_id=p.tenant_id AND content.id=p.item_id
    WHERE c.tenant_id=$1 AND c.id IN ($4,$5)
)
INSERT INTO content_usage_ref (tenant_id,item_id,source_scope,source_ref)
SELECT refs.tenant_id,i.id,refs.scope,refs.source FROM refs
JOIN content_item i ON i.tenant_id=refs.tenant_id AND i.code=refs.code AND i.version=refs.version
ON CONFLICT (tenant_id,source_scope,source_ref,item_id) DO NOTHING`,
		acceptanceIDs.TenantID, acceptanceIDs.Assignment, acceptanceIDs.Experiment, acceptanceIDs.Contest, acceptanceIDs.BattleContest)
}

// seedGradeRows 写入成绩中心等级、学期、审核、申诉、预警和成绩单。
func seedGradeRows(ctx context.Context, tx pgx.Tx, reportBucket string) error {
	mapping, err := jsonb([]map[string]any{{"min": 90, "grade": "A", "gpa": 4.0}, {"min": 80, "grade": "B", "gpa": 3.0}, {"min": 60, "grade": "C", "gpa": 2.0}, {"min": 0, "grade": "F", "gpa": 0.0}})
	if err != nil {
		return fmt.Errorf("编码等级映射失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
INSERT INTO grade_level_config (id, tenant_id, name, mapping, fail_count, min_gpa, is_default)
VALUES ($1,$2,'四分制等级换算',$3,1,2,true)
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, mapping=EXCLUDED.mapping, fail_count=EXCLUDED.fail_count, min_gpa=EXCLUDED.min_gpa, is_default=EXCLUDED.is_default`,
		acceptanceIDs.GradeLevel, acceptanceIDs.TenantID, mapping); err != nil {
		return err
	}
	// 关闭同一验收课程上一次浏览器回归留下的未完成申诉,恢复可重复提交的基线。
	if err := execJSON(ctx, tx, `
UPDATE grade_appeal
SET status=4, handler_id=$5, result_comment='验收种子已取消上一轮未完成申诉。', handled_at=now(), unlock_revision=NULL
WHERE tenant_id=$1 AND student_id=$2 AND course_id=$3 AND status IN (1,2) AND id<>$4`,
		acceptanceIDs.TenantID, acceptanceIDs.StudentA, acceptanceIDs.Course, acceptanceIDs.GradeAppeal, acceptanceIDs.SchoolAdmin); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO grade_review (id, tenant_id, course_id, semester_id, submitter_id, reviewer_id, status, comment, reviewed_at)
VALUES ($1,$2,$3,$4,$5,$6,2,'验收课程成绩已审核锁定。',now())
ON CONFLICT (id) DO UPDATE SET semester_id=EXCLUDED.semester_id, submitter_id=EXCLUDED.submitter_id, reviewer_id=EXCLUDED.reviewer_id, status=EXCLUDED.status, comment=EXCLUDED.comment, reviewed_at=EXCLUDED.reviewed_at`,
		acceptanceIDs.GradeReview, acceptanceIDs.TenantID, acceptanceIDs.Course, acceptanceIDs.Semester, acceptanceIDs.TeacherMain, acceptanceIDs.SchoolAdmin); err != nil {
		return err
	}
	// 历史完成申诉引用真实解锁修订;最终审核再以更大修订锁定课程。
	if err := execJSON(ctx, tx, `
	WITH existing AS MATERIALIZED (
	 SELECT revision FROM grade_lock_outbox
	 WHERE tenant_id=$1 AND review_id=$2 AND course_id=$3 AND NOT locked
	   AND reason='acceptance_appeal' AND trace_id='acceptance_seed'
	 ORDER BY revision DESC LIMIT 1
	), updated AS (
	 UPDATE grade_lock_outbox AS outbox
	 SET locked=false, status=3, failed_at=NULL, lease_token='', lease_until=NULL
	 FROM existing WHERE outbox.revision=existing.revision
	 RETURNING outbox.revision
	), inserted AS (
	 INSERT INTO grade_lock_outbox(tenant_id,review_id,course_id,locked,reason,trace_id,status)
	 SELECT $1,$2,$3,false,'acceptance_appeal','acceptance_seed',3
	 WHERE NOT EXISTS (SELECT 1 FROM updated)
	 RETURNING revision
	)
	SELECT revision FROM updated UNION ALL SELECT revision FROM inserted`,
		acceptanceIDs.TenantID, acceptanceIDs.GradeReview, acceptanceIDs.Course); err != nil {
		return err
	}
	// 初始审核与M6课程投影使用同一持久修订,避免已有及未来成绩出现解锁种子。
	if err := execJSON(ctx, tx, `
WITH existing AS MATERIALIZED (
 SELECT revision FROM grade_lock_outbox
 WHERE tenant_id=$1 AND review_id=$2 AND course_id=$3 AND locked
   AND reason='acceptance_seed' AND trace_id='acceptance_seed'
 ORDER BY revision DESC LIMIT 1
), updated AS (
 UPDATE grade_lock_outbox AS outbox
 SET locked=true
 FROM existing WHERE outbox.revision=existing.revision
 RETURNING outbox.revision
), inserted AS (
 INSERT INTO grade_lock_outbox(tenant_id,review_id,course_id,locked,reason,trace_id,status)
 SELECT $1,$2,$3,true,'acceptance_seed','acceptance_seed',3
 WHERE NOT EXISTS (SELECT 1 FROM updated)
 RETURNING revision
), event AS (
 SELECT revision FROM updated UNION ALL SELECT revision FROM inserted
)
UPDATE course SET grades_locked=true, grade_lock_revision=event.revision
FROM event WHERE course.tenant_id=$1 AND course.id=$3 AND course.grade_lock_revision < event.revision`,
		acceptanceIDs.TenantID, acceptanceIDs.GradeReview, acceptanceIDs.Course); err != nil {
		return err
	}

	if err := execJSON(ctx, tx, `
INSERT INTO grade_appeal (id, tenant_id, student_id, course_id, reason, status, handler_id, result_comment, handled_at, unlock_revision)
SELECT $1,$2,$3,$4,'申请复核报告人工评分中对攻击路径描述部分的扣分。',3,$5,'复核后维持原分,教师已补充评语。',now(),revision
FROM grade_lock_outbox WHERE tenant_id=$2 AND review_id=$6 AND course_id=$4 AND NOT locked
  AND reason='acceptance_appeal' AND trace_id='acceptance_seed'
ORDER BY revision DESC LIMIT 1
ON CONFLICT (id) DO UPDATE SET reason=EXCLUDED.reason, status=EXCLUDED.status, handler_id=EXCLUDED.handler_id, result_comment=EXCLUDED.result_comment, handled_at=EXCLUDED.handled_at, unlock_revision=EXCLUDED.unlock_revision`,
		acceptanceIDs.GradeAppeal, acceptanceIDs.TenantID, acceptanceIDs.StudentA, acceptanceIDs.Course, acceptanceIDs.TeacherMain, acceptanceIDs.GradeReview); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO academic_warning (tenant_id, student_id, semester_id, type, gpa, status, notify_trace_id)
VALUES ($1,$2,$3,2,1.95,1,'acceptance_seed')
ON CONFLICT (tenant_id, student_id, semester_id, type) DO UPDATE SET gpa=EXCLUDED.gpa`,
		acceptanceIDs.TenantID, acceptanceIDs.StudentC, acceptanceIDs.Semester); err != nil {
		return err
	}
	transcriptRef, err := acceptanceTranscriptRef(reportBucket)
	if err != nil {
		return err
	}
	return execJSON(ctx, tx, `
INSERT INTO transcript_record (id, tenant_id, student_id, semester_id, pdf_ref)
VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (id) DO UPDATE SET semester_id=EXCLUDED.semester_id, pdf_ref=EXCLUDED.pdf_ref, generated_at=now()`,
		acceptanceIDs.Transcript, acceptanceIDs.TenantID, acceptanceIDs.StudentA, acceptanceIDs.Semester, transcriptRef)
}

// seedIsolationGradeRows 为 SaaS 隔离租户提供空数据态所需的最小成绩配置。
// 不写课程成绩、审核、申诉或成绩单，确保隔离租户仍保持业务空态。
func seedIsolationGradeRows(ctx context.Context, tx pgx.Tx) error {
	mapping, err := jsonb([]map[string]any{{"min": 90, "grade": "A", "gpa": 4.0}, {"min": 80, "grade": "B", "gpa": 3.0}, {"min": 60, "grade": "C", "gpa": 2.0}, {"min": 0, "grade": "F", "gpa": 0.0}})
	if err != nil {
		return fmt.Errorf("编码隔离租户等级映射失败: %w", err)
	}
	if err := execJSON(ctx, tx, `
INSERT INTO grade_level_config (id, tenant_id, name, mapping, fail_count, min_gpa, is_default)
VALUES ($1,$2,'四分制等级换算',$3,1,2,true)
ON CONFLICT (id) DO UPDATE SET tenant_id=EXCLUDED.tenant_id, name=EXCLUDED.name, mapping=EXCLUDED.mapping, fail_count=EXCLUDED.fail_count, min_gpa=EXCLUDED.min_gpa, is_default=true`,
		acceptanceIDs.GradeLevel+1, acceptanceIDs.TenantIsolation, mapping); err != nil {
		return err
	}
	return execJSON(ctx, tx, `
INSERT INTO semester (id, tenant_id, name, date_range, is_current)
VALUES ($1,$2,'2026-2027-1',daterange('2026-09-01'::date,'2027-01-15'::date,'[]'),true)
ON CONFLICT (tenant_id, name) DO UPDATE SET date_range=EXCLUDED.date_range, is_current=EXCLUDED.is_current`,
		acceptanceIDs.Semester+1, acceptanceIDs.TenantIsolation)
}

// seedAdminRows 写入管理后台告警和统计验收素材。
func seedAdminRows(ctx context.Context, tx pgx.Tx) error {
	if err := execJSON(ctx, tx, `
INSERT INTO alert_rule (id, tenant_id, name, metric, operator, threshold, duration_seconds, level, enabled)
VALUES ($1,$2,'实验环境等待时间过长','sandbox.pending_seconds','gt',180,0,2,true)
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, metric=EXCLUDED.metric, operator=EXCLUDED.operator, threshold=EXCLUDED.threshold, duration_seconds=EXCLUDED.duration_seconds, level=EXCLUDED.level, enabled=EXCLUDED.enabled`,
		acceptanceIDs.AlertRule, acceptanceIDs.TenantID); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO alert_event (id, rule_id, rule_tenant_key, tenant_id, level, message, status, handler_id, handled_at)
SELECT $1, rule.id, rule.rule_tenant_key, $3, 2, '验收环境曾出现沙箱排队超过 180 秒,已扩容受控工作节点。', 2, $4, now()
FROM alert_rule rule WHERE rule.id = $2 AND rule.tenant_id = $3
ON CONFLICT (id) DO UPDATE SET level=EXCLUDED.level, message=EXCLUDED.message, status=EXCLUDED.status, handler_id=EXCLUDED.handler_id, handled_at=EXCLUDED.handled_at`,
		acceptanceIDs.AlertEvent, acceptanceIDs.AlertRule, acceptanceIDs.TenantID, acceptanceIDs.SchoolAdmin); err != nil {
		return err
	}
	if err := execJSON(ctx, tx, `
INSERT INTO platform_statistics (
    tenant_id, stat_date, account_count, active_account_count, course_count, active_course_count,
    experiment_count, active_instance_count, contest_count, active_contest_count,
    active_sandbox_count, learning_duration_sec
) VALUES ($1,'2026-06-19',4,3,1,1,1,1,1,1,1,3600)
ON CONFLICT (tenant_id, stat_date) DO UPDATE SET
    account_count=EXCLUDED.account_count, active_account_count=EXCLUDED.active_account_count,
    course_count=EXCLUDED.course_count, active_course_count=EXCLUDED.active_course_count,
    experiment_count=EXCLUDED.experiment_count, active_instance_count=EXCLUDED.active_instance_count,
    contest_count=EXCLUDED.contest_count, active_contest_count=EXCLUDED.active_contest_count,
    active_sandbox_count=EXCLUDED.active_sandbox_count, learning_duration_sec=EXCLUDED.learning_duration_sec`,
		acceptanceIDs.TenantID); err != nil {
		return err
	}
	// 备份记录只能由真实 service/cron 生成 manifest 后写入,不在种子中伪造成功状态。
	return execJSON(ctx, tx, `DELETE FROM backup_record WHERE id=$1`, acceptanceIDs.BackupRecord)
}

// seedTransferRows 写入一个成功导出任务,用于统一 transfer API 和下载授权测试。
func seedTransferRows(ctx context.Context, tx pgx.Tx, reportBucket string) error {
	artifactRef, err := acceptanceTransferArtifactRef(reportBucket)
	if err != nil {
		return err
	}
	return execJSON(ctx, tx, `
INSERT INTO transfer_task (
	id, tenant_id, account_id, subject, status, content_type, file_name,
	attempt_count, max_attempts, last_error, artifact_ref, artifact_size,
	completed_at
) VALUES (
	$1,$2,$3,'admin.audit_export',4,'text/csv; charset=utf-8','audit-log-acceptance.csv',
	1,3,'',$4,$5,
	now()
)
ON CONFLICT (id) DO UPDATE SET account_id=EXCLUDED.account_id, subject=EXCLUDED.subject, status=EXCLUDED.status, content_type=EXCLUDED.content_type, file_name=EXCLUDED.file_name, attempt_count=EXCLUDED.attempt_count, max_attempts=EXCLUDED.max_attempts, last_error=EXCLUDED.last_error, artifact_ref=EXCLUDED.artifact_ref, artifact_size=EXCLUDED.artifact_size, completed_at=EXCLUDED.completed_at, next_attempt_after=NULL, lease_token='', lease_until=NULL`,
		acceptanceIDs.TransferTask, acceptanceIDs.TenantID, acceptanceIDs.SchoolAdmin, artifactRef, int64(len(acceptanceTransferArtifact())))
}

// seedAuditRows 写入一条系统审计记录,便于审计列表接口有可核对数据。
func seedAuditRows(ctx context.Context, tx pgx.Tx) error {
	detail, err := jsonb(map[string]any{"seed": "acceptance", "tenant_code": "acceptance-chainlab"})
	if err != nil {
		return fmt.Errorf("编码审计详情失败: %w", err)
	}
	return execJSON(ctx, tx, `
INSERT INTO audit_log (id, tenant_id, actor_id, actor_role, action, target_type, target_id, detail, ip, trace_id, created_at)
VALUES ($1,$2,$3,2,'acceptance.seed.apply','identity.tenant',$2,$4,'127.0.0.1','trace-acceptance-seed-20260619',TIMESTAMPTZ '2026-06-19 12:00:00+00')
ON CONFLICT (id) DO UPDATE SET actor_id=EXCLUDED.actor_id, actor_role=EXCLUDED.actor_role, action=EXCLUDED.action, target_type=EXCLUDED.target_type, target_id=EXCLUDED.target_id, detail=EXCLUDED.detail, ip=EXCLUDED.ip, trace_id=EXCLUDED.trace_id, created_at=EXCLUDED.created_at`,
		acceptanceIDs.AuditEntry, acceptanceIDs.TenantID, acceptanceIDs.SchoolAdmin, detail)
}
