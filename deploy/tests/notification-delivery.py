"""Real notification and business event acceptance against a disposable database."""

import base64
import csv
import hashlib
import hmac
import ipaddress
import io
import json
import os
import queue
import re
import runpy
import secrets
import socket
import subprocess
import tempfile
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from datetime import datetime, timezone
from http.client import RemoteDisconnected
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import ProxyHandler, Request, build_opener


def nats_request(port, token, subject, payload):
    """Use the native request protocol for publish ACKs and JetStream administration."""
    data = payload if isinstance(payload, bytes) else json.dumps(payload).encode()
    inbox = "_INBOX." + secrets.token_hex(12)
    with socket.create_connection(("127.0.0.1", port), timeout=5) as conn, conn.makefile("rb") as wire:
        greeting = wire.readline()
        if not greeting:
            raise ConnectionError("NATS closed before its greeting")
        if not greeting.startswith(b"INFO "):
            raise RuntimeError("NATS did not send its greeting")
        connect = json.dumps({"auth_token": token, "verbose": False, "pedantic": True}).encode()
        conn.sendall(b"CONNECT " + connect + b"\r\n" +
                     f"SUB {inbox} 1\r\nPUB {subject} {inbox} {len(data)}\r\n".encode() + data + b"\r\n")
        while line := wire.readline():
            if line == b"PING\r\n":
                conn.sendall(b"PONG\r\n")
            elif line.startswith(b"MSG "):
                size = int(line.split()[-1])
                body = wire.read(size)
                if wire.read(2) != b"\r\n":
                    raise RuntimeError("NATS response framing failed")
                return json.loads(body)
            elif line.startswith(b"-ERR"):
                raise RuntimeError("NATS rejected the acceptance request")
    raise RuntimeError("NATS closed before its response")


def verify_grade_projection(http, sql, require, wait_for, tenant, student, course, admin_token, student_token):
    grade_root = "/api/v1/grade-center"
    student_root = f"{grade_root}/students/{student}"
    semester = sql(f"SELECT semester_id FROM course WHERE tenant_id={tenant} AND id={course}")
    configs = http("GET", grade_root + "/level-configs", token=admin_token)
    config = next(row for row in configs if row["is_default"])
    config_path = grade_root + "/level-configs/" + config["id"]
    require(not ({"created_at", "updated_at"} & config.keys()), "level config exposed retired metadata")
    original_config = {key: config[key] for key in ("name", "mapping", "warning_rules", "is_default")}
    before = sql(f"SELECT fail_count,min_gpa FROM grade_level_config WHERE id={config['id']}")
    for rules in (None, {}, {"fail_count": 0}, {"min_gpa": 0},
                  {"fail_count": None, "min_gpa": 0}, {"fail_count": 0, "min_gpa": None},
                  {"fail_count": -1, "min_gpa": 0}, {"fail_count": 0.5, "min_gpa": 0},
                  {"fail_count": 2147483648, "min_gpa": 0}, {"fail_count": "0", "min_gpa": 0},
                  {"fail_count": 0, "min_gpa": 4.01}, {"fail_count": 0, "min_gpa": "0"},
                  {"fail_count": 0, "min_gpa": 0, "unknown": True}):
        http("PUT", config_path, {**original_config, "warning_rules": rules}, token=admin_token, expected="B0001")
        http("PUT", grade_root + "/warning-rules", rules, token=admin_token, expected="B0001")
    missing_rules = {key: value for key, value in original_config.items() if key != "warning_rules"}
    http("PUT", config_path, missing_rules, token=admin_token, expected="B0001")
    require(sql(f"SELECT fail_count,min_gpa FROM grade_level_config WHERE id={config['id']}") == before,
            "invalid native warning rules changed stored configuration")
    try:
        for rules in ({"fail_count": 0, "min_gpa": 0}, {"fail_count": 2147483647, "min_gpa": 1.23456789}):
            require(http("PUT", grade_root + "/warning-rules", rules, token=admin_token) == rules,
                    "native warning rules lost zero, max-int or decimal precision")
            require(http("GET", grade_root + "/warning-rules", token=admin_token) == rules,
                    "warning rule reads disagree with the native update")
            check = http("GET", grade_root + "/level-configs", token=admin_token)
            check = next(row for row in check if row['id'] == config['id'])
            require(check['mapping'] == config['mapping'] and check['name'] == config['name'] and
                    check['is_default'] == config['is_default'] and check['warning_rules'] == rules,
                    "warning-only update changed the default mapping or other configuration")
    finally:
        http("PUT", config_path, original_config, token=admin_token)
    require(sql("SELECT count(*) FROM information_schema.tables WHERE table_schema='public' "
                "AND table_name='student_semester_grade'") == "0", "derived GPA storage must be absent")
    summaries = http("GET", student_root + "/gpa", token=student_token)
    page = http("GET", student_root + f"/grades?semester={semester}", token=student_token)
    current = next(row for row in summaries if row["semester_id"] == semester)
    require(all(current[key] == page[key] for key in ("gpa", "cumulative_gpa", "total_credits")),
            "GPA history and detailed grades must calculate from the same authoritative source")
    recalculated = http("POST", student_root + "/recompute", {"semester_id": semester}, token=admin_token)
    require(all(recalculated[key] == current[key] for key in ("gpa", "cumulative_gpa", "total_credits")),
            "manual recompute must return the current projection without a stored summary")
    scanned = http("POST", grade_root + "/warnings/scan", {"semester_id": semester, "student_id": str(student)}, token=admin_token)
    require(scanned["scanned"] == 1, "warning scan must find actual graded students without a GPA summary table")
    changed = {**original_config, "mapping": [
        {"min": 30, "grade": "P", "gpa": 2.5}, {"min": 0, "grade": "F", "gpa": 0},
    ], "warning_rules": {"fail_count": 0, "min_gpa": 4.0}}
    try:
        http("PUT", config_path, changed, token=admin_token)
        changed_summaries = http("GET", student_root + "/gpa", token=student_token)
        changed_summary = next(row for row in changed_summaries if row["semester_id"] == semester)
        changed_page = http("GET", student_root + f"/grades?semester={semester}", token=student_token)
        require(changed_summary["gpa"] == 2.5 and changed_page["gpa"] == 2.5 and
                changed_summary["cumulative_gpa"] == changed_page["cumulative_gpa"],
                "editing the default mapping must affect both GPA endpoints immediately")
        scanned_warning = http("POST", grade_root + "/warnings/scan",
                               {"semester_id": semester, "student_id": str(student)}, token=admin_token)
        require(scanned_warning["scanned"] == 1, "warning scan must process the student's authoritative grades")
        warning_page = http("GET", grade_root + f"/warnings?student_id={student}&semester_id={semester}&page=1&size=100",
                            token=student_token)
        warning = next((row for row in warning_page["list"] if row["type"] == 2), None)
        require(warning is not None and warning["student_id"] == str(student) and
                warning["semester_id"] == semester and "id" not in warning and
                warning["detail"] == {"gpa": 2.5},
                "warning response must identify the product fact by student, semester and type")
        warning_ack = grade_root + f"/warnings/{semester}/2/ack"
        acknowledged = http("POST", warning_ack, token=student_token)
        acknowledged_again = http("POST", warning_ack, token=student_token)
        require(acknowledged["status"] == 2 and acknowledged_again["status"] == 2 and
                "id" not in acknowledged and
                sql(f"SELECT count(*) FROM academic_warning WHERE tenant_id={tenant} AND student_id={student} AND semester_id={semester} AND type=2") == "1",
                "natural-key warning acknowledgement must be idempotent and keep one fact")
        repeated_warning_scan = http("POST", grade_root + "/warnings/scan",
                                    {"semester_id": semester, "student_id": str(student)}, token=admin_token)
        warning_after_rescan = http("GET", grade_root + f"/warnings?student_id={student}&semester_id={semester}&page=1&size=100",
                                    token=student_token)
        warning_after_rescan = next(row for row in warning_after_rescan["list"] if row["type"] == 2)
        require(repeated_warning_scan["created"] == 0 and warning_after_rescan["status"] == 2 and
                sql(f"SELECT count(*) FROM academic_warning WHERE tenant_id={tenant} AND student_id={student} AND semester_id={semester} AND type=2") == "1",
                "repeated natural-key warning scan must preserve acknowledgement and avoid duplicate records")
    finally:
        http("PUT", config_path, original_config, token=admin_token)
    review = sql(f"SELECT review_id FROM grade_lock_outbox WHERE tenant_id={tenant} AND course_id={course} "
                 "ORDER BY revision DESC LIMIT 1")
    http("POST", grade_root + f"/reviews/{review}/unlock", {"comment": "projection acceptance"}, token=admin_token)
    try:
        remaining_summaries = http("GET", student_root + "/gpa", token=student_token)
        remaining_page = http("GET", student_root + f"/grades?semester={semester}", token=student_token)
        remaining = next((row for row in remaining_summaries if row["semester_id"] == semester), None)
        require((remaining is None) == (remaining_page["total"] == 0),
                "semester summary presence must follow remaining published M6 grades")
        if remaining is not None:
            require(all(remaining[key] == remaining_page[key] for key in ("gpa", "cumulative_gpa", "total_credits")),
                    "withdrawing a course must immediately recalculate the semester summary")
        empty = http("POST", student_root + "/recompute", {"semester_id": semester}, token=admin_token)
        require(all(empty[key] == remaining_page[key] for key in ("gpa", "cumulative_gpa", "total_credits")),
                "recompute must return the current M6 projection after course withdrawal")
        scan = http("POST", grade_root + "/warnings/scan", {"semester_id": semester, "student_id": str(student)}, token=admin_token)
        require(scan["scanned"] == (1 if remaining_page["total"] else 0),
                "warning candidates must follow remaining published M6 grades")
    finally:
        http("POST", grade_root + f"/reviews/{review}/approve", {"semester_id": semester}, token=admin_token)
        wait_for("GPA acceptance course relocked", lambda: sql(
            f"SELECT grades_locked FROM course WHERE tenant_id={tenant} AND id={course}") == "t")
    restored = http("GET", student_root + "/gpa", token=student_token)
    restored_summary = next(row for row in restored if row["semester_id"] == semester)
    require(all(restored_summary[key] == current[key] for key in ("gpa", "cumulative_gpa", "total_credits")),
            "republishing must restore the GPA projection from M6 without backfill")
    print("M11 live GPA projection, mapping edit, warning candidates, withdrawal and republish passed", flush=True)


def verify_paper_references(http, sql, require, tenant, teacher_token, peer_token):
    root = '/api/v1/content'
    category = http('POST', root + '/categories', {'name': 'Category ' + secrets.token_hex(4), 'sort': 10}, token=teacher_token)
    require(not ({'created_at','updated_at'} & category.keys()), 'category exposed retired metadata')
    category_path = root + '/categories/' + category['id']
    updated = http('PATCH', category_path, {'name': category['name'] + ' edited', 'sort': 2}, token=teacher_token)
    categories = http('GET', root + '/categories', token=teacher_token)
    require(updated['sort'] == 2 and any(row['id'] == category['id'] and row['name'] == updated['name'] for row in categories),
            'category editing/listing lost explicit ordering after metadata removal')
    http('DELETE', category_path, token=teacher_token)
    require(all(row['id'] != category['id'] for row in http('GET', root + '/categories', token=teacher_token)), 'category deletion was not visible')
    code = 'paper_probe_' + secrets.token_hex(6)
    body = {'q_type': 'true_false', 'statement': 'A zero score still represents a graded result.',
            'max_score': 10, 'answer': True, 'explanation': 'Score presence determines grading.'}
    item = http('POST', root + '/items', {
        'code': code, 'version': '1.0.0', 'type': 3, 'title': 'Paper reference acceptance',
        'difficulty': 1, 'tags': [], 'knowledge_points': [], 'visibility': 1, 'body': body,
    }, token=teacher_token)
    request = {'name': 'Exact content version ' + code, 'gen_mode': 1,
               'items': [{'code': code, 'version': '1.0.0', 'score': 10}]}
    http('POST', root + '/papers', request, token=teacher_token, expected='52004')
    require(sql(f"SELECT count(*) FROM paper WHERE tenant_id={tenant} AND name='{request['name']}'") == '0',
            'rejecting an unpublished paper item must roll back its parent paper')
    http('POST', root + '/items/' + item['id'] + '/publish', token=teacher_token)
    paper = http('POST', root + '/papers', request, token=teacher_token)
    paper_id = paper['paper']['id']
    expected = {'code': code, 'version': '1.0.0', 'score': 10, 'seq': 1}
    for detail in (paper, http('GET', root + '/papers/' + paper_id, token=teacher_token)):
        face = detail['items'][0]
        require(len(detail['items']) == 1 and all(face[key] == value for key, value in expected.items()) and
                face['item']['id'] == item['id'] and 'answer' not in face['body'] and
                'explanation' not in face['body'],
                'paper creation/detail must project labels and a sanitized face from its bound content ID')
    require(sql(f"SELECT item_id FROM paper_item WHERE tenant_id={tenant} AND paper_id={paper_id}") == item['id'],
            'the paper relation must persist only the exact content version identity')
    http('GET', root + '/papers/' + paper_id, token=peer_token, expected='51001')
    http('POST', root + '/items/' + item['id'] + '/deprecate', token=teacher_token)
    history = http('GET', root + '/papers/' + paper_id, token=teacher_token)
    require(history['items'][0]['item']['id'] == item['id'] and history['items'][0]['item']['status'] == 3,
            'deprecating content must preserve already-bound historical paper reads')
    http('POST', root + '/papers', request, token=teacher_token, expected='52004')
    random = http('POST', root + '/papers', {
        'name': 'Random content version ' + code, 'gen_mode': 2,
        'gen_criteria': {'type': 3, 'count': 1, 'default_score': 20},
    }, token=teacher_token)
    regenerated = http('POST', root + '/papers/' + random['paper']['id'] + '/regenerate', token=teacher_token)
    require(len(regenerated['items']) == 1 and regenerated['items'][0]['score'] == 20 and
            sql(f"SELECT count(*) FROM paper_item p JOIN content_item i ON (i.tenant_id,i.id)=(p.tenant_id,p.item_id) "
                f"WHERE p.tenant_id={tenant} AND p.paper_id={random['paper']['id']}") == '1',
            'random creation and regeneration must retain exactly one valid content-version FK')
    print('M5 HTTP manual/random papers, exact version references, private faces, rollback and deprecated history passed', flush=True)


def verify_class_enrollment(http, sql, require, tenant, course, teacher_token, peer_token, student_token, invited):
    course_id = course["id"]
    invited_id = invited["student_id"]
    batch_path = f"/api/v1/teaching/courses/{course_id}/members/batch"
    class_id = sql(f"SELECT org_unit_id FROM account WHERE tenant_id={tenant} AND id={invited_id}")
    roster_path = f"/api/v1/org/classes/{class_id}/students"
    base_id = 980000000000089000
    empty_class = base_id + 200
    course_key = f"tenant_id={tenant} AND course_id={course_id}"
    sql(f"""BEGIN;
INSERT INTO organization_unit(id,tenant_id,kind,parent_id,name,enrollment_year,status)
SELECT {empty_class},tenant_id,kind,parent_id,'Roster acceptance',enrollment_year,status FROM organization_unit
WHERE tenant_id={tenant} AND id={class_id};
INSERT INTO account(id,tenant_id,phone_enc,phone_hash,name,no,base_identity,status,org_unit_id)
SELECT {base_id}+n,tenant_id,phone_enc,sha256(convert_to('roster-' || n,'UTF8')),'Roster ' || n,
       'ROSTER-' || lpad(n::text,3,'0'),1,CASE WHEN n=102 THEN 3 ELSE 2 END,org_unit_id
FROM account CROSS JOIN generate_series(1,102) AS n WHERE tenant_id={tenant} AND id={invited_id};
COMMIT;""")
    try:
        http("POST", batch_path, {"class_id": str(empty_class)}, token=peer_token, expected="61003")
        http("POST", batch_path, {"class_id": str(empty_class)}, token=teacher_token, expected="61010")
        http("POST", batch_path, {"class_id": str(empty_class + 1)}, token=teacher_token, expected="61007")
        http("GET", roster_path, token=student_token, expected="11002")
        expected = sql(f"SELECT id FROM account WHERE tenant_id={tenant} AND org_unit_id={class_id} "
                       "AND base_identity=1 AND status=2 ORDER BY no,id").splitlines()
        require(100 < len(expected) <= 200, "the class must span two directory pages")
        pages = [http("GET", roster_path + f"?page={n}&size=100", token=teacher_token) for n in (1, 2, 3)]
        directory = [row for page in pages for row in page["list"]]
        require(all(page["total"] == len(expected) for page in pages) and not pages[-1]["list"] and
                [row["id"] for row in directory] == expected and all(set(row) == {"id", "name", "no"} for row in directory),
                "class directory must retain exact totals, order and minimal display fields even past the last page")
        def enroll():
            return http("POST", batch_path, {"class_id": class_id}, token=teacher_token)
        with ThreadPoolExecutor(max_workers=2) as pool:
            first, second = [pool.submit(enroll) for _ in range(2)]
            members, repeated = first.result(), second.result()
        require(members == repeated and [row["student_id"] for row in members] == expected and
                [(m["student_name"], m["student_no"]) for m in members] == [(s["name"], s["no"]) for s in directory] and
                all((row == invited if row["student_id"] == invited_id else row["join_mode"] == 2) for row in members),
                "concurrent class enrollment must return the entire ordered roster with original invitation membership")
        require(sql(f"SELECT count(*) FROM course_member WHERE {course_key}") == str(len(expected)),
                "retries must leave one membership per eligible student")
    finally:
        sql(f"BEGIN; DELETE FROM course_member WHERE {course_key} AND student_id<>{invited_id}; "
            f"DELETE FROM account WHERE tenant_id={tenant} AND id BETWEEN {base_id+1} AND {base_id+102}; "
            f"DELETE FROM organization_unit WHERE tenant_id={tenant} AND id={empty_class}; COMMIT;")
    print(f"M1/M6 HTTP class roster and enrollment passed for {len(expected)} students, including concurrent retries, role checks and empty-class handling", flush=True)


def verify_submission_facts(cfg, http, sql, require, wait_for, tenant, semester_id, teacher_token, student_token, restart_server):
    content_root = '/api/v1/content'
    teaching_root = '/api/v1/teaching'
    marker = secrets.token_hex(6)
    questions = []
    for index, (kind, score, answer) in enumerate((('true_false', 10, True), ('short_answer', 20, 'manual reference'))):
        code = f'submission_facts_{marker}_{index}'
        item = http('POST', content_root + '/items', {
            'code': code, 'version': '1.0.0', 'type': 3, 'title': 'Submission facts ' + kind,
            'difficulty': 1, 'tags': [], 'knowledge_points': [], 'visibility': 1,
            'body': {'q_type': kind, 'statement': 'Verify accepted grading facts.', 'max_score': score, 'answer': answer},
        }, token=teacher_token)
        http('POST', content_root + '/items/' + item['id'] + '/publish', token=teacher_token)
        questions.append({'item_code': code, 'item_version': '1.0.0', 'score': score, 'seq': index + 1})
    course = http('POST', teaching_root + '/courses', {
        'name': 'Submission projection ' + marker, 'semester_id': semester_id, 'type': 1,
        'difficulty': 1, 'credits': 1, 'schedule': [],
        'start_at': '2099-01-01T00:00:00Z', 'end_at': '2099-06-01T00:00:00Z',
    }, token=teacher_token)
    course_path = teaching_root + '/courses/' + course['id']
    chapter = http('POST', course_path + '/chapters', {'title': 'Submission facts', 'sort': 1}, token=teacher_token)
    http('POST', teaching_root + f"/chapters/{chapter['id']}/lessons", {
        'title': 'Submission facts', 'content_type': 2, 'content_ref': {'markdown': 'Mixed grading facts'}, 'sort': 1,
    }, token=teacher_token)
    http('POST', course_path + '/publish', token=teacher_token)
    http('POST', teaching_root + '/courses/join', {'invite_code': course['invite_code']}, token=student_token)
    assignment = http('POST', course_path + '/assignments', {
        'title': 'Mixed grading facts', 'due_at': '2099-05-01T00:00:00Z',
        'max_attempts': 2, 'late_policy': 3, 'items': questions,
    }, token=teacher_token)['assignment']
    assignment_path = teaching_root + '/assignments/' + assignment['id']
    update_body = {'title': assignment['title'], 'due_at': assignment['due_at'],
                   'max_attempts': 2, 'late_policy': 2, 'items': questions}
    for penalty in (None, {}, {'points': None}, {'percent': None}, {'points': '0'},
                    {'percent': -1}, {'percent': 100.01}, {'points': 2147483648},
                    {'points': 1, 'percent': 1}, {'unknown': 0}):
        http('PATCH', assignment_path, {**update_body, 'late_penalty': penalty}, token=teacher_token, expected='62002')
    for penalty in ({'points': 0}, {'points': 12.125}, {'points': 2147483647},
                    {'percent': 12.5}, {'percent': 1e-7}, {'percent': 0}):
        updated = http('PATCH', assignment_path, {**update_body, 'late_penalty': penalty}, token=teacher_token)['assignment']
        require(updated['late_penalty'] == penalty, 'native penalty lost a zero, decimal or selected mode')
        detail = http('GET', assignment_path, token=teacher_token)
        require(detail['assignment']['late_penalty'] == penalty, 'assignment detail lost its native grading policy')
        kind = 1 if 'points' in penalty else 2
        value = next(iter(penalty.values()))
        stored_kind, stored_value = sql(f"SELECT late_penalty_kind,late_penalty_value FROM assignment WHERE id={assignment['id']}").split('|')
        require(int(stored_kind) == kind and float(stored_value) == value, 'API penalty did not reach the native columns')
    http('PATCH', assignment_path, {**update_body, 'late_policy': 3, 'late_penalty': {'points': 0}}, token=teacher_token, expected='62002')
    http('PATCH', assignment_path, {**update_body, 'late_policy': 3, 'late_penalty': {}}, token=teacher_token)
    http('POST', assignment_path + '/publish', token=teacher_token)
    detail = http('GET', assignment_path, token=student_token)
    automatic, manual = (str(seq) for seq in (1, 2))
    student_id = http('GET', '/api/v1/me', token=student_token)['account']['id']
    before = sql(f"SELECT count(*) FROM teaching_grade_event_outbox WHERE tenant_id={tenant} AND course_id={course['id']}")
    submission_ids = []
    for correct, manual_score in ((True, 17), (False, 0)):
        answers = {automatic: correct, manual: 'student answer'}
        http('POST', assignment_path + '/draft', {'content': answers}, token=student_token)
        submitted = http('POST', assignment_path + '/submit', {'answers': answers}, token=student_token)
        submission_id = submitted['id']
        submission_ids.append(submission_id)
        path = teaching_root + '/submissions/' + submission_id
        require(submitted['content'] == answers and submitted['manual_max_score'] == 20 and submitted['status'] == 1
                and submitted.get('final_score') is None, 'formal submission did not retain its immutable answers and pending state')
        require(not http('GET', assignment_path + '/draft', token=student_token)['exists'],
                'formal submission did not atomically consume the autosave draft')
        if not correct:
            def limited_retry():
                return sql(f"SELECT count(*) FROM submission_judge_outbox WHERE tenant_id={tenant} AND submission_id={submission_id} "
                           "AND status=1 AND retry_count>0 AND next_attempt_at>clock_timestamp() AND last_error LIKE '%32006%'") == '1'
            wait_for('M3 rate rejection persisted as a delayed M6 dispatch', limited_retry)
            retry_state_query = (f"SELECT retry_count, extract(epoch FROM next_attempt_at) FROM submission_judge_outbox "
                                 f"WHERE tenant_id={tenant} AND submission_id={submission_id}")
            retry_before, next_before = sql(retry_state_query).split('|')
            restart_server()
            retry_after, next_after = sql(retry_state_query).split('|')
            require(int(retry_after) >= int(retry_before) and
                    (next_after == next_before if retry_after == retry_before else float(next_after) >= float(next_before)),
                    'server restart reset or rewrote the persisted submission retry deadline without a new attempt')
        def automatic_complete():
            row = http('GET', path, token=student_token)
            return row['status'] == 2 and row.get('auto_score') == (10 if correct else 0) and row.get('final_score') is None
        wait_for('real M6 outbox to M3 theory result callback', automatic_complete, timeout=60)
        require(sql(f"SELECT count(*) FROM submission_judge_outbox WHERE tenant_id={tenant} AND submission_id={submission_id}") == '1',
                'short answer entered the automatic queue or objective item was omitted')
        require(sql(f"SELECT content_ref - 'answers' FROM submission WHERE tenant_id={tenant} AND id={submission_id}") == '{}',
                'formal submission copied grading metadata beside its answers')
        http('POST', path + '/grade', {'score': 21, 'comment': 'out of range'}, token=teacher_token, expected='62002')
        graded = http('POST', path + '/grade', {'score': manual_score, 'comment': 'verified manual facts'}, token=teacher_token)
        final = (10 if correct else 0) + manual_score
        require(graded['status'] == 3 and graded['manual_score'] == manual_score and graded['final_score'] == final,
                'manual grading did not read fresh native objective and manual facts')
        student_read = http('GET', path, token=student_token)
        require(student_read['final_score'] == final and student_read['content'] == answers,
                'student result lost a legitimate zero or immutable answers')
    require(int(sql(f"SELECT count(*) FROM teaching_grade_event_outbox WHERE tenant_id={tenant} AND course_id={course['id']} AND student_id={student_id}")) == int(before) + 2,
            'completed mixed submissions did not each atomically enqueue their course-grade event')
    require(sql(f"SELECT count(*) FROM judge_task WHERE tenant_id={tenant} AND source_ref IN "
                f"(SELECT 'teaching:' || extract(year FROM submitted_at AT TIME ZONE 'UTC')::int || ':submission-item:' || id || '-{automatic}' "
                f"FROM submission WHERE id IN ({','.join(submission_ids)}))") == '2',
            'native objective submission facts did not reach two real M3 tasks')
    print(f"{cfg['DEPLOY_MODE']}: M6 mixed formal submissions, draft consumption, real M3 callbacks, derived maxima/status, manual range and zero-grade events passed", flush=True)


def verify_alert_rule_scope_projection(http, sql, require, wait_for, tenant, admin_token, platform_token=None):
    path = "/api/v1/admin/alert-rules"
    condition = {"operator": "gte", "threshold": 0, "duration_seconds": 0}
    invalid_name = "Invalid native condition " + secrets.token_hex(4)
    before_invalid = sql(f"SELECT count(*) FROM alert_rule WHERE tenant_id={tenant}")
    for invalid in (
        None, {}, {"operator": "gt", "duration_seconds": 0},
        {"operator": "gt", "threshold": 0},
        {**condition, "threshold": None}, {**condition, "threshold": "0"},
        {**condition, "threshold": float("inf")},
        {**condition, "operator": "eq"}, {**condition, "duration_seconds": -1},
        {**condition, "duration_seconds": 0.5}, {**condition, "duration_seconds": 2147483648},
        {**condition, "duration_seconds": None}, {**condition, "unused": True},
    ):
        http("POST", path, {
            "name": invalid_name, "metric": "sandbox.active_count",
            "condition": invalid, "level": 1, "enabled": True,
        }, token=admin_token, expected="94001")
    require(sql(f"SELECT count(*) FROM alert_rule WHERE tenant_id={tenant}") == before_invalid,
            "invalid fixed alert conditions must fail before any database write")
    school_rule = http("POST", path, {
        "name": "Database ownership projection " + secrets.token_hex(4), "metric": "sandbox.active_count",
        "condition": condition, "level": 1, "enabled": True,
    }, token=admin_token)
    require(not ({"created_at", "updated_at"} & school_rule.keys()), "alert rule exposed retired metadata")
    require(school_rule["scope"] == 2 and school_rule["tenant_id"] == str(tenant) and
            school_rule["condition"] == condition,
            "school alert-rule ownership and public scope must derive from authenticated tenant identity")
    rule_id = school_rule["id"]
    require(sql(f"SELECT operator,threshold,duration_seconds FROM alert_rule WHERE id={rule_id}") == "gte|0|0",
            "zero threshold and duration must reach native SQL columns without coercion or omission")
    wait_for("native zero-condition alert worker", lambda: sql(
        f"SELECT count(*) FROM alert_event WHERE rule_id={rule_id} AND tenant_id={tenant}") == "1")
    wait_for("continued native alert observation", lambda: sql(
        f"SELECT observed_at > triggered_at + interval '2 seconds' FROM alert_evaluation e "
        f"JOIN alert_event v ON v.rule_id=e.rule_id AND v.tenant_id=e.tenant_id "
        f"WHERE e.rule_id={rule_id} AND e.tenant_id={tenant}") == "t")
    require(sql(f"SELECT count(*) FROM alert_event WHERE rule_id={rule_id}") == "1",
            "a sustained breach must not create a duplicate event on the next sample")
    revised_condition = {"operator": "gte", "threshold": -1.25, "duration_seconds": 1}
    http("PATCH", path + "/" + rule_id, {
        "name": school_rule["name"], "metric": school_rule["metric"], "condition": revised_condition,
        "level": 1, "enabled": True,
    }, token=admin_token)
    wait_for("revised native duration alert worker", lambda: sql(
        f"SELECT count(*) FROM alert_event WHERE rule_id={rule_id} AND tenant_id={tenant}") == "2")
    require(sql(f"SELECT revision,operator,threshold,duration_seconds FROM alert_rule WHERE id={rule_id}") ==
            "2|gte|-1.25|1", "editing the typed condition must increment the revision and start a new window")
    updated_school_rule = http("PATCH", path + "/" + school_rule["id"], {
        "name": school_rule["name"], "metric": school_rule["metric"], "condition": revised_condition,
        "level": 1, "enabled": False,
    }, token=admin_token)
    require(updated_school_rule["scope"] == 2 and updated_school_rule["tenant_id"] == str(tenant),
            "updating a school alert rule must preserve identity-derived ownership")
    if platform_token:
        global_rule = http("POST", path, {
            "name": "Global ownership projection " + secrets.token_hex(4), "metric": "sandbox.active_count",
            "condition": condition, "level": 1, "enabled": False,
        }, token=platform_token)
        require(global_rule["scope"] == 1 and not global_rule.get("tenant_id"),
                "platform alert-rule scope must derive from its null tenant ownership")
        listed_global_rules = http("GET", path, token=platform_token)
        require(any(row["id"] == global_rule["id"] and row["scope"] == 1 for row in listed_global_rules),
                "platform alert-rule listing must project global scope from tenant ownership")
    print("M9 native alert conditions, strict invalid-input rejection, real duration/revision evaluation, single-event windows and owner-derived scope passed", flush=True)


def verify_statistics_projection(http, sql, require, wait_for, tenant, admin_token, platform_token=None):
    common = {"account_count", "active_account_count", "course_count", "active_course_count",
              "experiment_count", "active_instance_count", "contest_count", "active_contest_count",
              "active_sandbox_count", "learning_duration_sec"}
    history = http("GET", "/api/v1/admin/school/statistics?from=2026-06-19&to=2026-06-19", token=admin_token)
    require(len(history) == 1 and history[0]["scope"] == 2 and history[0]["tenant_id"] == str(tenant) and
            set(history[0]["metrics"]) == common and history[0]["metrics"]["learning_duration_sec"] == 3600,
            "school historical trend must project exactly its saved typed metrics without realtime-only keys")
    today = datetime.now(timezone.utc).date().isoformat()
    for scope, token, predicate in (("school", admin_token, f"tenant_id={tenant}"),
                                     ("platform", platform_token, "tenant_id IS NULL")):
        if not token:
            continue
        wait_for(scope + " typed daily snapshot worker", lambda: sql(
            f"SELECT count(*) FROM platform_statistics WHERE {predicate} AND stat_date='{today}'") == "1")
        rows = http("GET", f"/api/v1/admin/{scope}/statistics?from={today}&to={today}", token=token)
        expected = common | ({"tenant_count"} if scope == "platform" else set())
        require(len(rows) == 1 and rows[0]["date"] == today and set(rows[0]["metrics"]) == expected and
                all(isinstance(value, int) and value >= 0 for value in rows[0]["metrics"].values()),
                scope + " daily snapshot worker/API lost integer metric or scope semantics")
        if scope == "platform":
            require(rows[0]["scope"] == 1 and not rows[0].get("tenant_id") and
                    rows[0]["metrics"]["tenant_count"] == int(sql("SELECT count(*) FROM tenant")),
                    "platform trend must retain the platform-only school count")
    print("M9 historical trend and real daily snapshot worker/API with fixed integer metrics and platform/school scope passed", flush=True)


def verify_experiment_locked_score(http, sql, require, wait_for, connection, tenant, instance, report, token, previous_event):
    root = Path(__file__).resolve().parents[2]
    query = runpy.run_path(str(root / "deploy/tests/database-bootstrap.py"))["sqlc_query"]
    grade = query("experiment", "GradeExperimentReport")
    event = query("experiment", "CreateExperimentEventOutbox")
    event_id = 980000000000140001
    payload = {**previous_event, "event_id": str(event_id), "score": 141,
               "trace_id": "ci-locked-score", "scored_at": datetime.now(timezone.utc).isoformat()}
    arguments = {"id": str(event_id), "tenant_id": tenant, "experiment_id": str(payload["experiment_id"]),
                 "aggregate_id": instance, "subject": "1", "event_revision": "0",
                 "payload": "'" + json.dumps(payload).replace("'", "''") + "'"}
    for name, value in arguments.items():
        event = event.replace(f"sqlc.arg({name})", value)
    require("sqlc." not in event, "concurrent score writer must execute the canonical outbox query")
    grade = (grade.replace("$1", tenant).replace("$2", report["instance_id"])
             .replace("$3", report["student_id"]).replace("$4", "'41'")
             .replace("$5", "'concurrent score writer'"))
    before = int(sql(f"SELECT count(*) FROM experiment_event_outbox WHERE tenant_id={tenant} AND aggregate_id={instance} AND subject=1"))
    activity = sql(f"SELECT last_active_at FROM experiment_instance WHERE tenant_id={tenant} AND id={instance}")
    command, env = connection
    path = f"/api/v1/experiment/instances/{report['instance_id']}/reports/{report['student_id']}/grade"
    request = {"manual_score": 41, "comment": "same score after lock wait", "submitted_at": report["submitted_at"]}
    with ThreadPoolExecutor(max_workers=2) as workers, subprocess.Popen(
        [*command, "-q"], env=env, text=True, encoding="utf-8", stdin=subprocess.PIPE,
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
    ) as writer:
        try:
            writer.stdin.write(f"BEGIN; SET LOCAL app.tenant_id='{tenant}'; SET LOCAL ROLE chaimir_app; "
                               "SET LOCAL idle_in_transaction_session_timeout='20s'; "
                               f"SELECT id FROM experiment_instance WHERE tenant_id={tenant} AND id={instance} FOR UPDATE;" + chr(10))
            writer.stdin.flush()
            require(workers.submit(writer.stdout.readline).result(timeout=10).strip() == instance,
                    "score concurrency fixture must hold the exact instance lock")
            waiting = workers.submit(http, "POST", path, request, token=token, timeout=25)
            wait_for("real M7 grade request waiting for its instance lock", lambda: sql(
                "SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' "
                "AND position('GetExperimentInstanceForUpdate' IN query)>0") == "1", timeout=10)
            output, _ = writer.communicate(grade + chr(10) + event + chr(10) + "COMMIT;" + chr(10), timeout=10)
            require(writer.returncode == 0, f"concurrent score writer failed: {output[-800:]}")
            require(waiting.result(timeout=15)["manual_score"] == 41, "waiting M7 grade request did not complete")
        finally:
            if writer.poll() is None:
                writer.kill()
                writer.wait(timeout=5)
    require(int(sql(f"SELECT count(*) FROM experiment_event_outbox WHERE tenant_id={tenant} AND aggregate_id={instance} AND subject=1")) == before + 1,
            "lock wait used an old aggregate snapshot and emitted a duplicate score revision")
    require(sql(f"SELECT score FROM experiment_instance_score WHERE tenant_id={tenant} AND instance_id={instance}") == "141.00" and
            sql(f"SELECT last_active_at FROM experiment_instance WHERE tenant_id={tenant} AND id={instance}") == activity,
            "live score projection or instance activity changed incorrectly during regrade")
    http("POST", path, {"manual_score": 29.5, "comment": "restore acceptance score", "submitted_at": report["submitted_at"]}, token=token)
    wait_for("restored derived group score", lambda: sql(
        f"SELECT count(*) FROM course_experiment_score WHERE tenant_id={tenant} AND instance_id={instance} AND score=129.50") == "2")
    print("M7 real HTTP row-lock wait, fresh score snapshot, single outbox revision and unchanged activity passed", flush=True)


def isolated_kubeconfig(tmp):
    # An unreachable, credential-free cluster keeps this fixture independent of every real kubeconfig.
    kubeconfig = tmp / "kubeconfig.json"
    kubeconfig.write_text(json.dumps({"apiVersion": "v1", "kind": "Config", "current-context": "fixture",
                                     "clusters": [{"name": "fixture", "cluster": {"server": "https://127.0.0.1:1"}}],
                                     "contexts": [{"name": "fixture", "context": {"cluster": "fixture", "user": "fixture"}}],
                                     "users": [{"name": "fixture", "user": {}}]}), encoding="utf-8")
    return kubeconfig


def verify_contest_env_recovery(http, sql, require, tenant, contest_id, student_token):
    seq, team, year, member = sql(
        "SELECT s.problem_seq,s.team_id,extract(year FROM c.created_at AT TIME ZONE 'UTC')::int,s.submitter_id "
        "FROM solve_submission s JOIN contest c ON (c.tenant_id,c.id)=(s.tenant_id,s.contest_id) "
        f"WHERE s.tenant_id={tenant} AND s.contest_id={contest_id}").split("|")
    ref = f"contest-problem:{seq}"
    source = f"contest:{year}:solve-env:{contest_id}-{seq}-{team}-" + hashlib.sha256(ref.encode()).hexdigest()[:16]
    path = f"/api/v1/contest/contests/{contest_id}/problems/{seq}/env?request_ref={ref}"
    http("GET", path, token=student_token, expected="11005")
    sql("REVOKE SELECT ON sandbox FROM chaimir_app")
    try:
        http("GET", path, token=student_token, expected="83004")
    finally:
        sql("GRANT SELECT ON sandbox TO chaimir_app")

    # The leased, failed row exercises recovery reads only. No Pod is claimed as ready.
    sandbox = secrets.randbits(60) + 1
    sql(f"INSERT INTO sandbox (id,tenant_id,source_ref,scope_ref,composition_digest,access_profile,owner_account_id,"
        "phase,status,code_storage_key,expire_at,resource_lease_token,resource_lease_until) "
        f"SELECT {sandbox},c.tenant_id,'{source}','{source}',p.composition_digest,2,c.organizer_id,1,6,'',"
        "c.end_at,'fixture-recovery',now()+interval '2 minutes' FROM contest c JOIN contest_problem p "
        f"ON (p.tenant_id,p.contest_id)=(c.tenant_id,c.id) WHERE c.tenant_id={tenant} AND c.id={contest_id} AND p.seq={seq}")
    try:
        http("GET", path, token=student_token, expected="11005")
        sql("INSERT INTO contest_access_grant (id,tenant_id,contest_id,team_id,sandbox_id,member_tenant_id,"
            "member_account_id,source_ref,grant_version,status,expires_at) "
            f"VALUES ({sandbox},{tenant},{contest_id},{team},{sandbox},{tenant},{member},'{source}',1,1,now()+interval '1 hour')")
        env = http("GET", path, token=student_token)
        require(env == {"sandbox_id": str(sandbox), "source_ref": source, "status": 6},
                "M8 did not restore the exact failed sandbox for its authorized member")
        sql(f"UPDATE contest_access_grant SET status=2,grant_version=2 WHERE tenant_id={tenant} AND sandbox_id={sandbox}")
        http("GET", path, token=student_token, expected="82003")
        sql(f"UPDATE sandbox SET status=5 WHERE tenant_id={tenant} AND id={sandbox}")
        http("GET", path, token=student_token, expected="11005")
    finally:
        sql(f"DELETE FROM contest_access_grant WHERE tenant_id={tenant} AND sandbox_id={sandbox}; "
            f"DELETE FROM sandbox WHERE tenant_id={tenant} AND id={sandbox}")
    print("M8 HTTP environment recovery: missing, unavailable, ungranted, failed, revoked and destroyed passed", flush=True)
    return seq


def editor_gateway(args, tmp, host_env, run, cfg, upstream, proxy):
    # Resolve the two deployment hosts only in this disposable Chrome profile. The native
    # backend reaches exactly the frozen Service through kubectl's loopback tunnel.
    key, cert = tmp / "tls.key", tmp / "tls.crt"
    run(args.openssl, "req", "-x509", "-nodes", "-newkey", "rsa:2048", "-days", "1", "-subj", "/CN=www.chaimir.io",
        "-addext", "subjectAltName=DNS:www.chaimir.io,DNS:tools.chaimir.io", "-keyout", key, "-out", cert, env=host_env)
    pub = run(args.openssl, "x509", "-in", cert, "-pubkey", "-noout", env=host_env)
    der = base64.b64decode(''.join(pub.splitlines()[1:-1]), validate=True)
    pin = base64.b64encode(hashlib.sha256(der).digest()).decode()
    mounts = [v for f in (cert, key) for v in ("--mount", f"type=bind,source={f},target=/etc/nginx/{f.name},readonly")]
    web_port = cfg["editor_https"]
    gateway_port = cfg["editor_gateway"]
    bind = "" if os.name == "nt" else "127.0.0.1:"
    if os.name == "nt":
        mounts.extend(["-p", f"127.0.0.1:{web_port}:8443", "-p", f"127.0.0.1:{gateway_port}:8081"])
        web_port, gateway_port = 8443, 8081
    ssl = f"listen {bind}{web_port} ssl; ssl_certificate /etc/nginx/tls.crt; ssl_certificate_key /etc/nginx/tls.key;"
    servers = f"""
    server {{ {ssl} server_name tools.chaimir.io;
        {proxy.replace('location /api/', 'location ' + cfg['editor_path'])}
        location / {{ return 404; }}
    }}
    server {{ listen {bind}{gateway_port};
        if ($host != {cfg['editor_host']}) {{ return 403; }}
        location / {{ proxy_http_version 1.1; proxy_set_header Host $http_host;
            proxy_set_header Upgrade $http_upgrade; proxy_set_header Connection $api_connection;
            proxy_pass http://{upstream}:{cfg['editor_forward']}; }}
    }}
    """
    rules = ','.join(f"MAP {host}.chaimir.io:443 127.0.0.1:{cfg['editor_https']}" for host in ('www', 'tools'))
    return ssl, servers, mounts, ["--no-proxy-server", f"--host-resolver-rules={rules}", f"--ignore-certificate-errors-spki-list={pin}"]


def browser_runner(args, clean, tmp, cfg, host_env, run, require, unused_port, wait_for, docker, *, stage="browser"):
    root = Path(__file__).resolve().parents[2]
    config = tmp / "nginx.conf"
    nginx = (root / "images/service/frontend/nginx.conf").read_text(encoding="utf-8")
    port = unused_port()
    upstream = "host.docker.internal" if os.name == "nt" else "127.0.0.1"
    network = ["-p", "127.0.0.1::8080"] if os.name == "nt" else ["--network=host"]
    if os.name != "nt":
        nginx = nginx.replace("listen 8080;", f"listen 127.0.0.1:{port};")
    nginx = nginx.replace("http {", "http {\n"
                          f"    upstream acceptance_api {{ server {upstream}:{cfg['HTTP_PORT']}; keepalive 16; }}\n"
                          "    map $http_upgrade $api_connection { default upgrade; '' ''; }\n"
                          "    log_format acceptance '$request_method $uri $status $request_time "
                          "$upstream_connect_time $upstream_header_time $upstream_response_time';", 1)
    nginx = nginx.replace("access_log /dev/stdout;", "access_log /dev/stdout acceptance;")
    proxy = ("location /api/ { proxy_http_version 1.1; "
             "proxy_set_header Host $http_host; "
             "proxy_set_header Upgrade $http_upgrade; proxy_set_header Connection $api_connection; "
             "proxy_pass http://acceptance_api; }\n")
    nginx = nginx.replace("location / {", proxy + "location / {", 1)
    editor = stage == "chain" and args.release_editor_image
    browser_flags = []
    tool_origin = "https://tools.example.invalid"
    if editor:
        tool_origin = "https://tools.chaimir.io"
        ssl, servers, mounts, browser_flags = editor_gateway(args, tmp, host_env, run, cfg, upstream, proxy)
        network = ([] if os.name == "nt" else ["--network=host"]) + mounts
        nginx = re.sub(r"listen (?:127\.0\.0\.1:)?\d+;", ssl, nginx, count=1)
        nginx = nginx.replace("server_name _;", "server_name www.chaimir.io;")
        nginx = nginx.replace("    server {", servers + "    server {", 1)
    config.write_text(nginx, encoding="utf-8")
    runtime = tmp / "runtime-config.json"
    runtime.write_text(json.dumps({
        "deploymentMode": cfg["DEPLOY_MODE"], "sandboxToolOrigin": tool_origin}), encoding="utf-8")
    frontend_image = run(*docker, "image", "inspect", "--format", "{{.Id}}", args.frontend_image, env=host_env)
    print(f"{cfg['DEPLOY_MODE']}: frontend image {args.frontend_image} {frontend_image}", flush=True)
    frontend = run(*docker, "create", "--pull=never", "--read-only", "--cap-drop=ALL",
                   "--security-opt=no-new-privileges", "--memory=128m", "--cpus=0.5",
                   "--tmpfs", "/var/run:rw,uid=101,gid=101,mode=0755",
                   "--tmpfs", "/var/cache/nginx:rw,uid=101,gid=101,mode=0755",
                   "--mount", f"type=bind,source={config},target=/etc/nginx/nginx.conf,readonly",
                   "--mount", f"type=bind,source={runtime},target=/usr/share/nginx/html/runtime-config.json,readonly",
                   *network, frontend_image, env=host_env)
    clean.callback(run, *docker, "rm", "--force", frontend, env=host_env)
    run(*docker, "start", frontend, env=host_env)
    if os.name == "nt" and not editor:
        port = run(*docker, "port", frontend, "8080/tcp", env=host_env).removeprefix("127.0.0.1:")
    debug_port = unused_port()
    browser_evidence = args.evidence_dir / f"{stage}-{cfg['DEPLOY_MODE']}"
    browser_evidence.mkdir(exist_ok=True)
    def save_frontend_requests():
        raw = subprocess.run([*docker, "logs", frontend], env=host_env, capture_output=True, timeout=15, text=True)
        require(raw.returncode == 0, "Could not read the browser acceptance proxy log")
        rows = [line for line in raw.stdout.splitlines() if re.fullmatch(r"[A-Z]+ /api/[^?\s]+ [0-9]{3} [0-9.]+ [0-9., -]+", line)]
        (browser_evidence / "proxy-requests.log").write_text("\n".join(rows) + "\n", encoding="utf-8")
    clean.callback(save_frontend_requests)
    chrome_log = clean.enter_context((tmp / "chrome.log").open("ab"))
    clean.callback(lambda: (browser_evidence / "chrome.log").write_bytes((tmp / "chrome.log").read_bytes()))
    chrome_env = {**host_env, "HOME": str(tmp), "USERPROFILE": str(tmp)}
    if os.name == "nt":
        for key, path in (("LOCALAPPDATA", tmp / "AppData/Local"), ("APPDATA", tmp / "AppData/Roaming")):
            path.mkdir(parents=True, exist_ok=True)
            chrome_env[key] = str(path)
    chrome = subprocess.Popen([args.browser, *browser_flags, "--headless=new", "--no-first-run", "--no-default-browser-check",
                               "--disable-background-networking", "--window-size=1440,1000",
                               f"--user-data-dir={tmp / 'chrome'}", f"--remote-debugging-port={debug_port}", "about:blank"],
                              env=chrome_env, stdout=chrome_log, stderr=chrome_log,
                              **({"creationflags": subprocess.CREATE_NO_WINDOW} if os.name == "nt" else {}))
    def stop_browser():
        try:
            chrome.wait(timeout=10)
        except subprocess.TimeoutExpired:
            if os.name == "nt":
                subprocess.run(["taskkill", "/PID", str(chrome.pid), "/T", "/F"],
                               env=host_env, capture_output=True, timeout=15)
            chrome.kill()
            chrome.wait(timeout=15)
    clean.callback(stop_browser)

    opener = build_opener(ProxyHandler({}))

    def debugger_ready():
        if chrome.poll() is not None:
            raise RuntimeError(f"Chrome exited before debugging startup: {chrome.returncode}")
        try:
            with opener.open(f"http://127.0.0.1:{debug_port}/json/version", timeout=1) as response:
                return json.load(response)["webSocketDebuggerUrl"]
        except (URLError, TimeoutError):
            return None

    debugger = wait_for("Chrome debugging endpoint", debugger_ready)
    browser_env = {**host_env, "ACCEPTANCE_PASSWORD": cfg["BOOTSTRAP_ADMIN_PASSWORD"]}
    return ["node", root / "deploy/tests/business-browser.mjs", debugger,
            "https://www.chaimir.io" if editor else f"http://127.0.0.1:{port}", browser_evidence], browser_env


def verify(args, host_env, cfg, sql, run, require, unused_port, connection):
    linked = args.business_scope == "experiment-contest"
    release_only = args.business_scope == "experiment-release"
    grade_only = args.business_scope == "grade-projection"
    tenant = cfg["SCHOOL_TENANT_ID"] or "910000000000000001"
    if not grade_only:
        if release_only:
            instance_id, sandbox_id, source, scope = sql(
                "SELECT i.id, b.id, b.source_ref, b.scope_ref FROM experiment_instance i "
                "JOIN sandbox b ON i.tenant_id=b.tenant_id AND b.id=(i.sandbox_refs->0->>'sandbox_id')::bigint "
                f"WHERE i.tenant_id={tenant} AND i.status=4 AND b.status=5").split("|")
            require(scope == source + ":scope:" + instance_id and source.endswith(":instance:" + instance_id),
                    "unexpected experiment fixture generation")
        else:
            contest_id, source, scope, sandbox_id = sql(
                f"SELECT contest_id,('contest:' || extract(year FROM submitted_at AT TIME ZONE 'UTC')::int || ':submission:' || id)::text,('contest:' || extract(year FROM submitted_at AT TIME ZONE 'UTC')::int || ':submission:' || id)::text,sandbox_id FROM solve_submission WHERE tenant_id={tenant}").split("|")
        frozen_sandbox = json.loads(sql(
            "SELECT c.snapshot FROM sandbox s "
            "JOIN sandbox_composition c ON c.composition_digest=s.composition_digest "
            f"WHERE s.tenant_id={tenant} AND s.id={sandbox_id}"))
        frozen_runtime, = frozen_sandbox["runtimes"]
        revoked_image = frozen_runtime["image_url"]
        proofs = json.loads(cfg["PLATFORM_IMAGE_ATTESTATIONS_JSON"])
        removed_proofs = [proof for proof in proofs if proof["image_url"] == revoked_image]
        require(removed_proofs, "acceptance runtime image is absent from the admitted image proof set")
        after_revocation = json.dumps([proof for proof in proofs if proof["image_url"] != revoked_image],
                                      separators=(",", ":"))
        if not release_only:
            cfg["PLATFORM_IMAGE_ATTESTATIONS_JSON"] = after_revocation
        cfg["SANDBOX_RECYCLE_POLL_INTERVAL_SECONDS"] = "2"
    teacher, student, peer = (int(sql("SELECT id FROM account "
                               f"WHERE tenant_id={tenant} AND no='{number}'"))
                             for number in ("T20260002", "S20260001", "T20260003"))
    typ = "assignment.published"
    prefix = "notify:2026:delivery:"
    rate_key = f"tenant:{tenant}:notify:send:{typ}"
    docker_host = "npipe:////./pipe/dockerDesktopLinuxEngine" if os.name == "nt" else "unix:///var/run/docker.sock"
    docker = ("docker", "--host", docker_host)
    cfg = {**cfg, "SNOWFLAKE_NODE_ID": "0", "REDIS_HOST": "127.0.0.1", "REDIS_PASSWORD": secrets.token_hex(24),
           "NATS_TOKEN": secrets.token_hex(24), "HTTP_ADDR": "127.0.0.1", "HTTP_PORT": str(unused_port()),
           "JWT_SIGNING_KEY": secrets.token_hex(32), "GRADE_TRANSCRIPT_SIGNING_KEY": secrets.token_hex(32),
           "SMS_HTTP_ENDPOINT": "https://sms.example.invalid/send", "SMS_HTTP_TOKEN": secrets.token_hex(24),
           "SMS_TEMPLATE_LOGIN": "fixture-login", "SMS_TEMPLATE_RESET": "fixture-reset",
           "SMS_TEMPLATE_CHANGE_PHONE": "fixture-phone", "NOTIFY_SEND_RATE_WINDOW_SECONDS": "3600",
           "NOTIFY_SEND_RATE_MAX": "2", "NATS_CONSUMER_RETRY_MAX": "3",
           "NATS_CONSUMER_RETRY_DELAY_MS": "2000", "NATS_CONSUMER_ACK_WAIT_SECONDS": "10",
           "CONTEST_AUTO_ARCHIVE_POLL_INTERVAL_SECONDS": "2",
           "ADMIN_AUDIT_EXPORT_WORKER_POLL_INTERVAL_MS": "200",
           "ADMIN_ALERT_POLL_INTERVAL_SECONDS": "1",
           "ADMIN_STATISTICS_SNAPSHOT_INTERVAL_SECONDS": "2",
           "TEACHING_GRADE_EXPORT_WORKER_POLL_INTERVAL_MS": "200",
           "TRANSFER_TASK_RETRY_DELAY_MS": "1000", "TRANSFER_TASK_MAX_ATTEMPTS": "3",
           "TRANSFER_TASK_LEASE_DURATION_MS": "5000"}
    editor = release_only and args.release_editor_image
    if editor:
        web, = [c["resource_spec"] for c in frozen_sandbox["components"] if c["code"] == "code-server"]
        service, = web["services"]
        web_component, = web["components"]
        web_name = service["name"]
        require(web_name == "tool-code-server-web", "Unexpected editor Service")
        cfg.update(editor_https=unused_port(), editor_gateway=unused_port(), editor_forward=unused_port(),
                   editor_path=f"/api/v1/sandbox/sandboxes/{sandbox_id}/tools/code-server/",
                   editor_host=f"{web_name}.sbx-{sandbox_id}.svc.cluster.local", WS_ALLOWED_ORIGINS="https://www.chaimir.io")
    env = {**host_env, **{k: v for k, v in cfg.items() if not k.startswith("editor_")}, "REDISCLI_AUTH": cfg["REDIS_PASSWORD"]}
    if editor:
        env.update(HTTP_PROXY=f"http://127.0.0.1:{cfg['editor_gateway']}", NO_PROXY="localhost,127.0.0.1")
    opener = build_opener(ProxyHandler({}))
    base = f"http://127.0.0.1:{cfg['HTTP_PORT']}"

    def wait_for(label, check, timeout=30):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            value = check()
            if value:
                return value
            time.sleep(0.1)
        raise RuntimeError(f"Business acceptance timed out: {label}")

    def kubectl(*command, check=True, data=None):
        result = subprocess.run(["kubectl", "--kubeconfig", str(args.kubeconfig), "--context", args.kube_context, *command],
                                input=data, capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=90)
        if check and result.returncode:
            raise RuntimeError(f"Kubernetes acceptance command failed: {command[:2]}: {result.stderr[-900:]}")
        return result

    def http(method, path, body=None, *, token=None, internal=False, expected="0", timeout=10):
        headers = {"Content-Type": "application/json", "X-Trace-Id": secrets.token_hex(16)}
        if token:
            headers["Authorization"] = "Bearer " + token
        if internal:
            source, timestamp = prefix + "http", str(int(time.time()))
            fields = ("notify-acceptance", method, urlsplit(path).path, tenant, source, timestamp, headers["X-Trace-Id"])
            signature = hmac.new(cfg["APP_HMAC_KEY"].encode(), "\n".join(fields).encode(), hashlib.sha256).hexdigest()
            headers.update({"X-Chaimir-Service": fields[0], "X-Chaimir-Tenant-Id": tenant,
                            "X-Chaimir-Source-Ref": source, "X-Chaimir-Timestamp": timestamp,
                            "X-Chaimir-Signature": signature})
        request = Request(base + path, data=None if body is None else json.dumps(body).encode(),
                          headers=headers, method=method)
        try:
            response = opener.open(request, timeout=timeout)
        except HTTPError as error:
            response = error
        with response:
            envelope = json.load(response)
        require(envelope.get("code") in expected if isinstance(expected, tuple) else envelope.get("code") == expected,
                f"Business acceptance {method} {path}: expected {expected}, got {envelope.get('code')}; trace={envelope.get('trace_id')}")
        return envelope.get("data")

    def upload_csv(path, token, records, target=None):
        buffer = io.StringIO(newline="")
        csv.writer(buffer).writerows(records)
        boundary = "fixture-" + secrets.token_hex(12)
        parts = []
        if target:
            parts.append(f'--{boundary}\r\nContent-Disposition: form-data; name="type"\r\n\r\n{target}\r\n')
        parts.append(f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="fixture.csv"\r\n'
                     f'Content-Type: text/csv\r\n\r\n{buffer.getvalue()}\r\n--{boundary}--\r\n')
        request = Request(base + path, data="".join(parts).encode(), method="POST", headers={
            "Authorization": "Bearer " + token, "Content-Type": "multipart/form-data; boundary=" + boundary,
            "X-Trace-Id": secrets.token_hex(16)})
        try:
            response = opener.open(request, timeout=15)
        except HTTPError as error:
            response = error
        with response:
            envelope = json.load(response)
        require(envelope.get("code") == "0", f"CSV preview failed: {envelope.get('code')}; trace={envelope.get('trace_id')}")
        return envelope["data"]

    def request(case, receivers=None, notification_type=typ):
        return {"request_id": prefix + case, "tenant_id": tenant, "type": notification_type,
                "receivers": [str(value) for value in (receivers or [teacher])],
                "params": {"case": case, "message": "durable notification fixture", "course": case,
                           "assignment": case, "due": "2030-01-01", "contest": case},
                "link": "/teacher/inbox"}

    def send(body, expected="0"):
        return http("POST", "/api/v1/notify/internal/send", body, internal=True, expected=expected)

    def count(case):
        return int(sql(f"SELECT count(*) FROM notification WHERE tenant_id={tenant} AND source_ref='{prefix + case}'"))

    def fault(case, *, receiver=None, delay=False):
        sql("CREATE OR REPLACE FUNCTION fixture_notify_fault() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN "
            f"IF NEW.source_ref='{prefix + case}'" + (f" AND NEW.receiver_id={receiver}" if receiver else "") +
            (" THEN PERFORM pg_sleep(0.3);" if delay else " THEN RAISE EXCEPTION 'fixture notify transaction failure';") +
            " END IF; RETURN NEW; END $$; "
            "CREATE TRIGGER fixture_notify_fault BEFORE INSERT ON notification FOR EACH ROW EXECUTE FUNCTION fixture_notify_fault()")

    def clear_fault():
        sql("DROP TRIGGER fixture_notify_fault ON notification; DROP FUNCTION fixture_notify_fault()")

    with tempfile.TemporaryDirectory(prefix="chaimir-notify-") as temporary, ExitStack() as clean:
        tmp = Path(temporary)
        kubeconfig = isolated_kubeconfig(tmp)
        if args.kube_context:
            sandbox_namespace = sql(f"SELECT 'sbx-' || id::text FROM sandbox WHERE tenant_id={tenant} AND id={sandbox_id}")
            require(re.fullmatch(r"sbx-[0-9]+", sandbox_namespace) is not None,
                    "Kubernetes acceptance must target its own fixture namespace")
            identity = "chaimir-revoke-" + secrets.token_hex(6)
            kubectl("create", "namespace", identity)
            clean.callback(kubectl, "delete", "namespace", identity, "--ignore-not-found=true", "--wait=true", "--timeout=60s")
            kubectl("create", "serviceaccount", "backend", "-n", identity)
            role = {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole",
                    "metadata": {"name": identity}, "rules": [
                        {"apiGroups": [""], "resources": ["namespaces"], "resourceNames": [sandbox_namespace],
                         "verbs": ["get", "delete"]},
                        {"apiGroups": [""], "resources": ["namespaces"], "resourceNames": ["kube-system"],
                         "verbs": ["get"]}]}
            kubectl("create", "-f", "-", data=json.dumps(role))
            clean.callback(kubectl, "delete", "clusterrole", identity, "--ignore-not-found=true")
            binding = {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding",
                       "metadata": {"name": identity},
                       "roleRef": {"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": identity},
                       "subjects": [{"kind": "ServiceAccount", "name": "backend", "namespace": identity}]}
            kubectl("create", "-f", "-", data=json.dumps(binding))
            clean.callback(kubectl, "delete", "clusterrolebinding", identity, "--ignore-not-found=true")
            cluster = json.loads(kubectl("config", "view", "--minify", "--raw", "--flatten", "-o",
                                         "jsonpath={.clusters[0].cluster}").stdout)
            token = kubectl("create", "token", "backend", "-n", identity, "--duration=15m").stdout.strip()
            require(token, "Kubernetes acceptance service account token is missing")
            kubeconfig.write_text(json.dumps({"apiVersion": "v1", "kind": "Config", "current-context": "fixture",
                "clusters": [{"name": "fixture", "cluster": cluster}],
                "contexts": [{"name": "fixture", "context": {"cluster": "fixture", "user": "backend"}}],
                "users": [{"name": "backend", "user": {"token": token}}]}), encoding="utf-8")
            denied = subprocess.run(["kubectl", "--kubeconfig", str(kubeconfig), "auth", "can-i", "delete", "namespaces/default"],
                                    capture_output=True, text=True, encoding="utf-8", timeout=15)
            require(denied.returncode != 0 and denied.stdout.strip() == "no",
                    "Kubernetes acceptance backend can delete an unrelated namespace")
            print(f"{cfg['DEPLOY_MODE']}: restricted Kubernetes identity scoped to {sandbox_namespace}; default deletion denied", flush=True)
        env["KUBECONFIG_PATH"] = str(kubeconfig)

        def container(name, image, port, credential):
            identity = run(*docker, "image", "inspect", "--format", "{{.Id}}", image, env=host_env)
            host_port = unused_port()
            created = run(*docker, "create", "--pull=never", "--read-only", "--cap-drop=ALL",
                          "--security-opt=no-new-privileges", "--memory=192m", "--cpus=1",
                          "--tmpfs", "/tmp:rw,noexec,nosuid,size=16m", "--volume", "/data",
                          "--env", credential, "-p", f"127.0.0.1:{host_port}:{port}", image, env=env)
            clean.callback(run, *docker, "rm", "--force", "--volumes", created, env=host_env)

            def evidence():
                with (args.evidence_dir / f"notification-{cfg['DEPLOY_MODE']}-{name}.log").open("wb") as log:
                    captured = subprocess.run([*docker, "logs", created], env=host_env, stdout=log,
                                              stderr=subprocess.STDOUT, timeout=30)
                require(captured.returncode == 0, "Dependency log collection failed: " + name)
                (args.evidence_dir / f"notification-{cfg['DEPLOY_MODE']}-{name}-state.json").write_text(
                    run(*docker, "inspect", "--format", "{{json .State}}", created, env=host_env), encoding="utf-8")

            clean.callback(evidence)
            run(*docker, "start", created, env=host_env)
            binding = run(*docker, "port", created, f"{port}/tcp", env=host_env).removeprefix("127.0.0.1:")
            require(binding == str(host_port), "M10 dependency did not keep its loopback binding")
            print(f"{cfg['DEPLOY_MODE']}: M10 dependency {image} {identity}", flush=True)
            return created, int(binding)

        broker, nats_port = container("nats", args.nats_image, 4222, "NATS_TOKEN")
        cache, redis_port = container("redis", args.redis_image, 6379, "REDIS_PASSWORD")
        env.update(NATS_URL=f"nats://127.0.0.1:{nats_port}", REDIS_PORT=str(redis_port))

        def redis(*command):
            return run(*docker, "exec", "--env", "REDISCLI_AUTH", cache, "redis-cli", "--raw", *command, env=env)

        def rpc(subject, payload=None):
            return nats_request(nats_port, cfg["NATS_TOKEN"], subject, payload or {})

        def consumers(subject):
            listing = rpc(f"$JS.API.CONSUMER.LIST.{cfg['NATS_STREAM_NAME']}")
            return [row for row in listing.get("consumers", [])
                    if row["config"].get("filter_subject") == subject]

        def consumer():
            return next(iter(consumers("notify.send.requested")), None)

        def event(case, notification_type=typ):
            body = request(case, notification_type=notification_type)
            body.update(tenant_id=int(tenant), receivers=[teacher], trace_id=secrets.token_hex(16))
            return body

        def publish(body, subject="notify.send.requested"):
            ack = rpc(subject, body)
            require(ack.get("stream") == cfg["NATS_STREAM_NAME"] and ack.get("seq", 0) > 0,
                    "M10 fixture did not receive a persistent publish ACK")
            return ack["seq"]

        def acknowledged(sequence, subject="notify.send.requested"):
            rows = consumers(subject)
            return rows and all(row["ack_floor"]["stream_seq"] >= sequence for row in rows)

        log_path = tmp / "server.log"
        log = clean.enter_context(log_path.open("ab", buffering=0))
        evidence = args.evidence_dir / f"notification-{cfg['DEPLOY_MODE']}-server.log"
        clean.callback(lambda: evidence.write_bytes(log_path.read_bytes()))
        server_image = None
        server_container = None
        if args.server_image:
            server_image = run(*docker, "image", "inspect", "--format", "{{.Id}}", args.server_image, env=host_env)
            print(f"{cfg['DEPLOY_MODE']}: backend image {args.server_image} {server_image}", flush=True)

        def kill(process):
            if process.poll() is None:
                process.kill()
            process.wait(timeout=15)

        def start():
            nonlocal server_container
            def broker_ready():
                try:
                    return "error" not in rpc("$JS.API.INFO")
                except (ConnectionError, TimeoutError):
                    return False

            wait_for("NATS JetStream startup", broker_ready)
            container_id = None
            command, process_env = [args.server], env
            if server_image:
                server_config = {**cfg, "REDIS_PORT": str(redis_port), "NATS_URL": env["NATS_URL"],
                                 "KUBECONFIG_PATH": "/fixture/kubeconfig.json"}
                network = ["--network=host"]
                if os.name == "nt":
                    server_config.update(PG_HOST="host.docker.internal", REDIS_HOST="host.docker.internal", HTTP_ADDR="0.0.0.0")
                    scan_port = server_config["UPLOAD_VIRUS_SCAN_ADDRESS"].rsplit(":", 1)[1]
                    server_config["UPLOAD_VIRUS_SCAN_ADDRESS"] = "host.docker.internal:" + scan_port
                    for key in ("NATS_URL", "OBJECT_STORAGE_ENDPOINT"):
                        endpoint = urlsplit(server_config[key])
                        server_config[key] = endpoint._replace(netloc=f"host.docker.internal:{endpoint.port}").geturl()
                    network = ["-p", f"127.0.0.1:{cfg['HTTP_PORT']}:{cfg['HTTP_PORT']}"]
                process_env = {**host_env, **server_config}
                environment = [part for key in server_config for part in ("--env", key)]
                container_id = run(*docker, "create", "--pull=never", "--read-only", "--cap-drop=ALL",
                                   "--security-opt=no-new-privileges", "--memory=512m", "--cpus=1",
                                   "--tmpfs", "/tmp:rw,noexec,nosuid,size=16m",
                                   "--mount", f"type=bind,source={kubeconfig},target=/fixture/kubeconfig.json,readonly",
                                   *network, *environment, server_image, env=process_env)
                server_container = container_id
                clean.callback(run, *docker, "rm", "--force", container_id, env=host_env)
                command = [*docker, "start", "--attach", container_id]
            process = subprocess.Popen(command, env=process_env, cwd=tmp, stdout=log, stderr=log)

            def stop():
                if container_id and run(*docker, "inspect", "--format", "{{.State.Running}}", container_id, env=host_env) == "true":
                    run(*docker, "kill", container_id, env=host_env)
                kill(process)

            clean.callback(stop)

            def listening():
                if process.poll() is not None:
                    raise RuntimeError("M10 server exited during startup")
                try:
                    with opener.open(base + "/-/healthz", timeout=1) as response:
                        return response.status == 200
                except (URLError, TimeoutError, ConnectionError, RemoteDisconnected):
                    return False

            wait_for("server HTTP startup", listening)
            wait_for("real M10 durable registration", consumer)
            return stop

        def start_browser(contest_id, practical_seq):
            if not args.browser:
                return None
            command, browser_env = browser_runner(args, clean, tmp, cfg, host_env, run, require, unused_port, wait_for, docker)
            problem_seq = sql(f"SELECT seq FROM contest_problem WHERE tenant_id={tenant} AND contest_id={contest_id} "
                             f"AND item_id=(SELECT id FROM content_item WHERE tenant_id={tenant} AND code='quiz-bft-safety-liveness' AND version='1.0.0')")
            browser = subprocess.Popen([*command, "experiment-contest" if linked else "business", contest_id, problem_seq, practical_seq],
                                       env=browser_env, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=log, text=True, encoding="utf-8")
            clean.callback(kill, browser)
            ready = queue.Queue()

            def await_browser_ready():
                for line in browser.stdout:
                    if line.strip() == "WAITING_FOR_ENV_READ_RETRY":
                        ready.put("retry")
                        continue
                    if line.strip() == "WAITING_FOR_SAFETY_EVENT":
                        ready.put(True)
                        return
                    print(line, end="", flush=True)
                ready.put(False)

            threading.Thread(target=await_browser_ready, daemon=True).start()
            sql("REVOKE SELECT ON sandbox FROM chaimir_app")
            try:
                require(ready.get(timeout=50) == "retry", "browser did not report the environment read failure")
            finally:
                sql("GRANT SELECT ON sandbox TO chaimir_app")
            browser.stdin.write("RETRY_ENV_READ\n")
            browser.stdin.flush()
            require(ready.get(timeout=50) is True,
                    "browser did not log in and prepare an unsubmitted student answer")
            return browser

        def create_revocation_namespace():
            sandbox_namespace = "sbx-" + sandbox_id
            if args.kube_context:
                require(re.fullmatch(r"[a-z0-9](?:[-a-z0-9]*[a-z0-9])?", sandbox_namespace) is not None,
                        "acceptance sandbox namespace is not a valid Kubernetes name")
                existing = kubectl("get", "namespace", sandbox_namespace, "--ignore-not-found", "-o", "name")
                require(not existing.stdout.strip(), "acceptance sandbox namespace already exists outside this test")
                namespace_object = {"apiVersion": "v1", "kind": "Namespace", "metadata": {
                    "name": sandbox_namespace, "labels": {
                        "app": "chaimir", "module": "sandbox", "app.kubernetes.io/part-of": "chaimir",
                        "chaimir.io/managed-by": "chaimir-backend", "chaimir.io/sandbox": "true",
                        "chaimir.io/tenant-id": tenant, "chaimir.io/sandbox-id": sandbox_id,
                        "policy.sigstore.dev/include": "true", "pod-security.kubernetes.io/enforce": "restricted",
                        "chaimir.io/purpose": "m2-revocation-acceptance"}}}
                kubectl("create", "-f", "-", data=json.dumps(namespace_object))
                clean.callback(kubectl, "delete", "namespace", sandbox_namespace, "--ignore-not-found=true",
                               "--wait=true", "--timeout=120s", check=False)
            return sandbox_namespace

        def activate_revocation_probe():
            sandbox_namespace = create_revocation_namespace()
            if args.kube_context:
                pod = {
                    "apiVersion": "v1", "kind": "Pod",
                    "metadata": {"name": "m2-revocation-probe", "namespace": sandbox_namespace,
                                 "labels": {"app.kubernetes.io/name": "m2-revocation-probe"}},
                    "spec": {
                        "automountServiceAccountToken": False,
                        "restartPolicy": "Never",
                        "securityContext": {"runAsNonRoot": True, "runAsUser": 65532,
                                            "seccompProfile": {"type": "RuntimeDefault"}},
                        "containers": [{"name": "probe", "image": "registry.k8s.io/pause:3.10",
                                        "imagePullPolicy": "IfNotPresent",
                                        "securityContext": {"allowPrivilegeEscalation": False,
                                                            "readOnlyRootFilesystem": True,
                                                            "capabilities": {"drop": ["ALL"]}},
                                        "resources": {"requests": {"cpu": "10m", "memory": "16Mi"},
                                                      "limits": {"cpu": "100m", "memory": "64Mi"}}}],
                    },
                }
                kubectl("apply", "-f", "-", data=json.dumps(pod))
                def probe_ready():
                    result = kubectl("get", "pod", "m2-revocation-probe", "-n", sandbox_namespace,
                                     "-o", "json", check=False)
                    if result.returncode:
                        if "NotFound" in result.stderr:
                            return False
                        raise RuntimeError(f"Kubernetes probe Pod read failed: {result.stderr[-900:]}")
                    pod_state = json.loads(result.stdout)
                    statuses = pod_state.get("status", {}).get("containerStatuses", [])
                    return (pod_state.get("status", {}).get("phase") == "Running" and len(statuses) == 1
                            and statuses[0].get("ready") and statuses[0].get("imageID"))
                image_id = wait_for("restricted Kubernetes sandbox probe Pod", probe_ready, timeout=120)
                print(f"{sandbox_namespace} restricted probe Ready {image_id}", flush=True)
            restore_paused_sandbox()

        def restore_paused_sandbox():
            require(sql(f"UPDATE sandbox SET status=3,phase=4,last_active_at=now(),expire_at=now()+interval '1 hour' "
                        f"WHERE tenant_id={tenant} AND id={sandbox_id} AND status=5 RETURNING id").splitlines()[0] == sandbox_id,
                    "acceptance historical sandbox could not be restored as an isolated paused fixture")

        def login(number):
            return http("POST", "/api/v1/auth/login/no", {"tenant_code": "acceptance-chainlab", "no": number,
                        "password": cfg["BOOTSTRAP_ADMIN_PASSWORD"]})["access_token"]

        def verify_student_chain(namespace, kube, owner):
            from evm_runtime import deploy_named_pair, kube_pods, manifest, runtime_environment, start_chains, verify_receipt, verify_summary

            commands = frozen_runtime["adapter_spec"]["capability_commands"]
            target, = {commands[op]["exec_target"] for op in ("deploy", "tx", "query")}
            pod_name, container = target.split("/")
            runtime = manifest("runtime/" + frozen_runtime["code"])
            runtimes = {pod_name: runtime}
            refs = {pod_name: args.release_runtime_image}
            if args.browser:
                gas = manifest("tool/gas-profiler")
                spec, = [c["resource_spec"] for c in frozen_sandbox["components"] if c["code"] == gas["name"]]
                component, = spec["components"]
                gas_pod = f"tool-{gas['name']}-{component['name']}"
                refs[gas_pod] = args.release_gas_image
                refs["workspace"] = args.release_workspace_image
            if editor:
                refs[web_name] = args.release_editor_image
            create, pod, ready = kube_pods(namespace, kube, refs, workspace_claim="workspace" if editor else None)
            if editor:
                create("PersistentVolumeClaim", "workspace", spec={"accessModes": ["ReadWriteOnce"],
                       "resources": {"requests": {"storage": "128Mi"}}})
                port, = web_component["ports"]
                svc_port, = service["ports"]
                probe = web_component["readiness_probe"]
                pod(web_name, manifest("tool/code-server"), [], ["tmp", "workspace"], container=web_component["name"],
                    ports=[{"name": port["name"], "containerPort": port["container_port"]}],
                    readinessProbe={"httpGet": {"path": probe["path"], "port": probe["port"]},
                                    "periodSeconds": probe["period_seconds"], "failureThreshold": probe["failure_threshold"]})
                create("Service", web_name, spec={"selector": {"app": web_name}, "ports": [{"name": svc_port["name"],
                       "port": svc_port["port"], "targetPort": svc_port["target_port"], "protocol": svc_port["protocol"]}]})
            if args.browser:
                pod(gas_pod, gas, [], ["tmp", "workspace"], container=component["name"],
                    command=gas["tool"]["keepalive_command"])
                workspace = frozen_sandbox["workspace"]
                ops = workspace["workload"]["ops"]
                require(ops["exec_target"] == "workspace/student-shell" and ops["script_exec_target"] == "workspace/init-script",
                        "Unexpected workspace targets")
                pod("workspace", manifest("tool/workspace"), [], ["tmp", "workspace"], container="student-shell",
                    initializer="init-script", command=["sleep", "2147483647"])
            start_chains(pod, runtimes, runtime_environment(runtimes), container=container)
            images = ready()
            if args.browser:
                prepare = [part.replace("{{workspace}}", workspace["directory"]) for part in ops["prepare_workspace"]]
                kube("exec", "workspace", "-c", "init-script", "--", *prepare)
                entries = kube("exec", "workspace", "-c", "student-shell", "--", "ls", "-A", workspace["directory"]).stdout
                require(".chaimir-check." not in entries, "Workspace preparation left temporary probe files")
                print(f"{cfg['DEPLOY_MODE']}: frozen workspace preparation passed on the mounted volume", flush=True)
            metadata = {"name": "chain-exec", "namespace": namespace}
            role = {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role", "metadata": metadata,
                    "rules": [{"apiGroups": [""], "resources": ["pods/exec"], "resourceNames": [name for name in refs if not editor or name != web_name],
                               "verbs": ["create"]}]}
            kube("create", "-f", "-", obj=role)
            kube("create", "-f", "-", obj={"apiVersion": role["apiVersion"], "kind": "RoleBinding", "metadata": metadata,
                 "roleRef": {"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": metadata["name"]},
                 "subjects": binding["subjects"]})
            restore_paused_sandbox()
            shared, outsider = login("S20260002"), login("S20260003")
            endpoint = f"/api/v1/sandbox/sandboxes/{sandbox_id}/chain/"
            instance = frozen_runtime["instance_code"]
            query = endpoint + f"query?runtime_instance={instance}&target=blockNumber"
            http("GET", query, token=outsider, expected="22023")
            http("GET", query, token=owner, expected="22004")
            require(sql(f"UPDATE sandbox SET status=7 WHERE tenant_id={tenant} AND id={sandbox_id} AND status=3 "
                        "RETURNING id").splitlines()[0] == sandbox_id, "Paused fixture did not enter Ready")
            height = int(http("GET", query, token=owner)["block_number"])
            require(sql(f"SELECT status FROM sandbox WHERE tenant_id={tenant} AND id={sandbox_id}") == "2",
                    "First student action did not activate the Ready sandbox")
            addresses = deploy_named_pair(http, endpoint + "deploy", instance, runtime, owner, outsider)
            request = {"runtime_instance": instance, "payload": {"target_ref": "sample", "data": "0x1234"}}
            http("POST", endpoint + "tx", request, token=outsider, expected="22023")
            transaction = http("POST", endpoint + "tx", request, token=shared, timeout=90)
            receipt = transaction["receipt"]
            require(receipt["to"].lower() == addresses[0] and
                    int(receipt["blockNumber"], 16) == height + 3 == int(http("GET", query, token=shared)["block_number"]),
                    "Shared student did not reach the named contract on the experiment ledger")

            def check_receipt(result):
                ledger = kube("exec", pod_name, "-c", container, "--", "cast", "rpc", "--rpc-url", "http://127.0.0.1:8545",
                              "eth_getTransactionReceipt", result["transactionHash"])
                verify_receipt(result, json.loads(ledger.stdout))

            check_receipt(receipt)
            if args.browser:
                sandbox_path = f"/api/v1/sandbox/sandboxes/{sandbox_id}"
                files = sandbox_path + "/files"
                instance_detail = http("GET", f"/api/v1/experiment/instances/{instance_id}", token=owner)
                ref, = instance_detail["sandboxes"]
                require(set(ref) == {"component_id", "stage", "sandbox_id", "runtime_instances"}
                        and ref["sandbox_id"] == sandbox_id and ref["runtime_instances"] == [instance],
                        "Experiment reference drifted from its stable sandbox binding")
                def tool_status():
                    state = http("GET", sandbox_path, token=shared)
                    return {t["tool_code"]: t["status"] for t in state["tool_access"]}

                run_path = sandbox_path + "/command-tools/gas-profiler/run"
                argv, = gas["tool"]["command_policy"]["allowed_argv"]
                analysis = {"command": argv, "stdin_base64": base64.b64encode(json.dumps(transaction).encode()).decode()}
                require(tool_status()["gas-profiler"] == 4, "Missing Pod read access must close command execution")
                http("POST", run_path, analysis, token=shared, expected="23003")
                role["rules"].append({"apiGroups": [""], "resources": ["pods"], "resourceNames": [gas_pod], "verbs": ["get"]})
                kube("patch", "role", metadata["name"], "--type=merge", "-p", json.dumps({"rules": role["rules"]}))
                wait_for("Gas tool readiness after restoring scoped read access",
                         lambda: tool_status() == {"gas-profiler": 1, "code-server": 4})
                http("POST", run_path, analysis, token=outsider, expected="22023")
                http("POST", run_path, {"command": [*argv, "extra"]}, token=owner, expected="23006")
                result = http("POST", run_path, analysis, token=shared)
                require(result["exit_code"] == 0, "Shared student's Gas analysis failed")
                summary = json.loads(base64.b64decode(result["stdout_base64"], validate=True))
                verify_summary(receipt, summary)
                revision = http("GET", sandbox_path, token=shared)["workspace_revision"]
                written = http("PUT", files, {"relative_path": "contract.txt", "expected_revision": revision,
                               "expected_content_sha256": "",
                               "content_base64": base64.b64encode(addresses[0].encode()).decode()}, token=shared)
                require(written["content_sha256"] == hashlib.sha256(addresses[0].encode()).hexdigest(), "File write digest mismatch")
                http("PUT", files, {"relative_path": "contract.txt", "expected_revision": written["workspace_revision"],
                     "expected_content_sha256": "", "content_base64": ""}, token=shared, expected="11006")
                http("GET", files + "?path=contract.txt", token=outsider, expected="22023")
                experiment_id = sql(f"SELECT experiment_id FROM experiment_instance WHERE tenant_id={tenant} AND id={instance_id}")
                with ExitStack() as session:
                    work = tmp / "student-chain"
                    work.mkdir()
                    command, browser_env = browser_runner(args, session, work, cfg, host_env, run, require, unused_port,
                                                          wait_for, docker, stage="chain")
                    if editor:
                        tunnel = subprocess.Popen(["kubectl", "--kubeconfig", str(args.kubeconfig), "--context", args.kube_context,
                            "-n", namespace, "port-forward", "--address=127.0.0.1", "svc/" + web_name,
                            f"{cfg['editor_forward']}:{svc_port['port']}"], stdout=log, stderr=log)
                        session.callback(kill, tunnel)
                        marker = work / "editor-waiting"
                        browser_env["ACCEPTANCE_EDITOR"] = str(marker)
                    browser = subprocess.Popen([*command, "student-chain", experiment_id, instance_id, instance], env=browser_env)
                    session.callback(kill, browser)

                    def check_owner_write():
                        receipt = json.loads((command[-1] / "receipt.json").read_text(encoding="utf-8"))
                        saved = http("GET", files + "?path=contract.txt", token=shared)
                        require(base64.b64decode(saved["content_base64"], validate=True) == receipt["transactionHash"].encode()
                                and int(saved["workspace_revision"]) == int(written["workspace_revision"]) + 1,
                                "Shared student could not read the transaction written by the owner in the browser")
                        return receipt

                    if editor:
                        wait_for("student opened the unavailable editor", lambda: marker.exists()
                                 or browser.poll() is not None, timeout=110)
                        require(browser.poll() is None and tunnel.poll() is None, "Browser or editor tunnel exited early")
                        browser_receipt = check_owner_write()
                        role["rules"].extend([{"apiGroups": [""], "resources": ["pods", "services"],
                                               "resourceNames": [web_name], "verbs": ["get"]},
                                              {"apiGroups": ["discovery.k8s.io"], "resources": ["endpointslices"], "verbs": ["list"]}])
                        kube("patch", "role", metadata["name"], "--type=merge", "-p", json.dumps({"rules": role["rules"]}))
                        wait_for("editor Service ready", lambda: tool_status()["code-server"] == 1)
                    require(browser.wait(timeout=120) == 0, "Student workspace browser failed")
                    if editor:
                        saved = http("GET", files + "?path=contract.txt", token=shared)
                        expected = "editor-" + browser_receipt["transactionHash"]
                        require(base64.b64decode(saved["content_base64"], validate=True) == expected.encode()
                                and saved["content_sha256"] == hashlib.sha256(expected.encode()).hexdigest()
                                and int(saved["workspace_revision"]) == int(written["workspace_revision"]) + 1,
                                "Stale write changed the code-server edit or the workspace revision")
                        print(f"{cfg['DEPLOY_MODE']}: shared student verified code-server save through M2", flush=True)
                    else:
                        browser_receipt = check_owner_write()
                require(browser_receipt["to"].lower() == addresses[0] and int(browser_receipt["blockNumber"], 16) == height + 4,
                        "Browser did not reach the first named contract")
                check_receipt(browser_receipt)
                browser_summary = json.loads((command[-1] / "gas.json").read_text(encoding="utf-8"))
                verify_summary(browser_receipt, browser_summary)
                print(f"{cfg['DEPLOY_MODE']}: shared Gas {summary['total']}, browser Gas {browser_summary['total']}, scoped read recovered", flush=True)
            print(f"{cfg['DEPLOY_MODE']}: M2 student owner and shared member verified {target}, outsider denied", flush=True)
            return {"target": target, "images": images, "addresses": addresses, "receipt": receipt}

        def verify_experiment_release():
            nonlocal stop_server
            teacher_token = login("T20260002")
            catalog_path = "/api/v1/sandbox/catalog"
            catalog = http("GET", catalog_path, token=teacher_token)
            require(any(tool["code"] == "gas-profiler" for tool in catalog["tools"]),
                    "Teacher catalog lacks the independent Gas tool")
            code, version = frozen_runtime["code"], frozen_runtime["image_version"]
            course_id = sql(f"SELECT e.course_id FROM experiment e JOIN experiment_instance i "
                            f"ON e.id=i.experiment_id AND e.tenant_id=i.tenant_id WHERE i.tenant_id={tenant} AND i.id={instance_id}")
            selection = {"infra": [], "tools": [{"code": "gas-profiler", "selection": "explicit"}], "links": [],
                         "runtimes": [{"instance_code": "ledger", "runtime_code": code, "image_version": version}]}
            draft = {"name": "实验准入 " + secrets.token_hex(5), "course_id": course_id, "wizard_step": 2,
                     "collab_mode": 1, "components": {"envs": [{"id": "admission", "access_profile": "experiment", **selection}]}}
            experiments = "/api/v1/experiment/experiments"

            def listed(items):
                return any(r["code"] == code and any(i["version"] == version for i in r["images"])
                           for r in items["runtimes"] or [])

            def check_new_registration(token, runtime, image):
                # A disabled runtime keeps its new proof queued until the operator enables it.
                path = "/api/v1/sandbox/runtimes"
                fields = ("eco", "adapter_level", "adapter_spec", "capability_impl", "plugin_ref")
                spec = {key: runtime[key] for key in fields}
                registered = http("POST", path, {**spec, "code": "foundry-" + secrets.token_hex(5),
                                  "name": "实验待接入链", "status": 3}, token=token)
                path += f"/{registered['id']}/images"
                request = {"image_url": image["image_url"], "version": "teacher-release-v1"}
                created = http("POST", path, request, token=token)
                require(created["runtime_id"] == registered["id"] and created["id"] != image["id"] and
                        created["version"] == request["version"] and created["image_url"] == request["image_url"] and
                        created["execution_digest"] == registered["execution_digest"] and created["status"] == 1 and
                        created["selftest_status"] == 1 and http("GET", path, token=token) == [created],
                        "New registration did not acquire an independent pending image identity")
                entry = path + "/" + created["id"]
                proof = http("GET", entry + "/selftest", token=token)
                require(proof["runtime_id"] == registered["id"] and proof["image_id"] == created["id"] and
                        proof["execution_digest"] == registered["execution_digest"] and proof["selftest_status"] == 1 and
                        proof["detail"].get("result") == "queued", "Registration reused another runtime's proof")
                require(all(r["code"] != registered["code"] for r in http("GET", catalog_path, token=teacher_token)["runtimes"] or []),
                        "Unverified registration appeared in teacher catalog")
                http("POST", path, {**request, "version": "teacher-release-v2"}, token=token, expected="21025")
                disabled = http("DELETE", entry, token=token)
                require(disabled == {**created, "status": 2} and http("GET", path, token=token) == [disabled],
                        "Image delisting changed the registered identity or verification result")
                print("saas: platform registration, independent queued selftest, teacher exclusion and image delisting passed", flush=True)

            def check_platform_versions(expected):
                if cfg["DEPLOY_MODE"] != "saas":
                    return
                token = http("POST", "/api/v1/auth/login/platform", {
                    "username": cfg["BOOTSTRAP_PLATFORM_ADMIN_USERNAME"],
                    "password": cfg["BOOTSTRAP_PLATFORM_ADMIN_PASSWORD"],
                })["access_token"]
                path = "/api/v1/sandbox/runtimes"
                runtime, = [r for r in http("GET", path, token=token) if r["code"] == code]
                path += f"/{runtime['id']}/images"
                images = http("GET", path, token=token)
                image, = [i for i in images if i["version"] == version]
                require(image["image_url"] == revoked_image and image["runtime_id"] == runtime["id"] and
                        image["execution_digest"] == runtime["execution_digest"] and image["selftest_status"] == 2,
                        "Platform did not preserve the exact runtime selftest result")
                require(listed(http("GET", catalog_path, token=token)) == expected,
                        "Platform and teacher catalogs disagree on the admitted version")
                request = {"image_url": revoked_image, "version": version}
                if expected:
                    check_new_registration(token, runtime, image)
                    for invalid in (" " + version, version + " ", "x" * 65, "a\nb"):
                        http("POST", path, {**request, "version": invalid}, token=token, expected="22015")
                    http("POST", path, {**request, "digest": revoked_image.partition("@")[2]}, token=token, expected="22015")
                http("POST", path, request, token=token, expected="21025" if expected else "22015")
                require(http("GET", path, token=token) == images, "Rejected registrations changed the image list")
                print(f"saas: platform and teacher catalog agreement, preserved selftest, registration checks, listed={expected}", flush=True)

            check_platform_versions(True)
            require(listed(catalog), "Verified runtime version missing before revocation")
            require(http("POST", catalog_path + "/composition-preview", selection, token=teacher_token)["complete"],
                    "Admitted runtime and Gas tool failed preview")
            linked_draft = http("POST", experiments, draft, token=teacher_token)
            digest = linked_draft["components"]["envs"][0]["composition_digest"]
            snapshot = json.loads(sql(f"SELECT snapshot FROM sandbox_composition WHERE composition_digest='{digest}'"))
            frozen, = snapshot["runtimes"]
            tool_repos = {cfg["IMAGE_REGISTRY"] + "/tool/" + name for name in ("workspace", "gas-profiler")}
            tool_images = {p["image_url"] for p in proofs if p["image_url"].split("@")[0] in tool_repos}
            require(len(tool_images) == 2, "Expected one approved workspace image and one Gas image")
            require(all(frozen[key] == frozen_runtime[key] for key in ("runtime_id", "image_id", "code", "image_url", "image_version")) and
                    not frozen["adapter_spec"]["runtime_container"].get("image_url") and
                    not {"workspace_ops", "private_archive_ops"}.intersection(frozen["adapter_spec"]) and
                    {i["image_url"] for i in snapshot["image_closure"]} == tool_images | {revoked_image},
                    "Teacher selection differs from frozen runtime, workspace or Gas image")
            first, = selection["runtimes"]
            pair = {**selection, "runtimes": [first, {**first, "instance_code": "peer"}]}
            preview_path = catalog_path + "/composition-preview"
            require(http("POST", preview_path, pair, token=teacher_token)["complete"],
                    "Two named instances of the same image did not pass preview")
            pair_env = {**draft["components"]["envs"][0], **pair}
            pair_draft = {**draft, "name": draft["name"] + " 双实例", "components": {"envs": [pair_env]}}
            twins = http("POST", experiments, pair_draft, token=teacher_token)
            twin_digest = twins["components"]["envs"][0]["composition_digest"]
            twin_snapshot = json.loads(sql(f"SELECT snapshot FROM sandbox_composition WHERE composition_digest='{twin_digest}'"))
            sources = sorted((i["code"], i["version"], i["image_url"]) for i in snapshot["image_closure"]
                             if i["category"] == "runtime")
            expected_sources = sorted((alias + "/" + key.removeprefix("ledger/"), v, image)
                                      for key, v, image in sources for alias in ("ledger", "peer"))
            actual_sources = sorted((i["code"], i["version"], i["image_url"]) for i in twin_snapshot["image_closure"]
                                    if i["category"] == "runtime")
            require(twin_digest != digest and ("ledger/" + code, version, revoked_image) in sources and
                    all(key.startswith("ledger/") for key, _, _ in sources) and actual_sources == expected_sources,
                    f"Expected both named runtimes and their dependencies {expected_sources}, got {actual_sources}")
            targets = {r["instance_code"]: r["adapter_spec"]["capability_commands"]["query"]["exec_target"]
                       for r in twin_snapshot["runtimes"]}
            require(set(targets) == {"ledger", "peer"} and len(set(targets.values())) == 2,
                    "Named chain instances do not have separate query targets")
            invalid_env = {**pair_env, "runtimes": [first, first]}
            before = sql("SELECT count(*) FROM sandbox_composition")
            http("POST", experiments, {**pair_draft, "name": draft["name"] + " 别名冲突",
                 "components": {"envs": [invalid_env]}}, token=teacher_token, expected="72005")
            require(sql("SELECT count(*) FROM sandbox_composition") == before,
                    "Duplicate aliases created a composition snapshot")
            route = "/api/v1/experiment/instances"
            target = f"tenant_id={tenant} AND id={instance_id}"

            def running_fixture():
                sql(f"UPDATE experiment_instance SET status=2,finished_at=NULL,last_active_at=now() WHERE {target}")

            def status():
                return sql(f"SELECT status FROM experiment_instance WHERE {target}")

            def recycle_event(run_scope):
                seq = publish({"event_id": str(secrets.randbits(60)+1), "tenant_id": int(tenant),
                               "trace_id": secrets.token_hex(16), "sandbox_id": int(sandbox_id), "source_ref": source,
                               "scope_ref": run_scope, "reason": "idle", "recycled_at": datetime.now(timezone.utc).isoformat()},
                              "sandbox.recycled")
                wait_for("M7 recycled event ACK", lambda: acknowledged(seq, "sandbox.recycled"))

            student_token = login("S20260001")
            running_fixture()
            recycle_event(source + ":scope:1")
            require(status() == "2", "stale recycled event released the current experiment")
            require(http("GET", route + "/" + instance_id, token=student_token)["status"] == 7 and status() == "7",
                    "workbench did not reconcile missing sandbox.recycled")
            running_fixture()
            page = http("GET", route + "?status=2", token=teacher_token)
            require(not page["list"] and page["total"] == 0 and page["facets"]["status"].get("7") == 1
                    and status() == "7", "teacher filter or counts retained a released experiment")
            running_fixture()
            if args.kube_context:
                from evm_runtime import verify_live_runtimes
                require(code == "evm-foundry", "Release fixture must select the Foundry runtime")
                namespace = create_revocation_namespace()

                def kube(*command, obj=None, data=None, check=True):
                    return kubectl("-n", namespace, *command, data=json.dumps(obj) if obj else data, check=check)

                live = verify_live_runtimes(namespace, kube, twins["components"]["envs"][0]["runtimes"], args.release_runtime_image)
                live.update(namespace=namespace, catalog_image=revoked_image, draft_digest=twin_digest,
                            student_chain=verify_student_chain(namespace, kube, student_token))
                (args.evidence_dir / f"release-{cfg['DEPLOY_MODE']}.json").write_text(
                    json.dumps(live, indent=2), encoding="utf-8")
                print(f"{cfg['DEPLOY_MODE']}: before withdrawal Foundry deployment and transaction passed, "
                      f"Pods={list(live['images'])}, catalog={revoked_image}", flush=True)
                require(status() == "2", "Experiment was released before withdrawal")
            stop_server()
            cfg["PLATFORM_IMAGE_ATTESTATIONS_JSON"] = env["PLATFORM_IMAGE_ATTESTATIONS_JSON"] = after_revocation
            stop_server = start()
            teacher_token = login("T20260002")
            catalog = http("GET", catalog_path, token=teacher_token)
            require(any(tool["code"] == "gas-profiler" for tool in catalog["tools"]),
                    "Runtime revocation removed the independent Gas tool")
            historical = http("GET", experiments + "/" + linked_draft["id"], token=teacher_token)
            require(historical["components"]["envs"][0]["composition_digest"] == digest,
                    "Reading a historical draft after revocation changed its composition")
            twin_read = http("GET", experiments + "/" + twins["id"], token=teacher_token)["components"]["envs"][0]
            require(twin_read["composition_digest"] == twin_digest and
                    {(r["instance_code"], r["runtime_code"], r["image_version"]) for r in twin_read["runtimes"]} ==
                    {("ledger", code, version), ("peer", code, version)}, "Historical named runtimes changed on withdrawal")
            http("POST", preview_path, pair, token=teacher_token, expected="22017")
            print(f"{cfg['DEPLOY_MODE']}: same-image named chain pair {targets}, duplicate rejection and historical read passed {twin_digest}", flush=True)
            check_platform_versions(False)
            require(not listed(catalog), "Teacher catalog still offers a revoked image version")
            print(f"{cfg['DEPLOY_MODE']}: teacher preview, {code} + Gas freeze and historical read passed {digest}, "
                  "revoked version absent from catalog", flush=True)
            draft["name"] += " 新草稿"
            before = sql("SELECT count(*) FROM sandbox_composition")
            http("POST", catalog_path + "/composition-preview", selection, token=teacher_token, expected="22017")
            http("POST", experiments, draft, token=teacher_token, expected="72005")
            require(sql("SELECT count(*) FROM sandbox_composition") == before, "Rejected draft registered a snapshot")
            selection["runtimes"] = []
            draft["components"]["envs"][0]["runtimes"] = []
            preview = http("POST", catalog_path + "/composition-preview", selection, token=teacher_token)
            require(preview["complete"], "Gas tool preview still requires a revoked chain")
            created = http("POST", experiments, draft, token=teacher_token)
            restored = http("GET", experiments + "/" + created["id"], token=teacher_token)
            gas_env = restored["components"]["envs"][0]
            require(gas_env["composition_digest"] == created["components"]["envs"][0]["composition_digest"] and
                    not gas_env["runtimes"] and [tool["code"] for tool in gas_env["tools"]] == ["gas-profiler"],
                    "Teacher draft did not restore the frozen Gas-only environment")
            images = json.loads(sql("SELECT json_agg(DISTINCT item->>'image_url') FROM sandbox_composition c "
                                    "CROSS JOIN LATERAL jsonb_array_elements(c.snapshot->'image_closure') AS item "
                                    f"WHERE c.composition_digest='{gas_env['composition_digest']}'"))
            require(set(images) == tool_images,
                    "Unexpected workspace and Gas image closure")
            print(f"{cfg['DEPLOY_MODE']}: M2 rejected revoked preview, M7 rejected draft without snapshot, "
                  f"Gas-only preview, freeze and teacher read passed {gas_env['composition_digest']}", flush=True)
            if args.kube_context:
                wait_for("M2 removing the experiment namespace", lambda: not kubectl(
                    "get", "namespace", "sbx-" + sandbox_id, "--ignore-not-found", "-o", "name").stdout.strip(), timeout=90)
                wait_for("M2 real recycle and image revocation ACKs", lambda: sql(
                    f"SELECT count(DISTINCT event_type) FROM sandbox_lifecycle_outbox WHERE tenant_id={tenant} "
                    f"AND sandbox_id={sandbox_id} AND status=3 AND event_type IN (1,2)") == "2")
                subject = "sandbox.image_revoked"
                stream = cfg["NATS_STREAM_NAME"]
                message = rpc(f"$JS.API.STREAM.MSG.GET.{stream}", {"last_by_subj": subject})["message"]
                revoked = json.loads(base64.b64decode(message["data"]))
                require(revoked["source_ref"] == source and revoked["scope_ref"] == scope and
                        str(revoked["sandbox_id"]) == sandbox_id, "Unexpected image revocation source")
                wait_for("M8 acknowledgement of experiment revocation", lambda: acknowledged(message["seq"], subject))
                dead = rpc(f"$JS.API.STREAM.MSG.GET.{stream}_DEAD",
                           {"last_by_subj": cfg["NATS_DEAD_LETTER_PREFIX"] + "." + subject})
                require(dead.get("error", {}).get("err_code") == 10037,
                        "Experiment image revocation reached dead letters or could not be verified")
                print(f"{cfg['DEPLOY_MODE']}: experiment revocation seq={message['seq']} acknowledged without dead letter", flush=True)
            else:
                recycle_event(scope)
            wait_for("M7 release without a workbench read", lambda: status() == "7")
            require(sql(f"SELECT status FROM sandbox WHERE tenant_id={tenant} AND id={sandbox_id}") == "5",
                    "M7 released a live sandbox")
            recycle_event(scope)
            require(status() == "7", "duplicate recycle changed the release")
            print(f"{cfg['DEPLOY_MODE']}: M7 stale event ignored, student and teacher recovery, filtered totals, "
                  f"event release and duplicate ACK passed, Kubernetes={bool(args.kube_context)}", flush=True)

            if args.browser:
                command, browser_env = browser_runner(args, clean, tmp, cfg, host_env, run, require, unused_port, wait_for, docker)
                subprocess.run([*command, "experiment-release", twins["id"], code, version],
                               env=browser_env, check=True, timeout=150)
                reopened = http("GET", experiments + "/" + twins["id"], token=login("T20260002"))
                updated, = reopened["components"]["envs"]
                require(updated["id"] == gas_env["id"] and not updated["runtimes"] and
                        updated["composition_digest"] == gas_env["composition_digest"],
                        "Browser repair did not freeze the same workspace and Gas composition as the teacher API")
                require(json.loads(sql(f"SELECT snapshot FROM sandbox_composition WHERE composition_digest='{twin_digest}'")) == twin_snapshot,
                        "Repairing the draft changed its original frozen snapshot")
                print(f"{cfg['DEPLOY_MODE']}: teacher repaired revoked draft, original snapshot preserved, "
                      f"Gas-only digest {updated['composition_digest']}", flush=True)

        inbox_path = "/api/v1/notify/inbox"

        def enable_experiment_modules(admin_token, school):
            modules = list(dict.fromkeys([*school["enabled_modules"], "grade", "sim"]))
            return http("PATCH", "/api/v1/tenant/config",
                 {"display_name": school["display_name"], "enabled_modules": modules,
                  "auth_mode": school["auth_mode"], "enable_activation_code": school["enable_activation_code"]},
                 token=admin_token)

        def verify_experiment_contest(teacher_token, student_token):
            redis("DEL", f"tenant:{tenant}:notify:send:experiment.completed")
            practical_seq = verify_contest_env_recovery(http, sql, require, tenant, contest_id, student_token)
            browser = start_browser(contest_id, practical_seq)
            sql("CREATE FUNCTION fixture_safety_ack_failure() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN "
                f"IF NEW.published_at IS NOT NULL AND EXISTS (SELECT 1 FROM sandbox_lifecycle_outbox "
                f"WHERE id::text=NEW.event_id AND sandbox_id={sandbox_id} AND event_type=1) THEN "
                "RAISE EXCEPTION 'fixture safety ACK commit failure'; END IF; RETURN NEW; END $$; "
                "CREATE TRIGGER fixture_safety_ack_failure BEFORE UPDATE ON contest_safety_notification "
                "FOR EACH ROW EXECUTE FUNCTION fixture_safety_ack_failure()")
            sandbox_namespace, sandbox_source, sandbox_scope = sql(
                f"SELECT 'sbx-' || id::text,source_ref,scope_ref FROM sandbox WHERE tenant_id={tenant} AND id={sandbox_id}").split("|")
            require((sandbox_source, sandbox_scope) == (source, scope),
                    "acceptance contest sandbox and submitted contest scope do not match")
            activate_revocation_probe()

            def revoked_event():
                row = sql(f"SELECT o.id::text || '|' || o.tenant_id::text || '|' || o.trace_id || '|' || o.sandbox_id::text "
                          "|| '|' || s.source_ref || '|' || s.scope_ref || '|' || o.reason || '|' || "
                          "to_char(o.occurred_at AT TIME ZONE 'UTC','YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') "
                          "|| '|' || o.status::text FROM sandbox_lifecycle_outbox o "
                          "JOIN sandbox s ON (s.tenant_id,s.id)=(o.tenant_id,o.sandbox_id) "
                          f"WHERE o.tenant_id={tenant} AND o.sandbox_id={sandbox_id} AND o.event_type=1 "
                          "ORDER BY o.id DESC LIMIT 1")
                if not row:
                    return False
                event_id, event_tenant, trace_id, event_sandbox, event_source, event_scope, reason, revoked_at, outbox_status = row.split("|")
                if int(outbox_status) != 3:
                    return False
                return {"event_id": event_id, "tenant_id": int(event_tenant), "trace_id": trace_id,
                        "sandbox_id": int(event_sandbox), "source_ref": event_source, "scope_ref": event_scope,
                        "reason": reason, "revoked_at": revoked_at, "outbox_status": int(outbox_status)}

            security = wait_for("M2 actual image-revocation scan and broker-confirmed event", revoked_event)
            require(security["outbox_status"] == 3 and security["source_ref"] == source and
                    security["scope_ref"] == scope and security["reason"] == "image_security_revoked",
                    "M2 lifecycle outbox lost its committed contest identity or broker acknowledgement")
            safety_rows = f"tenant_id={tenant} AND event_id='{security['event_id']}'"
            safety_inbox = (f"tenant_id={tenant} AND source_ref IN (SELECT payload->>'request_id' "
                            f"FROM contest_safety_notification WHERE {safety_rows})")
            if args.kube_context:
                wait_for("M2 deleting the actual Kubernetes sandbox namespace", lambda: not kubectl(
                    "get", "namespace", sandbox_namespace, "--ignore-not-found", "-o", "name").stdout.strip(), timeout=60)
                wait_for("M2 terminal state after Kubernetes cleanup", lambda: sql(
                    f"SELECT status::text || '|' || image_security_revoked::text FROM sandbox "
                    f"WHERE tenant_id={tenant} AND id={sandbox_id}") == "5|true")
                wait_for("M2 recycled outbox after Kubernetes cleanup", lambda: sql(
                    f"SELECT count(*) FROM sandbox_lifecycle_outbox WHERE tenant_id={tenant} "
                    f"AND sandbox_id={sandbox_id} AND event_type=2") == "1")
                print(f"{cfg['DEPLOY_MODE']}: M2 deleted Kubernetes namespace {sandbox_namespace} and its ready probe Pod after broker-acked image_revoked", flush=True)
            else:
                require(sql(f"SELECT status::text || '|' || image_security_revoked::text FROM sandbox "
                            f"WHERE tenant_id={tenant} AND id={sandbox_id}") == "4|true" and
                        sql(f"SELECT count(*) FROM sandbox_lifecycle_outbox WHERE tenant_id={tenant} "
                            f"AND sandbox_id={sandbox_id} AND event_type=2") == "0",
                        "failed Kubernetes cleanup must preserve the revoked recycling state without emitting a terminal event")
            wait_for("M8 consuming M2 image-revocation event", lambda: sql(
                f"SELECT count(*) FROM contest_safety_incident WHERE {safety_rows}") == "1")
            wait_for("M8 safety requests reaching the real M10 handler", lambda: sql(
                f"SELECT count(*) FROM notification WHERE {safety_inbox}") == "2")
            require(sql(f"SELECT count(*) FROM contest_safety_notification WHERE {safety_rows} AND published_at IS NULL") == "2",
                    "M8 acceptance did not exercise the post-ACK transaction failure")
            sql("DROP TRIGGER fixture_safety_ack_failure ON contest_safety_notification; DROP FUNCTION fixture_safety_ack_failure()")
            wait_for("M8 same frozen request recovery", lambda: sql(
                f"SELECT count(*) FROM contest_safety_notification WHERE {safety_rows} AND published_at IS NOT NULL") == "2")
            sequence = publish({key: value for key, value in security.items() if key != "outbox_status"},
                               "sandbox.image_revoked")
            wait_for("duplicate M8 security event ACK", lambda: acknowledged(sequence, "sandbox.image_revoked"))
            require(sql(f"SELECT count(*) FROM contest_safety_incident WHERE {safety_rows}") == "1" and
                    sql(f"SELECT count(*) FROM contest_safety_notification WHERE {safety_rows}") == "2" and
                    sql(f"SELECT count(*) FROM notification WHERE {safety_inbox}") == "2",
                    "M8 retry duplicated its incident, frozen requests or M10 inbox rows")
            print(f"{cfg['DEPLOY_MODE']}: M2 image revocation {security['event_id']} broker-acked before cleanup; "
                  "M8 consumed the same event, M10 notifications recovered, and duplicate delivery stayed idempotent",
                  flush=True)
            if browser:
                output, _ = browser.communicate(timeout=120)
                if browser.returncode:
                    activity = sql("SELECT pid, state, wait_event_type, wait_event, "
                                   "round(extract(epoch FROM clock_timestamp()-xact_start)), "
                                   "substring(query from '^-- name: ([A-Za-z0-9_]+)') "
                                   "FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid() ORDER BY pid")
                    (args.evidence_dir / f"browser-{cfg['DEPLOY_MODE']}" / "database-activity.txt").write_text(activity, encoding="utf-8")
                    if server_container:
                        run(*docker, "kill", "--signal=QUIT", server_container, env=host_env)
                        run(*docker, "wait", server_container, env=host_env, timeout=15)
                require(browser.returncode == 0, "real business browser acceptance failed")
                print(output.strip(), flush=True)
                # Real browser logins rotate the same accounts' earlier HTTP sessions.
                teacher_token, student_token = login("T20260002"), login("S20260001")
                m7 = json.loads((args.evidence_dir / f"browser-{cfg['DEPLOY_MODE']}" / "m7-experiment.json").read_text(encoding="utf-8"))
                experiment_id = int(m7["experiment_id"])
                instance_id = int(m7["instance_id"])
                sim_session_id = int(m7["sim_session_id"])
                report_instance_id = int(m7["report_instance_id"])
                report_student_id = int(m7["report_student_id"])
                require(all(m7["flow"].values()), "browser M7 workflow did not record every completed UI action")
                course_id = int(sql(f"SELECT id FROM course WHERE tenant_id={tenant} AND name='区块链系统设计与安全实践'"))
                require(sql(f"SELECT status::text || '|' || require_report::text || '|' || course_id::text "
                            f"FROM experiment WHERE tenant_id={tenant} AND id={experiment_id}") == f"2|true|{course_id}",
                        "teacher UI did not publish a report-required course experiment")
                require(sql(f"SELECT name FROM course WHERE tenant_id={tenant} AND id={course_id}") ==
                        "区块链系统设计与安全实践", "browser-created experiment course binding changed")
                instance_row = sql(f"SELECT owner_account_id::text || '|' || status::text || '|' || 'experiment:' || extract(year FROM started_at AT TIME ZONE 'UTC')::int || ':instance:' || id || '|' || 'experiment:' || extract(year FROM started_at AT TIME ZONE 'UTC')::int || ':instance:' || id || ':scope:' || generation_id "
                                   f"|| '|' || sim_session_refs::text FROM experiment_instance "
                                   f"WHERE tenant_id={tenant} AND id={instance_id} AND experiment_id={experiment_id}")
                owner_id, instance_status, instance_source, instance_scope, refs_raw = instance_row.split("|", 4)
                require(int(owner_id) == student and instance_status == "5",
                        "student UI finish did not recycle its actual experiment instance")
                instance_refs = json.loads(refs_raw)
                require(any(str(ref["session_id"]) == str(sim_session_id) and
                            ref["package_code"] == "builtin__runtime-gas-metering" and
                            ref["version"] == "1.0.0" for ref in instance_refs),
                        "M7 instance did not retain the UI-created M4 session reference")
                session_row = sql(f"SELECT s.owner_account_id::text || '|' || CASE p.author_type WHEN 1 THEN '1' ELSE '2' END || '|' || s.status::text "
                                  f"|| '|' || s.source_ref || '|' || s.scope_ref || '|' || p.code || '|' || p.version "
                                  f"FROM sim_session s JOIN sim_package p ON p.id=s.package_id "
                                  f"WHERE s.tenant_id={tenant} AND s.id={sim_session_id}")
                session_owner, compute, session_status, session_source, session_scope, package_code, package_version = session_row.split("|")
                require((int(session_owner), compute, session_status, session_source, session_scope, package_code, package_version) ==
                        (student, "1", "2", instance_source, instance_scope,
                         "builtin__runtime-gas-metering", "1.0.0"),
                        "M7 recycle did not archive the correctly scoped browser M4 session")
                replay_path = f"/api/v1/sim/sessions/{sim_session_id}/replay"
                replay = http("GET", replay_path, token=student_token)
                actions = json.loads(sql("SELECT jsonb_agg(jsonb_build_object('seq',seq,'at_tick',at_tick,"
                                         "'event_type',event_type,'payload',payload) ORDER BY seq) FROM sim_action_log "
                                         f"WHERE tenant_id={tenant} AND session_id={sim_session_id}"))
                require(replay["read_only"] and replay["package_code"] == package_code and replay["version"] == package_version
                        and replay["actions"] == actions and any(row["event_type"] == "attack" for row in actions),
                        "the session owner must receive the archived browser actions in their original order")
                http("GET", replay_path, token=teacher_token, expected="11002")
                print(f"{cfg['DEPLOY_MODE']}: archived M4 replay matched persisted actions; nonmember read was denied", flush=True)
                report_row = sql(f"SELECT student_id::text || '|' || CASE WHEN manual_score IS NULL THEN '1' ELSE '2' END || '|' || manual_score::text "
                                 f"|| '|' || comment || '|' || content_ref FROM experiment_report "
                                 f"WHERE tenant_id={tenant} AND instance_id={report_instance_id} AND student_id={report_student_id}")
                report_student, report_status, report_score, report_comment, content_ref = report_row.split("|", 4)
                require(int(report_student) == student and report_status == "2" and float(report_score) == 91.5 and
                        report_comment == m7["teacher_comment"],
                        "real teacher UI did not grade the student's uploaded report")
                report_prefix = (f"s3://{cfg['OBJECT_STORAGE_BUCKET_REPORT']}/{tenant}/experiment/report/"
                                 f"{instance_id}/{student}/")
                require(content_ref.startswith(report_prefix),
                        "uploaded report object is outside its tenant/instance/student ownership path")

                def m7_score_delivered():
                    outbox_row = sql(f"SELECT id::text || '|' || status::text || '|' || payload::text "
                                     f"FROM experiment_event_outbox WHERE tenant_id={tenant} AND experiment_id={experiment_id} "
                                     f"AND aggregate_id={instance_id} AND subject=1 "
                                     "ORDER BY event_revision DESC LIMIT 1")
                    if not outbox_row:
                        return False
                    event_id, status, payload_raw = outbox_row.split("|", 2)
                    if status != "3":
                        return False
                    payload = json.loads(payload_raw)
                    if (float(payload["score"]) != 91.5 or float(payload["max_score"]) != 100 or
                            payload["pending"] or student not in payload["student_ids"]):
                        return False
                    projected = sql(f"SELECT count(*) FROM course_experiment_score WHERE tenant_id={tenant} "
                                    f"AND experiment_id={experiment_id} AND instance_id={instance_id} AND student_id={student} "
                                    f"AND score=91.5 AND max_score=100 AND score_revision={int(payload['score_revision'])} AND NOT pending")
                    notified = sql(f"SELECT count(*) FROM notification WHERE tenant_id={tenant} "
                                   f"AND source_ref='experiment:2026:score:{event_id}'")
                    return projected == "1" and notified == "1"

                wait_for("browser-created M7 score outbox to M6 and M10", m7_score_delivered)
                student_notices = http("GET", "/api/v1/notify/inbox?type=experiment.completed&page=1&size=100",
                                       token=student_token)["list"]
                require(any(row["link"] == f"/student/experiments/{experiment_id}" for row in student_notices),
                        "M7 UI grading event did not reach the actual student's M10 inbox")
                print(f"{cfg['DEPLOY_MODE']}: real M7/M4 browser workflow, report object ownership, recycled instance, M6 score projection and M10 student inbox passed", flush=True)
            contest_path = f"/api/v1/contest/contests/{contest_id}"
            require(http("GET", contest_path, token=teacher_token)["safety_paused"], "teacher did not observe the safety pause")
            require(http("GET", f"/api/v1/contest/student/contests/{contest_id}", token=student_token)["safety_paused"],
                    "student did not observe the safety pause")
            counts = (f"SELECT (SELECT count(*) FROM solve_submission WHERE tenant_id={tenant}),"
                      f"(SELECT count(*) FROM judge_task WHERE tenant_id={tenant} AND source_scope=3),"
                      f"(SELECT count(*) FROM sandbox WHERE tenant_id={tenant} AND access_profile=2)")
            before = sql(counts)
            practical_id, content = sql(
                f"SELECT problem_seq,content_ref FROM solve_submission WHERE tenant_id={tenant} AND contest_id={contest_id}").split("|", 1)
            theory_seq = sql(f"SELECT seq FROM contest_problem WHERE tenant_id={tenant} AND contest_id={contest_id} "
                             f"AND item_id=(SELECT id FROM content_item WHERE tenant_id={tenant} AND code='quiz-bft-safety-liveness' AND version='1.0.0')")
            for problem_seq, body in ((practical_id, {"content_ref": json.loads(content), "sandbox_ref": sandbox_id}),
                                     (theory_seq, {"content_ref": {"student_answer": "在部分节点作恶时仍保持一致性"}})):
                http("POST", contest_path + f"/problems/{problem_seq}/submit", body,
                     token=student_token, expected="81003")
            http("POST", contest_path + f"/problems/{practical_id}/env",
                 {"request_ref": "contest:2026:env:paused-acceptance"}, token=student_token, expected="81003")
            require(sql(counts) == before, "paused HTTP requests created a submission, judge task or sandbox")
            require(http("POST", contest_path + "/safety-notifications/retry", token=teacher_token)["retried_count"] == 0,
                    "teacher retry requeued already acknowledged safety requests")
            http("POST", contest_path + "/safety-notifications/retry", token=student_token, expected="11002")
            for token, role in ((teacher_token, "teacher"), (student_token, "student")):
                notices = http("GET", inbox_path + "?type=contest.safety_paused", token=token)["list"]
                require(len(notices) == 1 and notices[0]["link"] == f"/{role}/contests/{contest_id}",
                        "M8 safety notice crossed its frozen recipient or role boundary")
            require(sql(f"SELECT count(*) FROM audit_log WHERE tenant_id={tenant} AND target_id={contest_id} "
                        "AND action IN ('contest.safety.pause','contest.safety.notifications.retry')") == "2",
                    "M8 safety pause or teacher retry audit was missing or duplicated")
            print(f"{cfg['DEPLOY_MODE']}: M8 real safety transaction/outbox, ACK commit failure recovery, duplicate event, paused submission/environment rejection and teacher/student HTTP inbox passed", flush=True)
            theory = runpy.run_path(str(Path(__file__).with_name("contest-theory.py")))
            theory["verify"](cfg, http, sql, require, wait_for, teacher_token, student_token)

            experiment_id, instance_id, course_id = sql(
                "SELECT e.id::text || '|' || i.id::text || '|' || e.course_id::text FROM experiment e "
                "JOIN experiment_instance i ON i.tenant_id=e.tenant_id AND i.experiment_id=e.id "
                f"WHERE e.tenant_id={tenant} AND i.owner_account_id={student} "
                "ORDER BY e.created_at DESC, i.id DESC LIMIT 1").split("|")
            teaching_stats = http("GET", "/api/v1/teaching/internal/stats", internal=True)
            require(int(teaching_stats["tenant_id"]) == int(tenant) and teaching_stats["course_count"] > 0,
                    "signed M6 statistics lost the service tenant or its course data")
            experiment_stats = http(
                "GET", f"/api/v1/experiment/internal/stats?course_id={course_id}&tenant_id=9223372036854775807",
                internal=True)
            require(int(experiment_stats["tenant_id"]) == int(tenant) and
                    int(experiment_stats["course_id"]) == int(course_id) and experiment_stats["experiment_count"] > 0,
                    "M7 statistics trusted the query tenant instead of the signed tenant")
            contest_stats = http("GET", "/api/v1/contest/internal/stats", internal=True)
            require(int(contest_stats["tenant_id"]) == int(tenant) and contest_stats["contest_count"] > 0,
                    "signed M8 statistics lost the service tenant or its contest data")
            grades = http("GET", f"/api/v1/teaching/internal/courses/{course_id}/grades", internal=True)
            require(isinstance(grades, list) and all(
                int(row["tenant_id"]) == int(tenant) and int(row["course_id"]) == int(course_id) for row in grades),
                "M6 internal grades escaped the signed tenant or requested course")
            score = http("GET", f"/api/v1/experiment/internal/instances/{instance_id}/score", internal=True)
            require(int(score["tenant_id"]) == int(tenant) and int(score["experiment_id"]) == int(experiment_id) and
                    int(score["instance_id"]) == int(instance_id) and int(score["student_id"]) == int(student),
                    "M7 internal score did not preserve the signed tenant and instance identity")
            achievements = http(
                "GET", f"/api/v1/contest/internal/students/{student}/contest-achievements", internal=True)
            require(isinstance(achievements, list) and all(
                int(row["tenant_id"]) == int(tenant) and int(row["student_id"]) == int(student) for row in achievements),
                "M8 internal achievements escaped the signed tenant or requested student")
            print(f"{cfg['DEPLOY_MODE']}: signed M6/M7/M8 internal stats, grade, score and achievement routes passed", flush=True)

        try:
            stop_server = start()
            if linked:
                admin_token = login("T20260001")
                enable_experiment_modules(admin_token, http("GET", "/api/v1/tenant/config", token=admin_token))
                verify_experiment_contest(login("T20260002"), login("S20260001"))
                return
            if release_only:
                verify_experiment_release()
                return
            if grade_only:
                sql(f"UPDATE tenant SET enabled_modules="
                    f"ARRAY['teaching','experiment','contest','grade'] WHERE id={tenant}")
                tokens = [http("POST", "/api/v1/auth/login/no", {
                    "tenant_code": "acceptance-chainlab", "no": number,
                    "password": cfg["BOOTSTRAP_ADMIN_PASSWORD"],
                })["access_token"] for number in ("T20260001", "S20260001")]
                session_rows = http("GET", "/api/v1/me/sessions", token=tokens[0])
                session_id = sql(f"SELECT id FROM auth_session WHERE tenant_id={tenant} AND account_id="
                                 f"(SELECT id FROM account WHERE tenant_id={tenant} AND no='T20260001') "
                                 "AND status=1 ORDER BY created_at DESC LIMIT 1")
                stored_ip = sql(f"SELECT ip::text FROM auth_session WHERE id={session_id}")
                audit_ip = sql(f"SELECT ip::text FROM audit_log WHERE action='auth.login' AND actor_id="
                               f"(SELECT id FROM account WHERE tenant_id={tenant} AND no='T20260001') "
                               "ORDER BY created_at DESC LIMIT 1")
                require(stored_ip and isinstance(session_rows, list) and any(
                    str(row["id"]) == session_id and row.get("ip") and
                    ipaddress.ip_interface(stored_ip).ip == ipaddress.ip_address(row["ip"]) and row["current"]
                    for row in session_rows),
                    f"session INET value must round trip through login and the current-session API: "
                    f"stored={session_id}:{stored_ip}, response={session_rows!r}")
                require(audit_ip and ipaddress.ip_interface(audit_ip).ip == ipaddress.ip_interface(stored_ip).ip,
                        f"audit INET value must preserve the login client host: session={stored_ip}, audit={audit_ip}")
                platform_token = None
                if cfg["DEPLOY_MODE"] == "saas":
                    platform_token = http("POST", "/api/v1/auth/login/platform", {
                        "username": cfg["BOOTSTRAP_PLATFORM_ADMIN_USERNAME"],
                        "password": cfg["BOOTSTRAP_PLATFORM_ADMIN_PASSWORD"],
                    })["access_token"]
                    platform_sessions = http("GET", "/api/v1/me/sessions", token=platform_token)
                    platform_session = sql("SELECT id FROM platform_auth_session WHERE status=1 "
                                            "ORDER BY created_at DESC LIMIT 1")
                    platform_ip = sql(f"SELECT ip::text FROM platform_auth_session WHERE id={platform_session}")
                    platform_audit_ip = sql(f"SELECT ip::text FROM audit_log WHERE action='auth.login' AND actor_id="
                                            f"(SELECT id FROM platform_admin ORDER BY id LIMIT 1) "
                                            "AND tenant_id IS NULL ORDER BY created_at DESC LIMIT 1")
                    require(platform_ip and isinstance(platform_sessions, list) and any(
                        str(row["id"]) == platform_session and row.get("ip") and
                        ipaddress.ip_interface(platform_ip).ip == ipaddress.ip_address(row["ip"]) and row["current"]
                        for row in platform_sessions),
                        f"platform session INET value must round trip through login and the current-session API: "
                        f"stored={platform_session}:{platform_ip}, response={platform_sessions!r}")
                    require(platform_audit_ip and ipaddress.ip_interface(platform_audit_ip).ip ==
                            ipaddress.ip_interface(platform_ip).ip,
                            f"platform audit INET value must preserve the login client host: "
                            f"session={platform_ip}, audit={platform_audit_ip}")
                verify_alert_rule_scope_projection(http, sql, require, wait_for, tenant, tokens[0], platform_token)
                verify_statistics_projection(http, sql, require, wait_for, tenant, tokens[0], platform_token)
                read_owner = int(sql(f"SELECT id FROM account WHERE tenant_id={tenant} AND no='T20260001'"))
                read_case = "boolean_read_state"
                read_source = prefix + read_case
                send(request(read_case, [read_owner], notification_type="contest.started"))
                wait_for("M10 boolean read-state notification", lambda: count(read_case) == 1)
                notification_id = sql(f"SELECT id FROM notification WHERE tenant_id={tenant} "
                                      f"AND receiver_id={read_owner} AND source_ref='{read_source}'")
                unread_list = http("GET", "/api/v1/notify/inbox?type=contest.started&is_read=false&page=1&size=100",
                                   token=tokens[0])
                unread_notice = next((row for row in unread_list["list"] if row["id"] == notification_id), None)
                require(unread_notice is not None and unread_notice["is_read"] is False and "read_at" not in unread_notice,
                        "M10 inbox must expose boolean read state without a persisted read timestamp")
                http("POST", f"/api/v1/notify/inbox/{notification_id}/read", token=tokens[0])
                read_list = http("GET", "/api/v1/notify/inbox?type=contest.started&is_read=true&page=1&size=100",
                                 token=tokens[0])
                read_notice = next((row for row in read_list["list"] if row["id"] == notification_id), None)
                require(read_notice is not None and read_notice["is_read"] is True and "read_at" not in read_notice and
                        sql(f"SELECT is_read FROM notification WHERE id={notification_id}") == "t",
                        "M10 mark-read API did not persist and return the canonical boolean state")
                print("M10 notification boolean read-state API passed", flush=True)
                course = sql(f"SELECT course_id FROM course_grade WHERE tenant_id={tenant} "
                             f"AND student_id={student} ORDER BY course_id LIMIT 1")
                verify_grade_projection(http, sql, require, wait_for, tenant, student, course, *tokens)
                print(f"{cfg['DEPLOY_MODE']}: grade HTTP acceptance passed; upload scanning was not exercised", flush=True)
                return
            teacher_token = http("POST", "/api/v1/auth/login/no",
                                 {"tenant_code": "acceptance-chainlab", "no": "T20260002",
                                  "password": cfg["BOOTSTRAP_ADMIN_PASSWORD"]})["access_token"]
            peer_token = http('POST', '/api/v1/auth/login/no', {
                'tenant_code': 'acceptance-chainlab', 'no': 'T20260003',
                'password': cfg['BOOTSTRAP_ADMIN_PASSWORD'],
            })['access_token']
            verify_paper_references(http, sql, require, tenant, teacher_token, peer_token)
            listed_preferences = http("GET", "/api/v1/notify/preferences", token=teacher_token)
            default_preference = next((row for row in listed_preferences if row["type"] == typ), None)
            forced_preference = next((row for row in listed_preferences if row["type"] == "contest.safety_paused"), None)
            require(len(listed_preferences) == 15 and
                    default_preference == {"type": typ, "enabled": True, "force": False} and
                    forced_preference == {"type": "contest.safety_paused", "enabled": True, "force": True},
                    "preference listing must expose the complete fixed catalog and its forced delivery rule")
            disabled_preference = http("PUT", "/api/v1/notify/preferences",
                                       {"type": typ, "enabled": False}, token=teacher_token)
            require(disabled_preference == {"type": typ, "enabled": False, "force": False} and
                    sql(f"SELECT count(*) FROM notification_preference WHERE tenant_id={tenant} "
                        f"AND account_id={teacher} AND type='{typ}'") == "1",
                    "disabling a preference must persist exactly one closed relation")
            closed_preference = next((row for row in http("GET", "/api/v1/notify/preferences", token=teacher_token)
                                      if row["type"] == typ), None)
            require(closed_preference == disabled_preference, "preference listing did not project the closed relation")
            enabled_preference = http("PUT", "/api/v1/notify/preferences",
                                      {"type": typ, "enabled": True}, token=teacher_token)
            require(enabled_preference == {"type": typ, "enabled": True, "force": False} and
                    sql(f"SELECT count(*) FROM notification_preference WHERE tenant_id={tenant} "
                        f"AND account_id={teacher} AND type='{typ}'") == "0",
                    "re-enabling a preference must delete the redundant default row")
            print(f"{cfg['DEPLOY_MODE']}: M10 default/disabled preference API and minimal row lifecycle passed", flush=True)
            platform_token = None
            if cfg["DEPLOY_MODE"] == "saas":
                platform_token = http("POST", "/api/v1/auth/login/platform",
                                      {"username": cfg["BOOTSTRAP_PLATFORM_ADMIN_USERNAME"],
                                       "password": cfg["BOOTSTRAP_PLATFORM_ADMIN_PASSWORD"]})["access_token"]
                judgers = http("GET", "/api/v1/judge/judgers", token=platform_token)
                testcase = next(row for row in judgers if row["code"] == "testcase-evm")
                frozen = testcase["resource_spec"]["composition_snapshot"]
                require("execution_sidecars" not in testcase["resource_spec"] and len(frozen["private_sidecars"]) == 1 and
                        sql(f"SELECT snapshot->'private_sidecars' = '{json.dumps(frozen['private_sidecars']).replace(chr(39),chr(39)*2)}'::jsonb "
                            f"FROM sandbox_composition WHERE composition_digest='{frozen['composition_digest']}'") == "t",
                        "management sidecars must come from the same immutable M2 record without a duplicate catalog policy")
                http("POST", "/api/v1/judge/judgers", {
                    "code": "unsupported-sidecar", "name": "unsupported sidecar input", "type": 4,
                    "runtime_required": False, "timeout_sec": 30, "status": 2,
                    "composition": {"id": "judge:unsupported", "access_profile": "judge-private"},
                    "resource_spec": {"command": ["judge"], "exec_target": "workspace/evaluator",
                                      "execution_sidecars": [{"name": "evaluator", "ports": [80]}]},
                }, token=platform_token, expected="31003")
                print("saas: M3 private sidecar management projection and unsupported input rejection passed", flush=True)
                review_package_id, review_id = 980000000000079001, 980000000000079002
                sql(f"""
INSERT INTO sim_package (id,code,version,name,category,max_nodes,max_tick,max_events,bundle_key,bundle_hash,
                         interaction_schema,author_type,status)
SELECT {review_package_id},'builtin__ci_review_time','1.0.0','CI review timestamp',category,max_nodes,max_tick,max_events,
       bundle_key,bundle_hash,interaction_schema,1,2
FROM sim_package WHERE author_type=1 ORDER BY id LIMIT 1;
INSERT INTO sim_package_review (id,package_id,submitter_id,result,submitted_at)
VALUES ({review_id},{review_package_id},{teacher},1,'2001-01-01T00:00:00Z');
""")
                try:
                    review_page = http("GET", "/api/v1/sim/reviews?result=pending", token=platform_token)
                    pending_review = next(row for row in review_page["list"] if int(row["id"]) == review_id)
                    require(pending_review["submitted_at"] and "reviewed_at" not in pending_review and
                            "created_at" not in pending_review and "updated_at" not in pending_review,
                            "pending simulation review must expose submission without a fabricated decision")
                    rejection = http("POST", f"/api/v1/sim/reviews/{review_id}/reject",
                                     {"comment": "isolated lifecycle acceptance"}, token=platform_token)["review"]
                    require(rejection["submitted_at"] == pending_review["submitted_at"] and rejection["reviewed_at"] and
                            rejection["result"] == "rejected" and
                            sql(f"SELECT reviewed_at>=submitted_at AND reviewer_id IS NOT NULL AND "
                                f"preview_lease_token='' AND preview_lease_until IS NULL "
                                f"FROM sim_package_review WHERE id={review_id}") == "t",
                            "simulation decision must retain submission and save its actual review time")
                    print("saas: M4 pending review and real rejection timestamp projection passed", flush=True)
                finally:
                    sql(f"DELETE FROM sim_package WHERE id={review_package_id}")
                application_phone = "13900001999"
                application_email = "MixedCase-" + secrets.token_hex(8) + "@Acceptance.Chaimir.io"
                application = http("POST", "/api/v1/platform/applications", {
                    "school_name": "隔离加密验收学院", "school_type": 1, "contact_name": "验收联系人",
                    "contact_phone": application_phone, "contact_email": application_email,
                })
                require(application["contact_phone"] == application_phone and
                        application["contact_email"] == application_email,
                        "application submission must return the submitted contacts")
                application_id = int(application["application_id"])
                detail = http("GET", f"/api/v1/platform/applications/{application_id}", token=platform_token)
                applications = http("GET", "/api/v1/platform/applications?status=1", token=platform_token)
                require(detail["contact_phone"] == application_phone and detail["contact_email"] == application_email,
                        "platform application detail must decrypt protected contacts")
                require(any(int(row["application_id"]) == application_id and
                            row["contact_phone"] == application_phone and row["contact_email"] == application_email
                            for row in applications), "platform application list must decrypt protected contacts")
                phone_hash = hmac.new(cfg["APP_HMAC_KEY"].encode(), application_phone.encode(), hashlib.sha256).hexdigest()
                email_hash = hmac.new(cfg["APP_HMAC_KEY"].encode(), application_email.lower().encode(), hashlib.sha256).hexdigest()
                stored = sql(f"SELECT encode(contact_phone_hash,'hex'), encode(contact_email_hash,'hex'), "
                             f"encode(contact_phone_enc,'hex'), encode(contact_email_enc,'hex') "
                             f"FROM tenant_application WHERE id={application_id}").split("|")
                require(stored[:2] == [phone_hash, email_hash] and
                        stored[2] != application_phone.encode().hex() and
                        stored[3] != application_email.encode().hex(),
                        "application contacts must be encrypted and indexed only by normalized HMAC")
                http("POST", "/api/v1/platform/applications", {
                    "school_name": "重复邮箱验收学院", "school_type": 1, "contact_name": "另一联系人",
                    "contact_phone": "13900001998", "contact_email": application_email.lower(),
                }, expected="13003")
                require(sql(f"SELECT count(*) FROM tenant_application WHERE contact_email_hash=decode('{email_hash}','hex')") == "1",
                        "case-insensitive pending email uniqueness must reject duplicates before insert")
                require(detail["submitted_at"] == application["submitted_at"] and "reviewed_at" not in detail,
                        "pending application must have its submission time without a fabricated review time")
                http("POST", f"/api/v1/platform/applications/{application_id}/reject",
                     {"reason": "隔离验收驳回"}, token=platform_token)
                rejected = http("GET", f"/api/v1/platform/applications/{application_id}", token=platform_token)
                require(rejected["status"] == 3 and rejected["reviewed_at"] and
                        rejected["submitted_at"] == application["submitted_at"] and
                        sql(f"SELECT reviewed_at >= submitted_at AND reviewed_by IS NOT NULL AND tenant_id IS NULL "
                            f"FROM tenant_application WHERE id={application_id}") == "t",
                        "rejection must preserve submission time and persist the actual review time")
                approval = http("POST", "/api/v1/platform/applications", {
                    "school_name": "隔离审核时间学院", "school_type": 1, "contact_name": "审核联系人",
                    "contact_phone": "13900001997", "contact_email": "approval-" + secrets.token_hex(8) + "@acceptance.chaimir.io",
                })
                approval_id = int(approval["application_id"])
                approved_tenant = http("POST", f"/api/v1/platform/applications/{approval_id}/approve", {
                    "tenant_code": "review-" + secrets.token_hex(6), "admin_name": "审核管理员", "admin_phone": "13900001997",
                }, token=platform_token)["tenant"]
                approved = http("GET", f"/api/v1/platform/applications/{approval_id}", token=platform_token)
                require(approved["status"] == 2 and approved["reviewed_at"] and
                        approved["submitted_at"] == approval["submitted_at"] and
                        approved["tenant_id"] == approved_tenant["id"] and
                        sql(f"SELECT reviewed_at >= submitted_at AND reviewed_by IS NOT NULL "
                            f"FROM tenant_application WHERE id={approval_id}") == "t",
                        "approval must atomically create the tenant and record review time without replacing submission time")
                print("saas: pending, rejected and approved school application timestamp contracts passed", flush=True)
                print("saas: application contact encryption, platform decryption, and HMAC duplicate rejection passed", flush=True)
            require(redis("PING") == "PONG", "M10 Redis is not authenticated and ready")

            for identity in (None, "", "invalid", prefix + "x" * 128):
                body = request("invalid")
                if identity is None:
                    body.pop("request_id")
                else:
                    body["request_id"] = identity
                send(body, "A0001")
            require(count("invalid") == 0, "M10 accepted an invalid request identity")

            fault("race", delay=True)
            with ThreadPoolExecutor(max_workers=8) as workers:
                results = list(workers.map(lambda i: send(request("race", [teacher, student] if i % 2 else [student, teacher, teacher])), range(8)))
            clear_fault()
            require(len(results) == 8 and count("race") == 2 and redis("GET", rate_key) == "1",
                    "concurrent M10 replay duplicated recipients or consumed additional rate slots")
            print(f"{cfg['DEPLOY_MODE']}: M10 required identity and 8 concurrent HTTP replays passed", flush=True)

            sql(f"UPDATE notification SET is_read=TRUE WHERE source_ref='{prefix}race' AND receiver_id={teacher}; "
                f"UPDATE notification SET is_deleted=true WHERE source_ref='{prefix}race' AND receiver_id={student}; "
                f"INSERT INTO notification_preference(tenant_id,account_id,type) "
                f"VALUES({tenant},{teacher},'{typ}'),"
                f"({tenant},{student},'{typ}')")
            original_rows = (f"SELECT id,receiver_id,is_read,is_deleted FROM notification "
                             f"WHERE source_ref='{prefix}race' AND receiver_id IN ({teacher},{student}) ORDER BY id")
            rows_before = sql(original_rows)
            send(request("race", [student, teacher]))
            require(rows_before == sql(original_rows)
                    and redis("GET", rate_key) == "1", "persisted replay depended on template or preferences")
            sql(f"DELETE FROM notification_preference WHERE type='{typ}'")
            send(request("second"))
            send(request("limited"), "A0010")
            require(count("limited") == 0, "rate limit retained uncommitted notifications")
            send(request("second"))
            require(redis("GET", rate_key) == "3", "replay consumed a slot after the rate limit")
            redis("DEL", rate_key)
            send(request("race", [student, peer, teacher]))
            require(count("race") == 3 and rows_before == sql(original_rows) and redis("GET", rate_key) == "1",
                    "partially persisted replay changed existing recipients or failed to deliver the remaining recipient")
            print(f"{cfg['DEPLOY_MODE']}: M10 template/preference changes, tombstones and rate rollback passed", flush=True)

            redis("DEL", rate_key)
            fault("atomic", receiver=student)
            send(request("atomic", [student, teacher]), "A0003")
            require(count("atomic") == 0 and redis("GET", rate_key) == "", "partial recipient failure escaped the transaction")
            clear_fault()
            send(request("atomic", [teacher, student]))
            require(count("atomic") == 2 and redis("GET", rate_key) == "1", "transaction retry did not recover all recipients")

            redis("DEL", rate_key)
            fault("restart")
            first_consumer = consumer()["name"]
            restart_event = event("restart")
            sequence = publish(restart_event)
            wait_for("real handler database failure", lambda: any(
                restart_event["trace_id"] in line and "fixture notify transaction failure" in line
                for line in log_path.read_text(encoding="utf-8", errors="replace").splitlines()))
            require(count("restart") == 0 and not acknowledged(sequence), "failed M10 transaction was acknowledged")
            stop_server()
            run(*docker, "stop", "--time=5", broker, env=host_env)
            clear_fault()
            run(*docker, "start", broker, env=host_env)
            stop_server = start()
            wait_for("M10 transaction after process and broker restart", lambda: count("restart") == 1 and acknowledged(sequence))
            require(consumer()["name"] == first_consumer and redis("GET", rate_key) == "1", "restart changed durable ownership or duplicated the send")
            print(f"{cfg['DEPLOY_MODE']}: real M10 transaction rollback and process/broker restart delivery passed", flush=True)

            redis("DEL", rate_key)
            fault("dead")
            publish(event("dead"))

            def dead_letter():
                message = rpc(f"$JS.API.STREAM.MSG.GET.{cfg['NATS_STREAM_NAME']}_DEAD",
                              {"last_by_subj": cfg["NATS_DEAD_LETTER_PREFIX"] + ".notify.send.requested"}).get("message")
                return json.loads(base64.b64decode(message["data"])) if message else None

            def dead_request():
                candidate = dead_letter()
                if not candidate:
                    return None
                payload = json.loads(base64.b64decode(candidate["payload"]))
                return candidate if payload.get("request_id") == prefix + "dead" else None

            dead = wait_for("M10 exhausted retries persisted in DLQ", dead_request)
            original = base64.b64decode(dead["payload"])
            require(dead["attempt_count"] == 3 and dead["queue"] == "notify-send" and
                    dead["original_subject"] == "notify.send.requested" and
                    json.loads(original)["request_id"] == prefix + "dead" and count("dead") == 0,
                    "M10 DLQ did not retain the original failed request")
            clear_fault()
            sequence = publish(original)
            wait_for("repaired M10 DLQ replay", lambda: count("dead") == 1 and acknowledged(sequence))
            sequence = publish(original)
            wait_for("duplicate repaired replay ACK", lambda: acknowledged(sequence))
            require(count("dead") == 1 and redis("GET", rate_key) == "1", "DLQ recovery duplicated notification or rate consumption")
            print(f"{cfg['DEPLOY_MODE']}: M10 DLQ retained request and repair/replay deduplication passed", flush=True)

            invalid_event = event("invalid_event")
            invalid_event.pop("request_id")
            publish(invalid_event)

            def rejected_event():
                dead = dead_letter()
                if dead and json.loads(base64.b64decode(dead["payload"]))["trace_id"] == invalid_event["trace_id"]:
                    return dead
                return None

            rejected = wait_for("M10 event missing its request identity", rejected_event)
            require("A0001" in rejected["last_error"] and count("invalid_event") == 0, "M10 event bypassed required request identity")
            sql(f"INSERT INTO notification_preference(tenant_id,account_id,type) "
                f"VALUES({tenant},{teacher},'contest.started') ON CONFLICT DO NOTHING")
            sequence = publish(event("force", notification_type="contest.started"))
            wait_for("forced notification despite disabled preference", lambda: count("force") == 1 and acknowledged(sequence))
            http("PUT", "/api/v1/notify/preferences", {"type": "contest.started", "enabled": False}, token=teacher_token, expected="A0005")
            print(f"{cfg['DEPLOY_MODE']}: M10 event identity rejection and forced preference boundary passed", flush=True)

            inbox = http("GET", inbox_path + f"?type={typ}&page=1&size=100", token=teacher_token)
            restart = next(row for row in inbox["list"] if row["type"] == typ and "restart" in row["content"])
            require(restart["title"] == "新作业已发布", "M10 restart recovery did not use the catalog title")
            require(restart["is_read"] is False and "read_at" not in restart,
                    "M10 inbox must expose boolean read state without an unused read timestamp")
            require(len([row for row in inbox["list"] if row["type"] == typ and "dead" in row["content"]]) == 1,
                    "teacher inbox duplicated DLQ recovery")
            before = http("GET", inbox_path + "/unread-count", token=teacher_token)["unread"]
            http("POST", inbox_path + f"/{restart['id']}/read", token=teacher_token)
            read_list = http("GET", inbox_path + f"?type={typ}&is_read=true&page=1&size=100", token=teacher_token)
            read_restart = next((row for row in read_list["list"] if row["id"] == restart["id"]), None)
            require(read_restart is not None and read_restart["is_read"] is True and "read_at" not in read_restart,
                    "M10 read action did not persist and return the canonical boolean state")
            require(http("GET", inbox_path + "/unread-count", token=teacher_token)["unread"] == before - 1, "teacher unread count did not reflect read")
            sql("REVOKE SELECT ON notification FROM chaimir_app")
            try:
                http("GET", inbox_path + "/unread-count", token=teacher_token, expected="A0012")
            finally:
                sql("GRANT SELECT ON notification TO chaimir_app")
            require(http("GET", inbox_path + "/unread-count", token=teacher_token)["unread"] == before - 1, "teacher HTTP retry did not recover authoritative unread count")
            print(f"{cfg['DEPLOY_MODE']}: teacher password login, inbox, read/unread and failed HTTP retry passed", flush=True)

            student_token = http("POST", "/api/v1/auth/login/no",
                                 {"tenant_code": "acceptance-chainlab", "no": "S20260001",
                                  "password": cfg["BOOTSTRAP_ADMIN_PASSWORD"]})["access_token"]
            experiment_id, instance_id, course_id = sql(
                "SELECT e.id,i.id,e.course_id FROM experiment e JOIN experiment_instance i "
                f"ON i.tenant_id=e.tenant_id AND i.experiment_id=e.id WHERE e.tenant_id={tenant} "
                f"AND i.owner_account_id={student}").split("|")
            reports = http("GET", f"/api/v1/experiment/experiments/{experiment_id}/reports", token=teacher_token)["list"]
            groups = http("GET", f"/api/v1/experiment/experiments/{experiment_id}/groups", token=teacher_token)
            group = next(row for row in groups if any(member["student_id"] == str(student) for member in row["members"]))
            require("created_at" not in group and
                    all("created_at" not in member for member in group["members"]) and
                    [int(member["student_id"]) for member in group["members"]] ==
                    sorted(int(member["student_id"]) for member in group["members"]),
                    "group API must preserve names, roles and stable member order without unused creation metadata")
            report = next(row for row in reports if row["student_id"] == str(student))
            wait_for("seeded experiment event delivery", lambda: sql(
                f"SELECT count(*) FROM course_experiment_score WHERE tenant_id={tenant} "
                f"AND instance_id={instance_id} AND score=128.50") == "2")
            wait_for("seeded experiment notification", lambda: sql(
                f"SELECT count(*) FROM notification WHERE tenant_id={tenant} AND type='experiment.completed'") == "1")
            grade_path = f"/api/v1/experiment/instances/{report['instance_id']}/reports/{report['student_id']}/grade"
            grade_request = {"manual_score": 29.5, "comment": "HTTP acceptance revision",
                             "submitted_at": report["submitted_at"]}
            run(*docker, "stop", "--time=1", broker, env=host_env)
            graded = http("POST", grade_path, grade_request, token=teacher_token)
            require(graded["manual_score"] == 29.5, "M7 report did not commit while broker was unavailable")
            scored = json.loads(sql("SELECT payload FROM experiment_event_outbox "
                                    f"WHERE tenant_id={tenant} AND aggregate_id={instance_id} "
                                    "AND subject=1 ORDER BY event_revision DESC LIMIT 1"))
            require(scored["score"] == 129.5 and scored["max_score"] == 300 and
                    len(scored["student_ids"]) == 2 and not scored["pending"],
                    "M7 did not freeze its score and actual group membership in the outbox")
            require(sql(f"SELECT status FROM experiment_event_outbox WHERE id={scored['event_id']}") != "3",
                    "M7 marked an event published without a broker ACK")
            run(*docker, "start", broker, env=host_env)

            def score_delivered():
                return (sql(f"SELECT status FROM experiment_event_outbox WHERE id={scored['event_id']}") == "3" and
                        sql(f"SELECT count(*) FROM course_experiment_score WHERE tenant_id={tenant} "
                            f"AND instance_id={instance_id} AND score=129.50 AND max_score=300 "
                            f"AND score_revision={scored['score_revision']}") == "2" and
                        sql(f"SELECT count(*) FROM notification WHERE tenant_id={tenant} "
                            f"AND source_ref='experiment:2026:score:{scored['event_id']}'") == "1")

            wait_for("M7 outbox recovery into M6 and M10", score_delivered)
            before_outbox = sql(f"SELECT count(*) FROM experiment_event_outbox WHERE aggregate_id={instance_id}")
            http("POST", grade_path, grade_request, token=teacher_token)
            require(sql(f"SELECT count(*) FROM experiment_event_outbox WHERE aggregate_id={instance_id}") == before_outbox,
                    "unchanged report grade generated a redundant score revision")
            sequence = publish(scored, "experiment.scored")
            wait_for("M6 and M10 experiment replay ACKs", lambda: acknowledged(sequence, "experiment.scored"))
            require(score_delivered(), "experiment replay changed score revision or duplicated its notification")
            verify_experiment_locked_score(http, sql, require, wait_for, connection, tenant, instance_id, report, teacher_token, scored)
            compute_path = f"/api/v1/teaching/courses/{course_id}/grades/compute"
            http("POST", compute_path, token=teacher_token, expected="13027")
            sql(f"UPDATE tenant SET enabled_modules="
                f"ARRAY['teaching','experiment','contest','grade'] WHERE id={tenant}")
            admin_token = http("POST", "/api/v1/auth/login/no",
                               {"tenant_code": "acceptance-chainlab", "no": "T20260001",
                                "password": cfg["BOOTSTRAP_ADMIN_PASSWORD"]})["access_token"]
            verify_alert_rule_scope_projection(http, sql, require, wait_for, tenant, admin_token, platform_token)
            verify_statistics_projection(http, sql, require, wait_for, tenant, admin_token, platform_token)
            verify_grade_projection(http, sql, require, wait_for, tenant, student, course_id, admin_token, student_token)
            announcement = http("POST", "/api/v1/notify/announcements", {
                "title": "Database scope projection " + secrets.token_hex(4),
                "content": "Announcement scope is derived from the audience.",
                "scope": 3, "target_roles": [3],
            }, token=admin_token)
            announcement_id = announcement["id"]
            require(announcement["scope"] == 3 and announcement["target_roles"] == [3] and
                    announcement["tenant_id"] == tenant,
                    "tenant announcement API did not return the scope derived from target roles")
            listed_announcement = http("GET", "/api/v1/notify/announcements?page=1&size=100", token=teacher_token)
            visible_announcement = next((row for row in listed_announcement["list"]
                                         if row["id"] == announcement_id), None)
            require(visible_announcement is not None and visible_announcement["scope"] == 3 and
                    visible_announcement["is_read"] is False,
                    "targeted teacher announcement was missing or returned a stale read state")
            http("POST", f"/api/v1/notify/announcements/{announcement_id}/read", token=teacher_token)
            require(sql(f"SELECT count(*) FROM announcement_read WHERE tenant_id={tenant} "
                        f"AND announcement_id={announcement_id} AND account_id={teacher}") == "1",
                    "announcement read must store the scoped relation")
            listed_after_read = http("GET", "/api/v1/notify/announcements?page=1&size=100", token=teacher_token)
            read_announcement = next((row for row in listed_after_read["list"]
                                      if row["id"] == announcement_id), None)
            require(read_announcement is not None and read_announcement["is_read"] is True,
                    "announcement list did not derive read state from relation existence")
            print(f"{cfg['DEPLOY_MODE']}: M10 announcement scope projection and relation-only read state passed", flush=True)
            semester_name = "DATERANGE HTTP acceptance"
            semester = http("POST", "/api/v1/grade-center/semesters", {
                "name": semester_name, "start_date": "2030-01-01", "end_date": "2030-06-30", "is_current": False,
            }, token=admin_token)
            require(semester["start_date"] == "2030-01-01" and semester["end_date"] == "2030-06-30",
                    "semester HTTP create did not round-trip inclusive dates through daterange")
            listed_semesters = http("GET", "/api/v1/grade-center/semesters", token=admin_token)
            require(any(item["id"] == semester["id"] and item["start_date"] == "2030-01-01" and
                        item["end_date"] == "2030-06-30" for item in listed_semesters),
                    "semester HTTP list did not project daterange endpoints")
            http("POST", "/api/v1/grade-center/semesters", {
                "name": semester_name + " overlap", "start_date": "2030-06-30",
                "end_date": "2030-12-31", "is_current": False,
            }, token=admin_token, expected="B0001")
            require(sql(f"SELECT count(*) FROM semester WHERE tenant_id={tenant} AND name LIKE 'DATERANGE HTTP acceptance%'") == "1",
                    "overlapping semester HTTP create left a database row")
            sql(f"UPDATE tenant SET enabled_modules="
                f"ARRAY['teaching','experiment','contest'] WHERE id={tenant}")
            print(f"{cfg['DEPLOY_MODE']}: semester DATERANGE create/list, inclusive boundaries and overlap error passed", flush=True)
            def restart_submission_worker():
                nonlocal stop_server
                stop_server()
                stop_server = start()
            verify_submission_facts(cfg, http, sql, require, wait_for, tenant, semester['id'], teacher_token, student_token,
                                    restart_submission_worker)
            department = sql(f"SELECT org_unit_id FROM account WHERE tenant_id={tenant} AND id={teacher}")
            student_class = sql(f"SELECT org_unit_id FROM account WHERE tenant_id={tenant} AND id={student}")
            student_enrollment_year = sql(f"SELECT enrollment_year FROM organization_unit WHERE tenant_id={tenant} AND id={student_class}")
            for number, identity, organization, phone, roles in (
                    ("CI-T-REF", 2, department, "13800009991", [3]),
                    ("CI-S-REF", 1, student_class, "13800009992", [4])):
                body = {"phone": "\t" + phone + "\u3000", "name": "database account fixture", "no": number,
                        "base_identity": identity, "org_id": organization,
                        "initial_password": cfg["BOOTSTRAP_ADMIN_PASSWORD"], "use_activation": False}
                created = http("POST", "/api/v1/accounts", body, token=admin_token)["account"]
                directory = http("GET", "/api/v1/accounts?keyword=" + phone, token=admin_token)
                signed_in = http("POST", "/api/v1/auth/login/phone", {"phone": phone, "password": cfg["BOOTSTRAP_ADMIN_PASSWORD"]})
                require(directory["total"] == 1 and directory["list"][0]["id"] == created["id"] and
                        created["phone_masked"] == signed_in["account"]["phone_masked"] == phone[:3] + "****" + phone[7:] and
                        signed_in["account"]["id"] == created["id"],
                        "account creation, directory lookup, display masking and phone login must share canonical digits")
                require(created["roles"] == roles and created["org_id"] == organization and created["no"] == number and
                        (created.get("enrollment_year") == int(student_enrollment_year) if identity == 1 else "enrollment_year" not in created),
                        "new account did not return its stored organization and derived base role")
                update = {"name": "updated database account fixture", "org_id": organization}
                if identity != 1:
                    update["title"] = "fixture title"
                edited = http("PATCH", f"/api/v1/accounts/{created['id']}", update, token=admin_token)
                require(edited["name"] == update["name"] and edited["roles"] == roles and
                        (edited.get("enrollment_year") == int(student_enrollment_year) if identity == 1 else edited.get("title") == update["title"]),
                        "account update did not preserve its identity and complete organization details")
            http("POST", f"/api/v1/accounts/{peer}/grant-admin", token=admin_token)
            require(http("GET", f"/api/v1/accounts/{peer}", token=admin_token)["roles"] == [2, 3],
                    "school administration grant did not retain the teacher base role")
            admins = http("GET", "/api/v1/accounts?role=2&keyword=T20260003", token=admin_token)
            require(admins["total"] == 1 and admins["list"][0]["id"] == str(peer),
                    "school administrator filter did not read the account-owned grant")
            http("POST", f"/api/v1/accounts/{peer}/revoke-admin", token=admin_token)
            require(http("GET", f"/api/v1/accounts/{peer}", token=admin_token)["roles"] == [3],
                    "school administration revoke removed the teacher base role")
            http("POST", f"/api/v1/accounts/{student}/grant-admin", token=admin_token, expected="12013")
            shared_phone = {"phone": "13900002001", "password": cfg["BOOTSTRAP_ADMIN_PASSWORD"]}
            # Selecting tenants returns no credentials; avoid rotating the student's ongoing session here.
            if cfg["DEPLOY_MODE"] == "saas":
                options = http("POST", "/api/v1/auth/login/phone", shared_phone)
                require(options["need_select_tenant"] and not options.get("access_token") and
                        {t["code"] for t in options["tenants"]} == {"acceptance-chainlab", "acceptance-isolation"},
                        "the shared phone must offer its two schools before password login")
            http("POST", "/api/v1/auth/login/phone", {**shared_phone, "tenant_id": "9223372036854775807"}, expected="12004")
            print(f"{cfg['DEPLOY_MODE']}: M1 HTTP normalized account creation, phone search/login, tenant selection, derived roles and administration grant/revoke passed", flush=True)
            import_records = [
                ["phone", "name", "no", "org_id", "title", "initial_password"],
                ["13800009993", "Imported teacher", "CI-IMPORT-REF", department, "fixture", cfg["BOOTSTRAP_ADMIN_PASSWORD"]],
                ["invalid", "Rejected row", "CI-IMPORT-BAD", department, "", ""],
            ]
            preview = upload_csv("/api/v1/accounts/import/preview", admin_token, import_records, "teacher")
            preview_id = preview["preview_id"]
            require((preview["total"], preview["valid"], preview["invalid"]) == (2, 1, 1), "import preview counts changed")
            resumed = http("GET", "/api/v1/import-previews/" + preview_id, token=admin_token)
            require(resumed == preview and "password_hash" not in json.dumps(resumed), "resume exposed original import data")
            pending = http("GET", "/api/v1/import-previews?type=teacher", token=admin_token)
            require(any(row["preview_id"] == preview_id for row in pending["list"]), "pending import was not discoverable")
            with ThreadPoolExecutor(max_workers=2) as pool:
                replies = list(pool.map(lambda _: http("POST", "/api/v1/accounts/import/commit", {"preview_id": preview_id},
                                                      token=admin_token, expected=("0", "14005")), range(2)))
            committed = [row["batch"] for row in replies if row and "batch" in row]
            require(len(committed) == 1 and committed[0]["id"] == preview_id and
                    (committed[0]["total"], committed[0]["success"], committed[0]["failed"]) == (2, 1, 1) and
                    "status" not in committed[0], "concurrent import did not complete once on the same resource")
            require(sql(f"SELECT count(*) FROM account WHERE tenant_id={tenant} AND no='CI-IMPORT-REF'") == "1" and
                    sql(f"SELECT rows IS NULL AND submitted_at IS NOT NULL FROM import_batch WHERE id={preview_id}") == "t",
                    "import duplicated an account or retained password hashes")
            http("GET", "/api/v1/import-previews/" + preview_id, token=admin_token, expected="14005")
            history = http("GET", "/api/v1/accounts/import/batches", token=admin_token)
            require(any(row["id"] == preview_id for row in history), "committed import was missing from history")
            organization = upload_csv("/api/v1/org/import/preview", admin_token,
                                      [["kind", "name", "code_or_parent_id", "enrollment_year"],
                                       ["department", "Database import fixture", "CI-DB", ""]])
            organization_id = organization["preview_id"]
            organization_result = http("POST", "/api/v1/org/import/commit", {"preview_id": organization_id}, token=admin_token)
            require(organization_result["batch"]["id"] == organization_id and organization_result["batch"]["success"] == 1,
                    "organization import did not use the same batch lifecycle")
            abandoned = upload_csv("/api/v1/accounts/import/preview", admin_token, import_records, "teacher")["preview_id"]
            http("DELETE", "/api/v1/import-previews/" + abandoned, token=admin_token)
            require(sql(f"SELECT count(*) FROM import_batch WHERE id={abandoned}") == "0", "discard retained the original import")
            print(f"{cfg['DEPLOY_MODE']}: M1 real CSV preview/resume, concurrent commit, result history, private-data clearing and organization import passed", flush=True)

            school = http("GET", "/api/v1/tenant/config", token=admin_token)
            module_config = {"display_name": school["display_name"], "enabled_modules": school["enabled_modules"],
                             "auth_mode": school["auth_mode"], "enable_activation_code": school["enable_activation_code"]}
            for invalid in (None, [], ["unknown"], ["teaching", "teaching"], ["teaching", None]):
                http("PATCH", "/api/v1/tenant/config", {**module_config, "enabled_modules": invalid},
                     token=admin_token, expected="13017")
            http("PATCH", "/api/v1/tenant/config", {k: v for k, v in module_config.items() if k != "enabled_modules"},
                 token=admin_token, expected="13017")
            for invalid in ([1], "teaching"):
                http("PATCH", "/api/v1/tenant/config", {**module_config, "enabled_modules": invalid},
                     token=admin_token, expected="11011")
            http("PATCH", "/api/v1/tenant/config", {**module_config, "unused_flag": True},
                 token=admin_token, expected="11011")
            require(http("GET", "/api/v1/tenant/config", token=admin_token)["enabled_modules"] == school["enabled_modules"],
                    "invalid module configuration changed tenant authorization")
            saved_modules = enable_experiment_modules(admin_token, school)
            require(saved_modules['enabled_modules'] == ['teaching','experiment','contest','sim','grade'],
                    'native tenant module update did not normalize the closed set')
            require(http('GET', '/api/v1/me', token=admin_token)['enabled_modules'] == saved_modules['enabled_modules'],
                    'session authorization differs from the native tenant module configuration')
            print(f"{cfg['DEPLOY_MODE']}: native tenant module config strict input, canonical round trip and session authorization passed", flush=True)

            sql("CREATE FUNCTION fixture_export_failure() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN "
                "IF NEW.subject='admin.audit_export' AND NEW.status=4 THEN "
                "RAISE EXCEPTION 'fixture export commit failure'; END IF; RETURN NEW; END $$; "
                "CREATE TRIGGER fixture_export_failure BEFORE UPDATE ON transfer_task "
                "FOR EACH ROW EXECUTE FUNCTION fixture_export_failure()")
            audit_export = http("GET", "/api/v1/admin/audit/export", token=admin_token)
            export_id = audit_export["task_id"]
            wait_for("export completion rollback and retry", lambda: sql(f"SELECT status FROM transfer_task WHERE id={export_id}") == "3")
            original_input = sql(f"SELECT input::text FROM transfer_task WHERE id={export_id}")
            stop_server()
            print("export stopped state: " + sql(f"SELECT json_build_object('status',status,'attempt_count',attempt_count,'last_error',last_error,'lease_until',lease_until,'next_attempt_after',next_attempt_after)::text FROM transfer_task WHERE id={export_id}"), flush=True)
            sql("DROP TRIGGER fixture_export_failure ON transfer_task; DROP FUNCTION fixture_export_failure()")
            stop_server = start()
            try:
                wait_for("export replay after process restart", lambda: sql(f"SELECT status FROM transfer_task WHERE id={export_id}") == "4")
            except RuntimeError:
                print("export timeout state: " + sql(f"SELECT json_build_object('status',status,'attempt_count',attempt_count,'last_error',last_error,'lease_until',lease_until,'next_attempt_after',next_attempt_after)::text FROM transfer_task WHERE id={export_id}"), flush=True)
                raise
            require(sql(f"SELECT input::text FROM transfer_task WHERE id={export_id}") == original_input and
                    int(sql(f"SELECT attempt_count FROM transfer_task WHERE id={export_id}")) >= 2,
                    "export retry lost its authorized input or retry ownership")
            grade_export = http("GET", f"/api/v1/teaching/courses/{course_id}/grades/export", token=teacher_token)
            wait_for("course grade XLSX export", lambda: sql(f"SELECT status FROM transfer_task WHERE id={grade_export['task_id']}") == "4")
            for exported, token, signature in ((audit_export, admin_token, b"id,tenant_id"), (grade_export, teacher_token, b"PK")):
                task_id = exported["task_id"]
                require(isinstance(task_id, str) and task_id.isdecimal(), "public export ID must be a decimal string")
                require(sql(f"SELECT count(*) FROM audit_log WHERE action IN ('admin.audit.export', 'teaching.grade.export') "
                            f"AND detail->'transfer_task_id' = to_jsonb({task_id}::bigint)") == "1",
                        "export audit must retain the exact numeric task ID")
                task_path = "/api/v1/transfer/tasks/" + task_id
                task = http("GET", task_path, token=token)
                require(task["task_id"] == task_id and task["status"] == "succeeded" and "input" not in task, "public task exposed its input or lost its terminal state")
                http("GET", task_path, token=student_token, expected="11603")
                grants = [http("POST", task_path + "/download-grant", token=token)["token"] for _ in range(2)]
                require(grants[0] != grants[1], "independent export grants share a token")
                for grant in grants:
                    download = "/api/v1/storage/download?token=" + grant
                    with opener.open(Request(base + download, headers={"Authorization": "Bearer " + token}), timeout=15) as response:
                        require(response.read().startswith(signature), "downloaded export was not the real CSV or XLSX artifact")
                    http("GET", download, token=token, expected="11702")
            print(f"{cfg['DEPLOY_MODE']}: M9 export rollback/retry/process restart and M6 XLSX export, private input, ownership and real artifact downloads passed", flush=True)
            teaching_path = "/api/v1/teaching"
            schedule = [{"weekday": 2, "period": "13:30–15:05", "room": "实验室 A302"},
                        {"weekday": 5, "period": "第 3–4 节"}]
            course_request = {
                "name": "Compact database acceptance", "semester_id": semester["id"], "type": 1,
                "difficulty": 1, "credits": 1.23456789, "schedule": schedule,
                "start_at": "2099-01-01T00:00:00Z", "end_at": "2099-06-01T00:00:00Z"}
            new_course = http("POST", teaching_path + "/courses", course_request, token=teacher_token)
            require(new_course["schedule"] == schedule and new_course["credits"] == 1.23456789,
                    "course creation lost ordered schedule slots or academic credit precision")
            new_id = new_course["id"]
            teaching_course = teaching_path + "/courses/" + new_id
            for invalid, expected in (({}, "61002"), ([None], "61002"), ([{}], "61002"),
                                      ([{"weekday": 1, "period": "第 1 节", "unused": True}], "61002"),
                                      ([{"weekday": None, "period": "第 1 节"}], "61002"),
                                      ([{"weekday": 1, "period": "第 1 节", "room": None}], "61002"),
                                      ([{"weekday": 1, "period": None}], "61002"),
                                      ([{"weekday": 0, "period": "第 1 节"}], "61002"),
                                      ([{"weekday": 8, "period": "第 1 节"}], "61002"),
                                      ([{"weekday": 1, "period": " "}], "61002"),
                                      ([{"weekday": 1, "period": "时" * 65}], "61002"),
                                      ([{"weekday": 1, "period": "第 1 节", "room": "室" * 129}], "61002")):
                http("PATCH", teaching_course, {**course_request, "schedule": invalid}, token=teacher_token, expected=expected)
            for invalid in (-1, 100, None):
                http("PATCH", teaching_course, {**course_request, "credits": invalid}, token=teacher_token, expected="61002")
            http("PATCH", teaching_course, {k: v for k, v in course_request.items() if k != "credits"},
                 token=teacher_token, expected="61002")
            unchanged = http("GET", teaching_course + "/outline", token=teacher_token)["course"]
            require(unchanged["schedule"] == schedule and unchanged["credits"] == 1.23456789,
                    "invalid course edits changed persistent schedule or credits")
            zero_credit = http("PATCH", teaching_course, {**course_request, "credits": 0}, token=teacher_token)
            require(zero_credit["credits"] == 0 and zero_credit["schedule"] == schedule,
                    "zero-credit course edit lost schedule slots")
            restored_course = http("PATCH", teaching_course, course_request, token=teacher_token)
            require(restored_course["credits"] == 1.23456789 and restored_course["schedule"] == schedule,
                    "course edit failed to preserve academic credit precision")
            print(f"{cfg['DEPLOY_MODE']}: M6 typed multi-slot schedules, invalid edit rollback and decimal/zero credits passed", flush=True)
            chapter = http("POST", teaching_course + "/chapters", {"title": "Fixture", "sort": 1}, token=teacher_token)
            lesson = http("POST", teaching_path + f"/chapters/{chapter['id']}/lessons",
                          {"title": "Fixture lesson", "content_type": 2, "content_ref": {"markdown": "fixture"}, "sort": 1},
                          token=teacher_token)
            chapter = http("PATCH", teaching_course + f"/chapters/{chapter['id']}", {"title": "Edited fixture", "sort": 2}, token=teacher_token)
            lesson = http("PATCH", teaching_path + f"/chapters/{chapter['id']}/lessons/{lesson['id']}",
                          {"title": "Edited lesson", "content_type": 2, "content_ref": {"markdown": "edited"}, "sort": 2}, token=teacher_token)
            outline = http("GET", teaching_course + "/outline", token=teacher_token)
            require(chapter["sort"] == 2 and lesson["sort"] == 2 and
                    any(row["id"] == lesson["id"] and row["title"] == "Edited lesson" for row in outline["lessons"]) and
                    not ({"created_at", "updated_at"} & chapter.keys()) and not ({"created_at", "updated_at"} & lesson.keys()),
                    "chapter/lesson edits and outline must use explicit content/order without retired timestamps")
            http("POST", teaching_course + "/publish", token=teacher_token)
            member = http("POST", teaching_path + "/courses/join", {"invite_code": new_course["invite_code"]}, token=student_token)
            again = http("POST", teaching_path + "/courses/join", {"invite_code": new_course["invite_code"]}, token=student_token)
            require("id" not in member and member == again and member["student_id"] == str(student),
                    "repeat enrollment changed its business identity or join time")
            verify_class_enrollment(http, sql, require, tenant, new_course, teacher_token, peer_token, student_token, member)
            http("POST", teaching_path + f"/lessons/{lesson['id']}/progress",
                 {"status": 2, "video_pos": 10, "duration_sec": 4}, token=student_token)
            http("POST", teaching_path + f"/lessons/{lesson['id']}/progress",
                 {"status": 3, "video_pos": 20, "duration_sec": 6}, token=student_token)
            progress = http("GET", teaching_course + "/my-progress", token=student_token)
            require(len(progress) == 1 and progress[0]["duration_sec"] == 10 and progress[0]["status"] == 3,
                    "composite progress key duplicated or lost elapsed time")
            courses = http("GET", teaching_path + "/courses?role=student&size=100", token=student_token)["list"]
            course_progress = next((course["my_progress"] for course in courses if course["id"] == new_id), None)
            require(course_progress == {"lesson_count": 1, "completed_count": 1},
                    "student course listing lost progress after removal of its surrogate key")
            question_code, question_version = sql(f"SELECT code,version FROM content_item WHERE tenant_id={tenant} "
                                                 "AND code='quiz-bft-safety-liveness' AND version='1.0.0'").split("|")
            assignment = http("POST", teaching_course + "/assignments", {
                "title": "Fixture assignment", "chapter_id": chapter["id"], "due_at": "2099-05-01T00:00:00Z",
                "max_attempts": 3, "late_policy": 3,
                "items": [{"item_code": question_code, "item_version": question_version, "score": 40, "seq": 1}]}, token=teacher_token)
            assignment = assignment.get("assignment", assignment)
            assignment_id = assignment["id"]
            http("POST", teaching_path + f"/assignments/{assignment_id}/publish", token=teacher_token)
            draft_path = teaching_path + f"/assignments/{assignment_id}/draft"
            require(http("GET", draft_path, token=student_token)["exists"] is False, "missing draft must be explicit")
            detail = http("GET", teaching_path + f"/assignments/{assignment_id}", token=student_token)
            item_id = str(detail["items"][0]["seq"])
            answers = {item_id: "在部分节点作恶时仍保持一致性"}
            http("POST", draft_path, {"content": answers}, token=student_token)
            saved_draft = http("GET", draft_path, token=student_token)
            require(saved_draft["exists"] and saved_draft["content"] == answers and "id" not in saved_draft,
                    "saved draft was not restored using assignment and student")
            weights_path = teaching_course + "/grade-weights"
            require(http("GET", weights_path, token=teacher_token) == [], "new course has inherited weights")
            weights = [{"source_type": 1, "source_ref": assignment_id, "weight": 100}]
            require(http("PUT", weights_path, {"items": weights}, token=teacher_token) == weights,
                    "weights must be returned without artificial identities")
            invalid = [{"source_type": 1, "source_ref": assignment_id, "weight": 50.001},
                       {"source_type": 2, "source_ref": experiment_id, "weight": 49.999}]
            http("PUT", weights_path, {"items": invalid}, token=teacher_token, expected="64002")
            require(http("GET", weights_path, token=teacher_token) == weights, "invalid replacement changed weights")
            computed = http("POST", teaching_course + "/grades/compute", token=teacher_token)
            require(len(computed) == 1 and computed[0]["final_total"] == 0,
                    "course composite grade did not retain a legitimate zero")
            grade_key = f"tenant_id={tenant} AND course_id={new_id} AND student_id={student}"
            before_grade = sql(f"SELECT row_to_json(g) FROM course_grade g WHERE {grade_key}")
            before_events = sql(f"SELECT count(*) FROM teaching_grade_event_outbox WHERE {grade_key}")
            sql("CREATE FUNCTION fixture_grade_audit_failure() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN "
                "IF NEW.action='teaching.grade.override' THEN RAISE EXCEPTION 'fixture audit rejection'; "
                "END IF; RETURN NEW; END $$; CREATE TRIGGER fixture_grade_audit_failure BEFORE INSERT ON audit_log "
                "FOR EACH ROW EXECUTE FUNCTION fixture_grade_audit_failure()")
            try:
                http("PATCH", teaching_course + f"/grades/{student}", {"total": 75}, token=teacher_token, expected="61002")
            finally:
                sql("DROP TRIGGER fixture_grade_audit_failure ON audit_log; DROP FUNCTION fixture_grade_audit_failure()")
            require(sql(f"SELECT row_to_json(g) FROM course_grade g WHERE {grade_key}") == before_grade and
                    sql(f"SELECT count(*) FROM teaching_grade_event_outbox WHERE {grade_key}") == before_events,
                    "failed audit left a grade overwrite or outbox event")
            adjusted = http("PATCH", teaching_course + f"/grades/{student}", {"total": 75}, token=teacher_token)
            require(adjusted["final_total"] == 75 and adjusted["is_overridden"], "grade override did not commit with audit")
            http("PATCH", teaching_course + f"/grades/{peer}", {"total": 75}, token=teacher_token, expected="64001")
            require(sql(f"SELECT count(*) FROM course_grade WHERE tenant_id={tenant} AND course_id={new_id}") == "1",
                    "missing grade was misreported as locked or created by an override")
            sql(f"UPDATE course SET grades_locked=true WHERE id={new_id}")
            http("PUT", weights_path, {"items": weights}, token=teacher_token, expected="64003")
            http("POST", teaching_course + "/grades/compute", token=teacher_token, expected="64003")
            http("POST", teaching_course + "/end", token=teacher_token)
            review_path = teaching_course + "/review"
            require(http("GET", review_path, token=student_token)["review"] is None, "absent review must be null")
            review = http("POST", review_path, {"rating": 5, "comment": "first"}, token=student_token)
            second = http("POST", review_path, {"rating": 4, "comment": "updated"}, token=student_token)
            require("id" not in review and second["created_at"] == review["created_at"] and second["rating"] == 4,
                    "review update created a separate identity or changed its first timestamp")
            require(http("GET", review_path, token=student_token)["review"] == second, "member-owned review was not restored")
            command, connection_env = connection
            with ThreadPoolExecutor(max_workers=1) as pool, subprocess.Popen(
                [*command, "-q"], env=connection_env, text=True, encoding="utf-8",
                stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
            ) as reader:
                try:
                    reader.stdin.write(f"BEGIN; SET LOCAL app.tenant_id='{tenant}'; "
                                       "SET LOCAL idle_in_transaction_session_timeout='20s'; "
                                       f"SELECT id FROM course WHERE tenant_id={tenant} AND id={new_id} FOR SHARE;\n")
                    reader.stdin.flush()
                    require(pool.submit(reader.stdout.readline).result(timeout=10).strip() == new_id,
                            "review concurrency fixture did not hold the exact course shared lock")
                    parallel_review = http("POST", review_path, {"rating": 4, "comment": "parallel reader"}, token=student_token)
                    require(parallel_review["created_at"] == review["created_at"],
                            "independent course reader prevented review or changed its identity")
                    reader.stdin.write("ROLLBACK;\n")
                    reader.stdin.close()
                    require(reader.wait(timeout=5) == 0, "course shared-lock session must close cleanly")
                finally:
                    if reader.poll() is None:
                        reader.kill()
                        reader.wait(timeout=5)
            def update_review_concurrently():
                return http("POST", review_path, {"rating": 3, "comment": "concurrent update"}, token=student_token)

            def delete_reviewed_member_concurrently():
                return http("DELETE", teaching_course + f"/members/{student}", token=teacher_token, expected="61004")

            with ThreadPoolExecutor(max_workers=2) as pool:
                review_future = pool.submit(update_review_concurrently)
                deletion_future = pool.submit(delete_reviewed_member_concurrently)
                concurrent_review = review_future.result()
                deletion_future.result()
            require(concurrent_review["created_at"] == review["created_at"] and
                    concurrent_review["rating"] == 3 and
                    sql(f"SELECT review_rating FROM course_member WHERE {grade_key}") == "3" and
                    sql(f"SELECT count(*) FROM course_member WHERE {grade_key}") == "1",
                    "concurrent member deletion lost a review or its membership row")
            if cfg["DEPLOY_MODE"] == "saas":
                sql("UPDATE tenant SET enabled_modules=array_append(enabled_modules,'grade') "
                    "WHERE code='acceptance-isolation'")
                external_token = http("POST", "/api/v1/auth/login/no",
                                      {"tenant_code": "acceptance-isolation", "no": "T20260002-I",
                                       "password": cfg["BOOTSTRAP_ADMIN_PASSWORD"]})["access_token"]
                http("POST", teaching_course + "/share", token=teacher_token)
                catalog_path = teaching_path + "/courses/shared?keyword=Compact%20database%20acceptance"
                catalog = http("GET", catalog_path, token=external_token)
                require(catalog["total"] == 1 and len(catalog["list"]) == 1 and
                        catalog["list"][0]["id"] == new_id and catalog["list"][0]["chapter_count"] == 1 and
                        set(catalog["list"][0]) == {"id", "name", "description", "type", "difficulty",
                                                    "semester", "credits", "updated_at", "chapter_count"},
                        "shared directory must retain its exact projection and chapter count")
                for method, path, body in (
                    ("GET", weights_path, None), ("GET", teaching_course + "/grade-sources", None),
                    ("GET", teaching_course + "/grades", None), ("GET", teaching_course + "/outline", None),
                    ("PUT", weights_path, {"items": weights}),
                    ("POST", teaching_course + "/grades/compute", None),
                    ("PATCH", teaching_course + f"/grades/{student}", {"total": 100}),
                ):
                    http(method, path, body, token=external_token, expected="61001")
                source_item = f"tenant_id={tenant} AND code='{question_code}' AND version='{question_version}'"
                source_hash = sql(f"SELECT encode(version_hash, 'hex') FROM content_item WHERE {source_item}")
                target_tenant = sql("SELECT id FROM tenant WHERE code='acceptance-isolation'")
                target_semester = sql(f"SELECT id FROM semester WHERE tenant_id={target_tenant} ORDER BY id LIMIT 1")
                require(bool(target_semester), "clone acceptance requires a registered target-school semester")
                target_teacher = sql(f"SELECT id FROM account WHERE tenant_id={target_tenant} AND no='T20260002-I'")
                target_counts = (f"SELECT (SELECT count(*) FROM course WHERE tenant_id={target_tenant}),"
                                 f"(SELECT count(*) FROM content_item WHERE tenant_id={target_tenant})")
                before_clone = sql(target_counts)
                sql(f"UPDATE content_item SET version_hash=decode(repeat('00',32),'hex') WHERE {source_item}")
                try:
                    http("POST", teaching_course + "/clone", {"name": "Corrupt source rejection", "semester_id": target_semester},
                         token=external_token, expected="51006")
                    require(sql(target_counts) == before_clone, "rejected content version left a partial course clone")
                finally:
                    sql(f"UPDATE content_item SET version_hash=decode('{source_hash}','hex') WHERE {source_item}")
                cloned = http("POST", teaching_course + "/clone", {"name": "Independent compact clone", "semester_id": target_semester}, token=external_token)
                require(cloned["schedule"] == schedule and cloned["credits"] == 1.23456789,
                        "cross-school clone lost ordered schedule slots or credit precision")
                require(cloned["id"] != new_id and cloned["semester_id"] == target_semester and cloned["status"] == 1 and cloned["visibility"] == 1 and
                        http("GET", teaching_path + f"/courses/{cloned['id']}/grade-weights", token=external_token) == [],
                        "cross-school clone did not create an independent private course with unconfigured weights")
                require(sql(f"SELECT count(*) FROM assignment_item a JOIN assignment d ON d.tenant_id=a.tenant_id AND d.id=a.assignment_id "
                            f"JOIN content_item i ON i.tenant_id=a.tenant_id AND i.id=a.item_id "
                            f"WHERE a.tenant_id={target_tenant} AND d.course_id={cloned['id']} AND i.visibility=1 "
                            f"AND i.author_id={target_teacher} AND i.code<>'{question_code}' "
                            f"AND i.version_hash<>decode('{source_hash}','hex') AND i.body=(SELECT body FROM content_item WHERE {source_item}) "
                            f"AND i.sensitive_fields=(SELECT sensitive_fields FROM content_item WHERE {source_item})") == "1",
                        "course clone did not localize its private immutable question version")
                http("DELETE", teaching_course + "/share", token=teacher_token)
                require(http("GET", catalog_path, token=external_token)["total"] == 0,
                        "unshared course remained in the directory")
                http("POST", teaching_course + "/clone", {"name": "Revoked clone", "semester_id": target_semester}, token=external_token,
                     expected=("61001", "61003"))
                print("saas: M6 shared directory, restricted weights, cross-school clone and unshare rejection passed", flush=True)
            print(f"{cfg['DEPLOY_MODE']}: M6 HTTP enrollment, progress/draft restore, atomic weights, zero grade, audit rollback, lock and concurrent member-review retention passed", flush=True)
            http("POST", compute_path, token=teacher_token, expected="64003")
            student_inbox = http("GET", inbox_path + "?type=experiment.completed", token=student_token)["list"]
            require(any(row["link"] == f"/student/experiments/{experiment_id}" for row in student_inbox),
                    "M7 score notification did not reach the authorized student inbox")
            print(f"{cfg['DEPLOY_MODE']}: M7 HTTP grading, broker outage/outbox recovery, M6 group scores and M10 student inbox passed", flush=True)

            verify_experiment_contest(teacher_token, student_token)
        except BaseException:
            lines = log_path.read_text(encoding="utf-8", errors="replace").splitlines()
            print("\n".join(lines)[-10000:], flush=True)
            raise
