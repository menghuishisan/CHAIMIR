"""Exercise a newly authored theory contest through the real M8 and M3 HTTP services."""

from datetime import datetime, timedelta, timezone


def verify(cfg, http, sql, require, wait_for, teacher_token, student_token):
    tenant = http("GET", "/api/v1/me", token=student_token)["account"]["tenant_id"]
    now = datetime.now(timezone.utc)
    start, end = now + timedelta(seconds=10), now + timedelta(seconds=90)
    contest = http("POST", "/api/v1/contest/contests", {
        "name": "J7 理论赛真实链路验收", "mode": 1, "team_mode": 1,
        "signup_start": (now - timedelta(minutes=1)).isoformat(), "signup_end": start.isoformat(),
        "start_at": start.isoformat(), "end_at": end.isoformat(), "freeze_minutes": 0,
    }, token=teacher_token)
    contest_id = contest["id"]
    path = f"/api/v1/contest/contests/{contest_id}"
    problem = http("POST", path + "/problems", {
        "item_code": "quiz-bft-safety-liveness", "item_version": "1.0.0", "score": 100, "seq": 1,
    }, token=teacher_token)
    require(not problem.get("composition_digest"), "theory-only contest compiled an environment")
    require(http("POST", path + "/publish", token=teacher_token)["status"] == 2,
            "new theory contest was not published for signup")
    team = http("POST", path + "/signup", {"team_name": "理论赛验收学生"}, token=student_token)
    require(not team.get("invite_code"), "solo theory contest generated a team invitation")
    problem_path = path + f"/problems/{problem['seq']}"
    face = http("GET", problem_path, token=student_token)["face"]
    require(face.get("q_type") == "single_choice" and len(face.get("options", [])) == 4
            and not {"answer", "explanation", "judge_config", "composition"}.intersection(face),
            "student theory face lost its public definition or leaked private fields")
    answer = {"content_ref": {"student_answer": face["options"][1]}}
    http("POST", problem_path + "/submit", answer, token=student_token, expected="81003")
    wait_for("theory contest actual start time", lambda: datetime.now(timezone.utc) >= start, timeout=15)
    if http("GET", path, token=teacher_token)["status"] == 2:
        http("POST", path + "/start", token=teacher_token)
    require(http("GET", path, token=teacher_token)["status"] == 3, "theory contest did not start")
    http("POST", problem_path + "/submit", {**answer, "sandbox_ref": "1"},
         token=student_token, expected="83002")
    submission = http("POST", problem_path + "/submit", answer, token=student_token)
    submission_id, task_id = submission["id"], submission["judge_task_ref"]
    require(task_id and not submission.get("sandbox_ref"), "theory submission did not bind its native judge task")
    submission_path = f"/api/v1/contest/submissions/{submission_id}"

    def settled(version):
        item = http("GET", submission_path, token=student_token)
        return (item["judge_status"] == 3 and item["passed"] and item.get("score") == 100
                and sql(f"SELECT count(*) FROM judge_result WHERE tenant_id={tenant} AND task_id={task_id}") == str(version))

    wait_for("J7 real task and M8 score settlement", lambda: settled(1))
    ladder = http("GET", path + "/ladder", token=student_token)["list"]
    require(len(ladder) == 1 and ladder[0]["team_id"] == team["id"]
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
    require(sql(state) == before and settled(1), "failed rejudge audit changed task, score or rank")
    sql("DROP TRIGGER fixture_theory_audit_failure ON audit_log; DROP FUNCTION fixture_theory_audit_failure()")
    rejudge = http("POST", submission_path + "/rejudge", token=teacher_token)
    require(rejudge["judge_status"] == 1 and not rejudge["passed"] and rejudge.get("score") is None,
            "bound rejudge returned the earlier terminal score")
    wait_for("J7 bound rejudge and M8 score recovery", lambda: settled(2))
    require(sql(f"SELECT count(*) FROM audit_log WHERE tenant_id={tenant} AND target_id={submission_id} "
                "AND action='contest.solve.rejudge'") == "1", "bound rejudge audit was missing or duplicated")
    require(sql(f"SELECT count(*) FROM solve_submission s WHERE s.tenant_id={tenant} "
                f"AND s.contest_id={contest_id} AND s.sandbox_id IS NOT NULL") == "0",
            "native theory submission bound an M2 sandbox")
    require(sql("SELECT count(*) FROM sandbox b JOIN solve_submission s ON s.tenant_id=b.tenant_id "
                "AND b.scope_ref=('contest:' || extract(year FROM s.submitted_at AT TIME ZONE 'UTC')::int "
                f"|| ':submission:' || s.id)::text WHERE s.tenant_id={tenant} AND s.contest_id={contest_id}") == "0",
            "native theory contest created an M2 sandbox")
    print(f"{cfg['DEPLOY_MODE']}: real M8 author/publish/signup, private theory face, J7 task, bound rejudge and audit rollback passed", flush=True)
    wait_for("theory contest actual end time", lambda: datetime.now(timezone.utc) >= end, timeout=100)
    if http("GET", path, token=teacher_token)["status"] == 3:
        http("POST", path + "/end", token=teacher_token)
    if http("GET", path, token=teacher_token)["status"] == 5:
        snapshot = http("POST", path + "/archive", token=teacher_token)
    else:
        snapshot = http("GET", path + "/result-snapshot", token=teacher_token)
    ranks = snapshot["final_ranking"]
    require(http("GET", path, token=teacher_token)["status"] == 6 and len(ranks) == 1
            and ranks[0]["score"] == 100 and ranks[0]["team_id"] == team["id"],
            "theory contest did not archive its actual final score")
    before = sql(state)
    http("POST", submission_path + "/rejudge", token=teacher_token, expected="81003")
    require(sql(state) == before and settled(2), "archived rejudge changed its task or final score")
    print(f"{cfg['DEPLOY_MODE']}: real M8 scheduled end, archive snapshot and post-archive rejudge rejection passed", flush=True)
    return {"status": "PASS", "tenant_id": tenant, "contest_id": contest_id, "problem_seq": problem["seq"],
            "team_id": team["id"], "submission_id": submission_id, "task_id": task_id,
            "judge_result_count": 2, "final_ranking": ranks, "sandbox_count": 0,
            "not_verified": ["private container judging", "browser"]}
