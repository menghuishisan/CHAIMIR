"""Exercise a newly authored theory contest through the real M8 and M3 HTTP services."""

import base64
import hashlib
import json
from datetime import datetime, timedelta, timezone


def rejudge_without_delivery(cfg, rpc, rejudge, settled, require, wait_for, tenant, task_id):
    # Only the disposable contest consumer is paused. M3 still publishes to the real stream.
    name = "c_" + hashlib.sha256(b"judge.completed\x00contest-workers").hexdigest()
    scope = f"{cfg['NATS_STREAM_NAME']}.{name}"

    def info():
        row = rpc("$JS.API.CONSUMER.INFO." + scope, {})
        require(row.get("config", {}).get("filter_subject") == "judge.completed", "M8 consumer not found")
        return row

    def drained(expected):
        row = info()
        return (row["delivered"]["consumer_seq"] == row["ack_floor"]["consumer_seq"] == expected
                and not row["num_pending"] and not row["num_ack_pending"])

    wait_for("M8 initial judgement ACK", lambda: drained(1))
    pause = "$JS.API.CONSUMER.PAUSE." + scope
    stream = cfg["NATS_STREAM_NAME"]
    get = "$JS.API.STREAM.MSG.GET." + stream
    previous = info()["ack_floor"]["stream_seq"]
    until = (datetime.now(timezone.utc) + timedelta(minutes=2)).isoformat()
    require(rpc(pause, {"pause_until": until}).get("paused"), "JetStream did not pause M8")
    try:
        for version in (2, 3):
            rejudge()
            wait_for("M3 completed event retained in JetStream", lambda: info()["num_pending"] == 1)
            message = rpc(get, {"last_by_subj": "judge.completed"})["message"]
            event = json.loads(base64.b64decode(message["data"]))
            seq = message["seq"]
            require(message["subject"] == "judge.completed" and seq > previous
                    and str(event["tenant_id"]) == str(tenant) and str(event["task_id"]) == str(task_id),
                    "unexpected judgement in isolated stream")
            previous = seq
            if version == 2:
                require(rpc("$JS.API.STREAM.MSG.DELETE." + stream, {"seq": seq}).get("success")
                        and rpc(get, {"seq": seq}).get("error", {}).get("code") == 404,
                        "isolated judgement was not removed from JetStream")
            wait_for("M8 settlement without judge.completed delivery", lambda: settled(version))
            pending = info()
            require(pending["paused"] and pending["delivered"]["consumer_seq"] == 1
                    and pending["num_pending"] == version - 2, "unexpected M8 delivery during reconciliation")
    finally:
        require(rpc(pause, {}).get("paused") is False, "M8 consumer failed to resume")
    wait_for("M8 delayed judgement ACK", lambda: drained(2))
    require(info()["ack_floor"]["stream_seq"] == previous and settled(3), "unexpected late judgement ACK")
    print(f"{cfg['DEPLOY_MODE']}: M8 recovered both missing and delayed results, only the late message was ACKed", flush=True)


def verify(cfg, http, sql, require, wait_for, teacher_token, student_token, play=None, rpc=None, opponent=None):
    tenant = http("GET", "/api/v1/me", token=student_token)["account"]["tenant_id"]
    now = datetime.now(timezone.utc)
    start, end = now + timedelta(seconds=18 if play else 10), now + timedelta(seconds=110 if rpc else 90)
    contest = http("POST", "/api/v1/contest/contests", {
        "name": "J7 理论赛真实链路验收", "mode": 1, "team_mode": 1,
        "signup_start": (now - timedelta(minutes=1)).isoformat(), "signup_end": start.isoformat(),
        "start_at": start.isoformat(), "end_at": end.isoformat(), "freeze_minutes": 1 if rpc else 0,
    }, token=teacher_token)
    contest_id = contest["id"]
    path = f"/api/v1/contest/contests/{contest_id}"
    problem = http("POST", path + "/problems", {
        **({"dynamic_score": {"min_score": 40, "decay_per_solve": 10}} if opponent else {}),
        "item_code": "quiz-bft-safety-liveness", "item_version": "1.0.0", "score": 100, "seq": 1,
    }, token=teacher_token)
    require(not problem.get("composition_digest"), "theory-only contest compiled an environment")
    require(http("POST", path + "/publish", token=teacher_token)["status"] == 2,
            "new theory contest was not published for signup")
    team = http("POST", path + "/signup", {"team_name": "理论赛验收学生"}, token=student_token)
    require(not team.get("invite_code"), "solo theory contest generated a team invitation")
    if opponent:
        second = http("POST", path + "/signup", {"team_name": "理论赛第二队"}, token=opponent)
    problem_path = path + f"/problems/{problem['seq']}"
    face = http("GET", problem_path, token=student_token)["face"]
    require(face.get("q_type") == "single_choice" and len(face.get("options", [])) == 4
            and not {"answer", "explanation", "judge_config", "composition"}.intersection(face),
            "student theory face lost its public definition or leaked private fields")
    answer = {"content_ref": {"student_answer": face["options"][1]}}
    http("POST", problem_path + "/submit", answer, token=student_token, expected="81003")
    if not play:
        wait_for("automatic M8 start", lambda: http("GET", path, token=teacher_token)["status"] == 3)
        http("POST", problem_path + "/submit", {**answer, "sandbox_ref": "1"},
             token=student_token, expected="83002")
    if play:
        play(contest_id, problem["seq"])
        teacher_token, student_token = (http("POST", "/api/v1/auth/login/no", {
            "tenant_code": cfg["BOOTSTRAP_SCHOOL_TENANT_CODE"], "no": number,
            "password": cfg["BOOTSTRAP_ADMIN_PASSWORD"],
        })["access_token"] for number in ("T20260002", "S20260001"))
        submission = http("GET", problem_path + "/submission", token=student_token)
        require(sql(f"SELECT count(*) FROM solve_submission WHERE tenant_id={tenant} AND contest_id={contest_id}") == "3",
                "browser must persist exactly one first-team and two second-team submissions")
    else:
        submission = http("POST", problem_path + "/submit", answer, token=student_token)
    submission_id, task_id = submission["id"], submission["judge_task_ref"]
    require(task_id and not submission.get("sandbox_ref"), "theory submission did not bind its native judge task")
    submission_path = f"/api/v1/contest/submissions/{submission_id}"

    def settled(version):
        item = http("GET", submission_path, token=student_token)
        return (item["judge_status"] == 3 and item["passed"] and item.get("score") == 100
                and sql(f"SELECT count(*) FROM judge_result WHERE tenant_id={tenant} AND task_id={task_id}") == str(version))

    results = 2 if play else 1
    wait_for("J7 real task and M8 score settlement", lambda: settled(results))
    ladder = http("GET", path + "/ladder", token=student_token)["list"]
    require(len(ladder) == (2 if play else 1) and ladder[0]["team_id"] == team["id"]
            and ladder[0]["score"] == 100 and ladder[0]["solved_count"] == 1,
            "native theory judgement did not update its real team ladder")
    http("POST", f"/api/v1/judge/tasks/{task_id}/rejudge", token=teacher_token, expected="32007")
    http("POST", submission_path + "/rejudge", token=student_token, expected="11002")
    state = (f"SELECT t.status,t.input_snapshot,s.judge_status,s.passed,s.score,l.score,l.solved_count "
             f"FROM judge_task t JOIN solve_submission s ON s.judge_task_id=t.id AND s.tenant_id=t.tenant_id "
             f"JOIN contest_ladder l ON l.tenant_id=s.tenant_id AND l.contest_id=s.contest_id AND l.team_id=s.team_id "
             f"WHERE t.tenant_id={tenant} AND t.id={task_id}")
    before = sql(state)
    sql("CREATE FUNCTION fixture_theory_audit_failure() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN "
        f"IF NEW.action='contest.solve.rejudge' AND NEW.target_id={submission_id} THEN "
        "RAISE EXCEPTION 'fixture theory rejudge audit failure'; END IF; RETURN NEW; END $$; "
        "CREATE TRIGGER fixture_theory_audit_failure BEFORE INSERT ON audit_log "
        "FOR EACH ROW EXECUTE FUNCTION fixture_theory_audit_failure()")
    http("POST", submission_path + "/rejudge", token=teacher_token, expected="11000")
    require(sql(state) == before and settled(results), "failed rejudge audit changed task, score or rank")
    sql("DROP TRIGGER fixture_theory_audit_failure ON audit_log; DROP FUNCTION fixture_theory_audit_failure()")
    def queue_rejudge():
        rejudge = http("POST", submission_path + "/rejudge", token=teacher_token)
        require(rejudge["judge_status"] == 1 and not rejudge["passed"] and rejudge.get("score") is None,
                "bound rejudge returned the earlier terminal score")

    if rpc:
        rejudge_without_delivery(cfg, rpc, queue_rejudge, settled, require, wait_for, tenant, task_id)
        require(http("GET", path + "/ladder", token=student_token)["list"] == ladder,
                "late completion changed the settled ranking")
    elif not play:
        queue_rejudge()
        wait_for("J7 bound rejudge and M8 score recovery", lambda: settled(2))
    def check_record(token, member, status, score, rank):
        records = http("GET", "/api/v1/contest/my/contest-records", token=token)
        record = next(row for row in records if row["contest_id"] == contest_id)
        require(record["team_id"] == member["id"] and record["contest_status"] == status
                and record["rank"] == rank and record["score"] == score
                and record["solved_count"] == int(score > 0) and bool(record.get("last_solve_at")) == bool(score),
                "member record diverged from the visible ranking")

    if rpc:
        wait_for("automatic freeze after the first team scored", lambda: http(
            "GET", path, token=teacher_token)["status"] == 4, timeout=55)
        wrong = {"content_ref": {"student_answer": face["options"][0]}}
        attempt = http("POST", problem_path + "/submit", wrong, token=opponent)

        def second_score(expected):
            current = http("GET", problem_path + "/submission", token=opponent)
            if current["id"] != attempt["id"] or current.get("score") is None:
                return False
            require(current["judge_status"] == 3 and current["passed"] == (expected > 0)
                    and current["score"] == expected, "wrong settled score for the second team")
            require(http("GET", path + "/ladder", token=opponent)["list"] == ladder,
                    "frozen leaderboard changed after a submission")
            check_record(student_token, team, 4, 100, 1)
            check_record(opponent, second, 4, 0, 0)
            return True

        wait_for("second team settled incorrect answer", lambda: second_score(0))
        submitted = datetime.fromisoformat(attempt["submitted_at"])
        counts = (f"SELECT (SELECT count(*) FROM judge_task WHERE tenant_id={tenant}),"
                  f"(SELECT count(*) FROM solve_submission WHERE tenant_id={tenant} AND contest_id={contest_id})")
        before_limits = sql(counts)
        for key in ("CONTEST_SUBMIT_RATE_LIMIT_SECONDS", "CONTEST_FAILED_COOLDOWN_SECONDS", "JUDGE_SUBMIT_RATE_LIMIT_SECONDS"):
            retry_at = submitted + timedelta(seconds=int(cfg[key]), milliseconds=350)
            wait_for(key, lambda: datetime.now(timezone.utc) >= retry_at)
            if key != "JUDGE_SUBMIT_RATE_LIMIT_SECONDS":
                http("POST", problem_path + "/submit", answer, token=opponent, expected="83005")
                require(sql(counts) == before_limits, "rate limit refusal added a task or submission")
        attempt = http("POST", problem_path + "/submit", answer, token=opponent)
        wait_for("second team dynamic score", lambda: second_score(90))
        print(f"{cfg['DEPLOY_MODE']}: second team wrong answer settled at zero, retry scored 90 after first solve", flush=True)
    results = 3 if rpc else 2
    require(sql(f"SELECT count(*) FROM audit_log WHERE tenant_id={tenant} AND target_id={submission_id} "
                "AND action='contest.solve.rejudge'") == str(results - 1), "bound rejudge audit was missing or duplicated")
    require(sql(f"SELECT count(*) FROM solve_submission s WHERE s.tenant_id={tenant} "
                f"AND s.contest_id={contest_id} AND s.sandbox_id IS NOT NULL") == "0",
            "native theory submission bound an M2 sandbox")
    require(sql("SELECT count(*) FROM sandbox b JOIN solve_submission s ON s.tenant_id=b.tenant_id "
                "AND b.scope_ref=('contest:' || extract(year FROM s.submitted_at AT TIME ZONE 'UTC')::int "
                f"|| ':submission:' || s.id)::text WHERE s.tenant_id={tenant} AND s.contest_id={contest_id}") == "0",
            "native theory contest created an M2 sandbox")
    print(f"{cfg['DEPLOY_MODE']}: real M8 author/publish/signup, private theory face, J7 task, bound rejudge and audit rollback passed", flush=True)
    wait_for("theory contest actual end time", lambda: datetime.now(timezone.utc) >= end, timeout=100)
    wait_for("automatic M8 archive", lambda: http("GET", path, token=teacher_token)["status"] == 6)
    require(sql(f"SELECT count(*) FROM audit_log WHERE tenant_id={tenant} AND target_id={contest_id} "
                "AND action='contest.archive.auto'") == "1", "missing or duplicate automatic archive audit")
    snapshot = http("GET", path + "/result-snapshot", token=teacher_token)
    ranks = snapshot["final_ranking"]
    require(http("GET", path, token=teacher_token)["status"] == 6 and len(ranks) == (2 if opponent else 1)
            and ranks[0]["score"] == 100 and ranks[0]["team_id"] == team["id"],
            "theory contest did not archive its actual final score")
    if opponent:
        require(ranks[1]["team_id"] == second["id"] and ranks[1]["score"] == 90 and ranks[1]["rank"] == 2,
                "dynamic score did not survive automatic archive")
    if rpc:
        check_record(student_token, team, 6, 100, 1)
        check_record(opponent, second, 6, 90, 2)
        require(http("GET", path + "/ladder", token=opponent)["list"] == ranks,
                "archive did not reveal both teams on the public ladder")
    before = sql(state)
    http("POST", submission_path + "/rejudge", token=teacher_token, expected="81003")
    require(sql(state) == before and settled(results), "archived rejudge changed its task or final score")
    print(f"{cfg['DEPLOY_MODE']}: real M8 scheduled end, archive snapshot and post-archive rejudge rejection passed", flush=True)
    return {"status": "PASS", "tenant_id": tenant, "contest_id": contest_id, "problem_seq": problem["seq"],
            "team_id": team["id"], "submission_id": submission_id, "task_id": task_id,
            "judge_result_count": results, "automatic_lifecycle": True, "frozen_records_verified": bool(rpc), "lost_completion": bool(rpc), "final_ranking": ranks, "sandbox_count": 0,
            "browser": bool(play), "reconciled_before_delivery": bool(rpc),
            "not_verified": ["private container judging"] + ([] if play else ["browser"])}
