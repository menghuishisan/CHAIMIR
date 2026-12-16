"""Run a real M8 attack/defense contest through M2 and M3."""

import base64
import json
import os
import secrets
import subprocess
import time
from datetime import datetime, timedelta, timezone
from urllib.parse import urlencode


COUNTER_SOURCE = """// SPDX-License-Identifier: MIT
pragma solidity ^0.8.20;

contract MatchCounter {
    uint256 public count;
    function increment() external { count += 1; }
}
"""

FOUNDRY = '''[profile.default]
src = "src"
out = "out"
libs = []
solc = "/usr/local/bin/solc-0.8.20"
offline = true
'''


def battle_body(image_version):
    return {
        "title": "真实攻防联动验收",
        "scenario": "两名学生分别提交攻方与守方合约，在独立隔离链上进行真实对局。",
        "statement": "双方各提交计数合约；系统核对交易后可读取的链上高度。",
        "composition": {
            "id": "contest-battle-acceptance",
            "runtimes": [{"instance_code": "source-chain", "runtime_code": "evm-foundry", "image_version": image_version}],
        },
        "judge_config": {
            "judger_code": "onchain-assert",
            "max_score": 1,
            "expectation": {
                "chain_steps": [
                    {"op": "deploy", "payload": {"contract_ref": "defense", "compile": True, "project_dir": "/workspace/battle/defense", "artifact": "out/MatchCounter.sol/MatchCounter.json"}},
                    {"op": "tx", "payload": {"target_ref": "defense", "data": "0xd09de08a"}},
                    {"op": "deploy", "payload": {"contract_ref": "attack", "compile": True, "project_dir": "/workspace/battle/attack", "artifact": "out/MatchCounter.sol/MatchCounter.json"}},
                    {"op": "tx", "payload": {"target_ref": "attack", "data": "0xd09de08a"}},
                ],
                "assertions": [{"label": "读取私有链高度", "target": "blockNumber", "field": "block_number", "op": "exists"}],
            },
        },
    }


def start(cfg, http, download, sql, require, wait_for, teacher, attacker, defender, kubectl, args):
    teacher_identity = http("GET", "/api/v1/me", token=teacher)["account"]
    wait_for("M3 onchain-assert catalog reconciliation after the M2 selftest event", lambda: sql(
        "SELECT status=1 AND selftest_status=2 AND coalesce(resource_spec->>'disabled_reason','')='' "
        "FROM judger WHERE code='onchain-assert'") == "t", timeout=900)
    image_version = sql("SELECT i.version FROM runtime r JOIN runtime_image i ON i.runtime_id=r.id "
                         "JOIN runtime_verification v ON v.runtime_id=r.id AND v.image_id=i.id "
                         "AND v.execution_digest=r.execution_digest WHERE r.code='evm-foundry' "
                         "AND r.status=1 AND i.status=1 AND v.selftest_status=2 ORDER BY i.id LIMIT 1")
    require(bool(image_version), "No self-tested evm-foundry runtime is available for the battle contest")

    now = datetime.now(timezone.utc)
    start_at = now + timedelta(minutes=3)
    end_at = now + timedelta(minutes=36)
    code = "battle-live-" + secrets.token_hex(6)
    item = http("POST", "/api/v1/content/items", {
        "code": code, "version": "1.0.0", "type": 2, "title": "真实攻防联动验收",
        "difficulty": 2, "visibility": 2, "tags": ["acceptance"], "knowledge_points": ["contract-deployment"],
        "sensitive_fields": ["judge_config"], "body": battle_body(image_version),
    }, token=teacher)
    http("POST", f"/api/v1/content/items/{item['id']}/publish", token=teacher)
    contest = http("POST", "/api/v1/contest/contests", {
        "name": "真实攻防联动验收 " + code, "mode": 2, "match_mode": 1, "team_mode": 1,
        "signup_start": (now - timedelta(minutes=1)).isoformat(), "signup_end": start_at.isoformat(),
        "start_at": start_at.isoformat(), "end_at": end_at.isoformat(), "freeze_minutes": 0,
    }, token=teacher)
    contest_id = contest["id"]
    path = f"/api/v1/contest/contests/{contest_id}"
    problem = http("POST", path + "/problems", {
        "item_code": code, "item_version": "1.0.0", "score": 1, "battle_rule": 1, "seq": 1,
    }, token=teacher)
    require(problem.get("composition_digest"), "Battle problem did not freeze its M2 composition")
    require(http("POST", path + "/publish", token=teacher, timeout=240)["status"] == 2,
            "Battle contest did not publish after composition preparation")
    attack_team = http("POST", path + "/signup", {"team_name": "真实攻方"}, token=attacker)
    defense_team = http("POST", path + "/signup", {"team_name": "真实守方"}, token=defender)

    wait_for("battle contest scheduled start", lambda: datetime.now(timezone.utc) >= start_at, timeout=360)
    if http("GET", path, token=teacher, timeout=120)["status"] == 2:
        http("POST", path + "/start", token=teacher)
    require(http("GET", path, token=teacher)["status"] == 3, "Battle contest did not enter running state")

    kind_node_labels = {}
    verified_containers = {}
    runsc_inspection_attempts = {}

    def record_runsc_inspection(sandbox_id, **attempt):
        attempts = runsc_inspection_attempts.setdefault(str(sandbox_id), [])
        attempts.append(attempt)
        if len(attempts) > 160:
            del attempts[:-160]

    def save_runsc_inspection(sandbox_id, outcome, error=""):
        evidence = {"sandbox_id": int(sandbox_id), "outcome": outcome,
                    "attempts": runsc_inspection_attempts.get(str(sandbox_id), [])}
        if error:
            evidence["error"] = error
        (args.evidence_dir / ("runsc-inspection-" + str(sandbox_id) + ".json")).write_text(
            json.dumps(evidence, ensure_ascii=False, indent=2), encoding="utf-8")

    def inspect_runsc(sandbox_id):
        row = sql(f"SELECT json_build_object('namespace','sbx-' || id::text,'phase',phase) FROM sandbox WHERE id={int(sandbox_id)}")
        if not row:
            record_runsc_inspection(sandbox_id, stage="database", result="sandbox row unavailable")
            return None
        state = json.loads(row)
        namespace = state["namespace"]
        result = kubectl("get", "pods", "-n", namespace, "-o", "json", check=False)
        if result.returncode:
            record_runsc_inspection(sandbox_id, stage="kubernetes.pods",
                                    namespace=namespace, exit_code=result.returncode,
                                    error=result.stderr[-1000:])
            return None
        pods = json.loads(result.stdout).get("items", [])
        if not pods:
            return None
        records = []
        docker = ["docker", "--host", "npipe:////./pipe/dockerDesktopLinuxEngine" if os.name == "nt" else "unix:///var/run/docker.sock"]
        for pod in pods:
            if pod["spec"].get("runtimeClassName") != "gvisor" or pod["status"].get("phase") != "Running":
                record_runsc_inspection(sandbox_id, stage="kubernetes.pod_state",
                                        pod=pod["metadata"].get("name"),
                                        runtime_class=pod["spec"].get("runtimeClassName"),
                                        phase=pod["status"].get("phase"))
                return None
            node = pod["spec"].get("nodeName", "")
            labels = kind_node_labels.get(node)
            if labels is None:
                try:
                    inspected_node = subprocess.run([*docker, "inspect", node], capture_output=True, text=True,
                                                    encoding="utf-8", errors="replace", timeout=45)
                except subprocess.TimeoutExpired:
                    record_runsc_inspection(sandbox_id, stage="docker.inspect_node", node=node,
                                            result="timed out after 45 seconds")
                    return None
                if inspected_node.returncode:
                    record_runsc_inspection(sandbox_id, stage="docker.inspect_node", node=node,
                                            exit_code=inspected_node.returncode,
                                            error=inspected_node.stderr[-1000:])
                    return None
                try:
                    labels = json.loads(inspected_node.stdout)[0]["Config"].get("Labels", {})
                except (IndexError, KeyError, json.JSONDecodeError):
                    record_runsc_inspection(sandbox_id, stage="docker.inspect_node",
                                            node=node, result="invalid node inspection response")
                    return None
                kind_node_labels[node] = labels
            if labels.get("io.x-k8s.kind.cluster") != args.kind_cluster:
                record_runsc_inspection(sandbox_id, stage="kind_node_identity", node=node,
                                        actual_cluster=labels.get("io.x-k8s.kind.cluster"),
                                        expected_cluster=args.kind_cluster)
                return None
            for container in pod["status"].get("containerStatuses", []):
                container_id = container.get("containerID", "").removeprefix("containerd://")
                if not container_id:
                    record_runsc_inspection(sandbox_id, stage="kubernetes.container_state",
                                            pod=pod["metadata"].get("name"),
                                            container=container.get("name"),
                                            result="container ID unavailable")
                    return None
                key = (pod["metadata"]["uid"], container_id)
                runtime = verified_containers.get(key)
                if runtime is None:
                    try:
                        actual = subprocess.run([*docker, "exec", node, "crictl", "--runtime-endpoint",
                            "unix:///run/containerd/containerd.sock", "inspect", container_id],
                            capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=45)
                    except subprocess.TimeoutExpired:
                        record_runsc_inspection(sandbox_id, stage="cri.inspect", node=node,
                                                pod=pod["metadata"].get("name"),
                                                container=container.get("name"),
                                                container_id=container_id,
                                                result="timed out after 45 seconds")
                        return None
                    if actual.returncode:
                        record_runsc_inspection(sandbox_id, stage="cri.inspect", node=node,
                                                pod=pod["metadata"].get("name"),
                                                container=container.get("name"),
                                                container_id=container_id,
                                                exit_code=actual.returncode,
                                                error=actual.stderr[-1000:])
                        return None
                    try:
                        runtime = json.loads(actual.stdout)
                    except json.JSONDecodeError:
                        record_runsc_inspection(sandbox_id, stage="cri.inspect", node=node,
                                                pod=pod["metadata"].get("name"),
                                                container=container.get("name"),
                                                container_id=container_id,
                                                result="invalid CRI inspection response")
                        return None
                if (runtime["info"]["runtimeType"] != "io.containerd.runsc.v1" or
                        runtime["status"]["state"] != "CONTAINER_RUNNING" or
                        runtime["status"]["labels"].get("io.kubernetes.pod.uid") != pod["metadata"]["uid"]):
                    record_runsc_inspection(sandbox_id, stage="cri.runtime_identity", node=node,
                                            pod=pod["metadata"].get("name"),
                                            container=container.get("name"),
                                            container_id=container_id,
                                            runtime_type=runtime.get("info", {}).get("runtimeType"),
                                            state=runtime.get("status", {}).get("state"),
                                            actual_pod_uid=runtime.get("status", {}).get("labels", {}).get("io.kubernetes.pod.uid"),
                                            expected_pod_uid=pod["metadata"]["uid"])
                    return None
                verified_containers[key] = runtime
                records.append({"pod": pod["metadata"]["name"], "uid": pod["metadata"]["uid"],
                                "node": node, "container": container["name"],
                                "runtime": runtime["info"]["runtimeType"]})
        if not records:
            return None
        return {"sandbox_id": int(sandbox_id), **state, "containers": records}

    def create_workspace(token, role, filename, source):
        env_path = f"{path}/problems/{problem['seq']}/env"
        ref = {"request_ref": f"contest-problem:{problem['seq']}"}
        restore_path = env_path + "?" + urlencode(ref)
        http("GET", restore_path, token=token, expected="11005")
        env = http("POST", env_path, ref, token=token, timeout=240)
        sandbox_id = str(env["sandbox_id"])
        sandbox_path = f"/api/v1/contest/sandboxes/{sandbox_id}"

        def workspace_ready():
            state = http("GET", sandbox_path, token=token)
            require(state["status"] not in (4, 5, 6),
                    f"M8 workspace {sandbox_id} stopped at status={state['status']} phase={state['phase']}")
            return state if state["status"] in (2, 7, 8) and state["phase"] in (2, 4) else None

        ready = wait_for("battle student gVisor sandbox readiness", workspace_ready, timeout=480)
        restored = http("GET", restore_path, token=token)
        require(restored["sandbox_id"] == env["sandbox_id"] and restored["source_ref"] == env["source_ref"]
                and restored["status"] in (2, 7, 8), "M8 did not restore this team's active workspace")
        try:
            runtime = wait_for("battle student sandbox actual runsc container identity",
                               lambda: inspect_runsc(sandbox_id), timeout=240)
        except RuntimeError as error:
            save_runsc_inspection(sandbox_id, "FAILED", str(error))
            attempts = runsc_inspection_attempts.get(sandbox_id, [])
            detail = attempts[-1] if attempts else "no CRI inspection attempt was recorded"
            raise RuntimeError(f"{error}; last runsc inspection={json.dumps(detail, ensure_ascii=False)}") from error
        save_runsc_inspection(sandbox_id, "VERIFIED")
        revision = ready["workspace_revision"]
        files = {"foundry.toml": FOUNDRY, "src/" + filename: source}
        for relative_path, content in files.items():
            written = http("PUT", sandbox_path + "/files", {
                "relative_path": relative_path, "expected_content_sha256": "", "expected_revision": revision,
                "content_base64": base64.b64encode(content.encode()).decode(),
            }, token=token)
            revision = written["workspace_revision"]
            actual = http("GET", sandbox_path + "/files?path=" + relative_path, token=token)
            require(base64.b64decode(actual["content_base64"]).decode() == content,
                    "M8 workspace gateway changed submitted battle source bytes")
        saved = http("POST", sandbox_path + "/files/save", {}, token=token)
        require(saved["workspace_revision"] == revision, "M2 did not save the battle workspace revision")
        entry = http("POST", path + "/battle/entry", {
            "problem_seq": problem["seq"], "sandbox_id": sandbox_id, "role": role,
        }, token=token, timeout=120)
        require(entry["code_hash"] and entry["version_no"] == 1, "Battle entry did not persist a versioned code archive")
        return {"sandbox_id": sandbox_id, "team_id": entry["team_id"], "entry_id": entry["id"],
                "role": role, "code_hash": entry["code_hash"], "ready": ready, "restored": restored, "runsc": runtime}

    attack_entry = create_workspace(attacker, 2, "MatchCounter.sol", COUNTER_SOURCE + "// role: attack\n")
    defense_entry = create_workspace(defender, 1, "MatchCounter.sol", COUNTER_SOURCE + "// role: defense\n")
    require(attack_entry["code_hash"] != defense_entry["code_hash"], "Role submissions must have distinct archives")
    require(str(attack_entry["team_id"]) == str(attack_team["id"]), "Attack submission escaped its signed-up team")
    require(str(defense_entry["team_id"]) == str(defense_team["id"]), "Defense submission escaped its signed-up team")

    runsc_evidence = {}

    def completed_match():
        matches = http("GET", path + "/battle/matches?page=1&size=20", token=teacher)["list"]
        if not matches:
            return None
        match = matches[0]
        if match["status"] in (4, 5):
            evidence = {key: match.get(key) for key in ("id", "status", "sandbox_ref", "judge_task_ref")}
            raise RuntimeError(f"M8 battle ended before settlement {evidence}")
        if not match.get("sandbox_ref"):
            return None
        if runsc_evidence.get("phase") != 2:
            runsc_evidence.update(inspect_runsc(match["sandbox_ref"]) or {})
        if runsc_evidence:
            match["runsc"] = runsc_evidence
        if match["status"] == 3:
            return match if match.get("replay_available") and runsc_evidence.get("phase") == 2 else None
        return None

    match = wait_for("real M2 battle sandbox, M3 on-chain judgment and replay", completed_match, timeout=900)
    require(match["result"] == 2, "M8 did not map the successful judge assertion to the attack role")
    require(str(match["entry_a_id"]) == str(defense_entry["entry_id"]) and
            str(match["entry_b_id"]) == str(attack_entry["entry_id"]),
            "Matchmaker paired the wrong role-specific battle artifacts")
    replay_a = http("GET", path + "/battle/replay-window?page=1&size=20", token=attacker)
    replay_b = http("GET", path + "/battle/replay-window?page=1&size=20", token=defender)
    require(replay_a["total"] == 1 and replay_b["total"] == 1 and
            replay_a["list"][0]["match"]["id"] == match["id"] and
            replay_b["list"][0]["match"]["id"] == match["id"],
            "Each participating team did not receive its own completed replay window")
    grant = http("POST", f"/api/v1/contest/matches/{match['id']}/replay/download-grant", token=attacker)
    archive_path = "/api/v1/storage/download?" + urlencode({"token": grant["token"]})
    replay_archive = json.loads(download(archive_path, attacker))
    actions = replay_archive.get("actions", [])
    require(replay_archive.get("result", {}).get("passed") is True and
            replay_archive.get("match_id") == match["id"] and
            replay_archive.get("initial_state", {}).get("entry_a", {}).get("role") == 1 and
            replay_archive.get("initial_state", {}).get("entry_b", {}).get("role") == 2 and
            [action.get("op") for action in actions] == ["deploy", "tx", "deploy", "tx", "query"],
            "Authorized replay download did not contain the actual private battle execution")

    blocks = [int(str(action["output"]["receipt"]["blockNumber"]), 0) for action in actions[:4]]
    require(blocks == sorted(set(blocks)) and int(actions[-1]["output"]["block_number"]) >= blocks[-1],
            "Replay receipts and chain height did not describe ordered, confirmed transactions")

    tenant_id = teacher_identity["tenant_id"]
    task_result = json.loads(sql(
        "SELECT json_build_object('match_status',m.status,'result',m.result,'task_status',t.status,"
        "'task_id',t.id::text,'passed',r.passed,'score',r.score,'max_score',r.max_score,"
        "'details',r.details,'replay_action_count',jsonb_array_length(r.replay_trace->'actions'),"
        "'replay_ref',m.replay_ref) FROM battle_match m "
        "JOIN judge_task t ON t.tenant_id=m.tenant_id AND t.id=m.judge_task_id "
        "JOIN judge_result r ON r.tenant_id=t.tenant_id AND r.task_id=t.id "
        f"WHERE m.tenant_id={tenant_id} AND m.id={int(match['id'])} ORDER BY r.version DESC LIMIT 1"))
    require(task_result["match_status"] == 3 and task_result["result"] == 2 and task_result["task_status"] == 3 and
            task_result["passed"] and task_result["score"] == 1 and task_result["max_score"] == 1 and
            task_result["replay_action_count"] == 5 and task_result["replay_ref"],
            "M8 settlement did not bind the real M3 result and full action replay")
    (args.evidence_dir / (cfg["DEPLOY_MODE"] + "-contest-battle-live.json")).write_text(
        json.dumps({"status": "MATCHED", "mode": cfg["DEPLOY_MODE"], "contest_id": contest_id,
                    "problem_seq": problem["seq"], "composition_digest": problem["composition_digest"],
                    "attack": attack_entry, "defense": defense_entry, "match": match,
                    "judge_result": task_result, "attacker_replay_window": replay_a,
                    "defender_replay_window": replay_b, "replay_download": "passed",
                    "contest_end_at": end_at.isoformat()}, ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"{cfg['DEPLOY_MODE']}: real M8 attack/defense entries -> isolated runsc M2 battle sandbox -> M3 on-chain judgment -> replay download passed", flush=True)
    return {"contest_id": contest_id, "contest_path": path, "end_at": end_at, "_teacher": teacher,
            "mode": cfg["DEPLOY_MODE"], "tenant_id": tenant_id, "match": match,
            "sandboxes": [attack_entry["runsc"], defense_entry["runsc"], match["runsc"]],
            "team_ids": [attack_team["id"], defense_team["id"]], "judge_result": task_result}


def finish(session, http, sql, require, wait_for, kubectl, args):
    path, contest_id, end_at = session["contest_path"], session["contest_id"], session["end_at"]
    end_wait_seconds = max(900, int((end_at - datetime.now(timezone.utc)).total_seconds()) + 240)
    next_session_check = time.monotonic()

    def contest_has_ended():
        nonlocal next_session_check
        if time.monotonic() >= next_session_check:
            http("GET", "/api/v1/me", token=session["_teacher"])
            next_session_check = time.monotonic() + 5 * 60
        return datetime.now(timezone.utc) >= end_at

    wait_for("real battle contest end time", contest_has_ended, timeout=end_wait_seconds)
    current = wait_for("automatic battle archive", lambda: (
        lambda state: state if state["status"] == 6 else None
    )(http("GET", path, token=session["_teacher"])), timeout=240)
    snapshot = http("GET", path + "/result-snapshot", token=session["_teacher"])
    ranks = snapshot["final_ranking"]
    require(snapshot["contest_id"] == contest_id and len(ranks) == 2 and
            [row["team_id"] for row in ranks] == session["team_ids"] and
            ranks[0]["score"] > ranks[1]["score"],
            "Automatic archive did not publish the final attack/defense ranking")
    sandbox_rows = json.loads(sql(
        "SELECT coalesce(json_agg(json_build_object('id',id::text,'status',status) ORDER BY id),'[]') "
        "FROM sandbox WHERE id = ANY(ARRAY[" +
        ",".join(str(sandbox["sandbox_id"]) for sandbox in session["sandboxes"]) + "]::bigint[])"))
    require(len(sandbox_rows) == 3 and all(row["status"] == 5 for row in sandbox_rows),
            "M8 archive did not recycle both student workspaces and the private match sandbox")
    original_namespaces = {str(sandbox["sandbox_id"]): sandbox["namespace"] for sandbox in session["sandboxes"]}
    for row in sandbox_rows:
        row["namespace"] = original_namespaces[row["id"]]
        wait_for("battle archive namespace cleanup", lambda row=row: not kubectl(
            "get", "namespace", row["namespace"], "--ignore-not-found", "-o", "name").stdout.strip(), timeout=180)
    result = {"status": "PASS", "mode": session["mode"], "contest_id": contest_id,
              "contest_status": current["status"], "archived_sandboxes": sandbox_rows, "final_ranking": ranks,
              "match_result": session["judge_result"]["result"], "not_verified": ["browser battle workflow"]}
    evidence_path = args.evidence_dir / (session["mode"] + "-contest-battle-live.json")
    evidence = json.loads(evidence_path.read_text(encoding="utf-8"))
    evidence_path.write_text(json.dumps({**evidence, **result}, ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"{session['mode']}: M8 battle end/archive and M2 workspace/private sandbox cleanup passed", flush=True)
    return result
