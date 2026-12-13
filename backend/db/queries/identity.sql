-- name: GetPlatformAdminByUsername :one
SELECT id, username, password_hash, name, status
FROM platform_admin
WHERE username = $1;

-- name: GetPlatformAdminByID :one
SELECT id, username, password_hash, name, status
FROM platform_admin
WHERE id = $1;

-- name: LockPlatformAdmin :one
SELECT id FROM platform_admin WHERE id = $1 FOR UPDATE;

-- name: BatchGetPlatformAdminNames :many
-- 平台操作记录(配置变更、场景审核)只存管理员编号;平台页面按一页编号一次解析姓名。
SELECT id, name
FROM platform_admin
WHERE id = ANY(sqlc.arg(ids)::bigint[]);

-- name: CreatePlatformAdminIfNotExists :exec
INSERT INTO platform_admin (id, username, password_hash, name, status)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (username) DO NOTHING;

-- name: UpdatePlatformAdminPassword :exec
UPDATE platform_admin
SET password_hash = $2
WHERE id = $1 AND status = 1;

-- name: GetTenantByCode :one
SELECT id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, enabled_modules, auth_mode, enable_activation_code, created_at, updated_at
FROM tenant
WHERE code = $1;

-- name: GetTenantByID :one
SELECT id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, enabled_modules, auth_mode, enable_activation_code, created_at, updated_at
FROM tenant
WHERE id = $1;

-- name: GetTenantForUpdate :one
SELECT id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, enabled_modules, auth_mode, enable_activation_code, created_at, updated_at
FROM tenant
WHERE id = $1
FOR UPDATE;

-- name: ListTenantsPaged :many
SELECT id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, enabled_modules, auth_mode, enable_activation_code, created_at, updated_at
FROM tenant
WHERE ($3::smallint = 0 OR status = $3)
  AND ($4::text = '' OR name ILIKE '%' || $4 || '%' OR code ILIKE '%' || $4 || '%')
ORDER BY created_at DESC, id DESC
LIMIT $1 OFFSET $2;

-- name: CountTenantsByStatus :many
-- 学校管理列表的状态分段计数:套用关键词筛选,不套用状态筛选。
SELECT status, COUNT(*)::bigint AS count
FROM tenant
WHERE (sqlc.arg(keyword)::text = '' OR name ILIKE '%' || sqlc.arg(keyword)::text || '%' OR code ILIKE '%' || sqlc.arg(keyword)::text || '%')
GROUP BY status;

-- name: ListTenants :many
SELECT id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, enabled_modules, auth_mode, enable_activation_code, created_at, updated_at
FROM tenant
ORDER BY created_at DESC, id DESC;

-- name: CreateTenant :one
INSERT INTO tenant (id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, enabled_modules, auth_mode, enable_activation_code, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, now(), now())
RETURNING id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, enabled_modules, auth_mode, enable_activation_code, created_at, updated_at;

-- name: CreateTenantProvisionOutbox :exec
INSERT INTO tenant_provision_outbox (tenant_id, trace_id, status, retry_count, last_error, created_at, lease_token, lease_until)
VALUES ($1, $2, 1, 0, NULL, now(), '', NULL);

-- name: ClaimTenantProvisionOutbox :one
WITH candidate AS MATERIALIZED (
    SELECT o.tenant_id
    FROM tenant_provision_outbox o
    WHERE o.status = 1
       OR (o.status = 4 AND (o.next_attempt_at <= statement_timestamp() OR o.retry_count >= sqlc.arg(max_attempts)::int))
       OR (o.status = 2 AND o.lease_until <= statement_timestamp())
    ORDER BY COALESCE(o.next_attempt_at, o.lease_until, o.created_at), o.tenant_id
    LIMIT 1
    FOR UPDATE SKIP LOCKED
), claim_clock AS MATERIALIZED (
    SELECT candidate.*, clock_timestamp() AS claimed_at FROM candidate
)
UPDATE tenant_provision_outbox AS outbox
SET status = CASE WHEN outbox.retry_count >= sqlc.arg(max_attempts)::int THEN 5 ELSE 2 END,
    retry_count = CASE WHEN outbox.retry_count >= sqlc.arg(max_attempts)::int THEN outbox.retry_count ELSE outbox.retry_count + 1 END,
    last_error = CASE WHEN outbox.status = 2 AND outbox.retry_count >= sqlc.arg(max_attempts)::int
        THEN COALESCE(outbox.last_error, 'provision lease expired after retry limit') ELSE outbox.last_error END,
    next_attempt_at = NULL,
    lease_token = CASE WHEN outbox.retry_count >= sqlc.arg(max_attempts)::int THEN '' ELSE sqlc.arg(lease_token)::varchar END,
    lease_until = CASE WHEN outbox.retry_count < sqlc.arg(max_attempts)::int THEN claim_clock.claimed_at + sqlc.arg(lease_ms)::bigint * interval '1 millisecond' END
FROM claim_clock
WHERE outbox.tenant_id = claim_clock.tenant_id
RETURNING outbox.tenant_id, (SELECT t.deploy_mode FROM tenant t WHERE t.id = outbox.tenant_id)::smallint AS deploy_mode,
          outbox.trace_id, outbox.status, outbox.retry_count, outbox.last_error, outbox.created_at,
          outbox.lease_token, outbox.lease_until, outbox.next_attempt_at;

-- name: MarkTenantProvisionOutboxPublished :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.tenant_id, owned.lease_until
    FROM tenant_provision_outbox AS owned
    WHERE owned.tenant_id = sqlc.arg(tenant_id) AND owned.status = 2 AND owned.lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE tenant_provision_outbox AS t
SET status = 3, last_error = NULL, lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.tenant_id = l.tenant_id AND l.lease_until > clock_timestamp()
RETURNING t.tenant_id;

-- name: MarkTenantProvisionOutboxFailed :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.tenant_id, owned.lease_until
    FROM tenant_provision_outbox AS owned
    WHERE owned.tenant_id = sqlc.arg(tenant_id) AND owned.status = 2 AND owned.lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE tenant_provision_outbox AS t
SET status = CASE WHEN t.retry_count >= sqlc.arg(max_attempts)::int THEN 5 ELSE 4 END,
    next_attempt_at = CASE WHEN t.retry_count < sqlc.arg(max_attempts)::int THEN clock_timestamp() + sqlc.arg(retry_ms)::bigint * interval '1 millisecond' END,
    last_error = sqlc.arg(last_error), lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.tenant_id = l.tenant_id AND l.lease_until > clock_timestamp()
RETURNING t.tenant_id;

-- name: UpdateTenantConfig :one
UPDATE tenant
SET logo_ref = $2, display_name = $3, enabled_modules = $4, auth_mode = $5, enable_activation_code = $6, updated_at = now()
WHERE id = $1
RETURNING id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, enabled_modules, auth_mode, enable_activation_code, created_at, updated_at;

-- name: UpdateTenantStatus :one
UPDATE tenant
SET status = $2, expire_at = $3, updated_at = now()
WHERE id = $1
RETURNING id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, enabled_modules, auth_mode, enable_activation_code, created_at, updated_at;

-- name: CreateTenantApplication :one
INSERT INTO tenant_application (id, school_name, school_type, contact_name, contact_phone_enc, contact_phone_hash, contact_email_enc, contact_email_hash, status, submitted_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now())
RETURNING id, school_name, school_type, contact_name, contact_phone_enc, contact_phone_hash, contact_email_enc, contact_email_hash, status, reject_reason, reviewed_by, tenant_id, submitted_at, reviewed_at;

-- name: HasPendingTenantApplication :one
SELECT EXISTS(
  SELECT 1 FROM tenant_application
  WHERE status = 1 AND (contact_phone_hash = $1 OR contact_email_hash = $2)
);

-- name: GetTenantApplication :one
SELECT id, school_name, school_type, contact_name, contact_phone_enc, contact_phone_hash, contact_email_enc, contact_email_hash, status, reject_reason, reviewed_by, tenant_id, submitted_at, reviewed_at
FROM tenant_application
WHERE id = $1;

-- name: ListTenantApplications :many
SELECT id, school_name, school_type, contact_name, contact_phone_enc, contact_phone_hash, contact_email_enc, contact_email_hash, status, reject_reason, reviewed_by, tenant_id, submitted_at, reviewed_at
FROM tenant_application
WHERE ($1::smallint = 0 OR status = $1)
ORDER BY submitted_at DESC, id DESC;

-- name: ApproveTenantApplication :one
UPDATE tenant_application
SET status = $2, reviewed_by = $3, tenant_id = $4, reviewed_at = now()
WHERE id = $1 AND status = 1
RETURNING id, school_name, school_type, contact_name, contact_phone_enc, contact_phone_hash, contact_email_enc, contact_email_hash, status, reject_reason, reviewed_by, tenant_id, submitted_at, reviewed_at;

-- name: RejectTenantApplication :one
UPDATE tenant_application
SET status = $2, reject_reason = $3, reviewed_by = $4, reviewed_at = now()
WHERE id = $1 AND status = 1
RETURNING id, school_name, school_type, contact_name, contact_phone_enc, contact_phone_hash, contact_email_enc, contact_email_hash, status, reject_reason, reviewed_by, tenant_id, submitted_at, reviewed_at;

-- name: LockOrganizationScope :exec
SELECT pg_advisory_xact_lock(hashtextextended('identity.organization', $1::bigint));

-- name: LockSchoolAdministrationScope :exec
SELECT pg_advisory_xact_lock(hashtextextended('identity.school_administration', $1::bigint));

-- name: CreateDepartment :one
INSERT INTO organization_unit (id, tenant_id, kind, name, code)
VALUES ($1, $2, 1, $3, $4)
ON CONFLICT (tenant_id, code) WHERE kind = 1 AND is_deleted = false DO NOTHING
RETURNING id, tenant_id, name, code, is_deleted;

-- name: ListDepartments :many
SELECT id, tenant_id, name, code, is_deleted
FROM organization_unit
WHERE tenant_id = $1 AND kind = 1 AND is_deleted = false
ORDER BY name, id;

-- name: UpdateDepartment :one
UPDATE organization_unit AS unit
SET name = $3, code = $4
WHERE unit.id = $1 AND unit.tenant_id = $2 AND unit.kind = 1 AND unit.is_deleted = false
  AND NOT EXISTS (
      SELECT 1 FROM organization_unit other
      WHERE other.tenant_id = $2 AND other.id <> $1 AND other.kind = 1 AND other.is_deleted = false AND other.code = $4
 )
RETURNING id, tenant_id, name, code, is_deleted;

-- name: SoftDeleteDepartment :execrows
UPDATE organization_unit AS unit SET is_deleted = true
WHERE unit.id = $1 AND unit.tenant_id = $2 AND unit.kind = 1 AND unit.is_deleted = false
  AND NOT EXISTS (SELECT 1 FROM organization_unit child WHERE child.tenant_id = $2 AND child.parent_id = unit.id AND child.kind = 2 AND child.is_deleted = false)
  AND NOT EXISTS (
      SELECT 1 FROM account a
      WHERE a.tenant_id = $2 AND a.org_unit_id = $1 AND a.status <> 5
 );

-- name: DepartmentExists :one
SELECT EXISTS(SELECT 1 FROM organization_unit WHERE id = $1 AND tenant_id = $2 AND kind = 1 AND is_deleted = false);

-- name: CreateMajor :one
INSERT INTO organization_unit (id, tenant_id, kind, parent_id, name)
VALUES ($1, $2, 2, $3, $4)
RETURNING id, tenant_id, parent_id AS department_id, name, is_deleted;

-- name: ListMajors :many
SELECT id, tenant_id, parent_id AS department_id, name, is_deleted
FROM organization_unit
WHERE tenant_id = sqlc.arg(tenant_id) AND kind = 2 AND is_deleted = false AND (sqlc.arg(department_id)::bigint = 0 OR parent_id = sqlc.arg(department_id))
ORDER BY name, id;

-- name: MajorExists :one
SELECT EXISTS(SELECT 1 FROM organization_unit WHERE id = $1 AND tenant_id = $2 AND kind = 2 AND is_deleted = false);

-- name: UpdateMajor :one
UPDATE organization_unit
SET parent_id = $3, name = $4
WHERE id = $1 AND tenant_id = $2 AND kind = 2 AND is_deleted = false
RETURNING id, tenant_id, parent_id AS department_id, name, is_deleted;

-- name: SoftDeleteMajor :execrows
UPDATE organization_unit AS unit SET is_deleted = true
WHERE unit.id = $1 AND unit.tenant_id = $2 AND unit.kind = 2 AND unit.is_deleted = false
  AND NOT EXISTS (SELECT 1 FROM organization_unit child WHERE child.tenant_id = $2 AND child.parent_id = unit.id AND child.kind = 3 AND child.is_deleted = false);

-- name: CreateClass :one
INSERT INTO organization_unit (id, tenant_id, kind, parent_id, name, enrollment_year, status)
VALUES ($1, $2, 3, $3, $4, $5, $6)
RETURNING id, tenant_id, parent_id AS major_id, name, enrollment_year, status, is_deleted;

-- name: ListClasses :many
SELECT id, tenant_id, parent_id AS major_id, name, enrollment_year, status, is_deleted
FROM organization_unit
WHERE tenant_id = sqlc.arg(tenant_id) AND kind = 3 AND is_deleted = false AND (sqlc.arg(major_id)::bigint = 0 OR parent_id = sqlc.arg(major_id))
ORDER BY enrollment_year DESC, name, id;

-- name: ClassExists :one
SELECT EXISTS(SELECT 1 FROM organization_unit WHERE id = $1 AND tenant_id = $2 AND kind = 3 AND is_deleted = false);

-- name: UpdateClass :one
UPDATE organization_unit
SET parent_id = $3, name = $4, enrollment_year = $5, status = $6
WHERE id = $1 AND tenant_id = $2 AND kind = 3 AND is_deleted = false
RETURNING id, tenant_id, parent_id AS major_id, name, enrollment_year, status, is_deleted;

-- name: SoftDeleteClass :execrows
UPDATE organization_unit AS unit SET is_deleted = true
WHERE unit.id = $1 AND unit.tenant_id = $2 AND unit.kind = 3 AND unit.is_deleted = false
  AND NOT EXISTS (
      SELECT 1 FROM account a
      WHERE a.tenant_id = $2 AND a.org_unit_id = $1 AND a.status <> 5
 );

-- name: ArchiveClassesByEnrollmentYear :exec
UPDATE organization_unit
SET status = 2
WHERE tenant_id = $1 AND kind = 3 AND enrollment_year = $2 AND is_deleted = false;

-- name: ArchiveStudentAccountsByEnrollmentYear :exec
UPDATE account AS account
SET status = 4
FROM organization_unit AS class
WHERE class.tenant_id = account.tenant_id
  AND class.id = account.org_unit_id
  AND class.kind = 3
  AND class.enrollment_year = $2
  AND class.is_deleted = false
  AND account.tenant_id = $1
  AND account.base_identity = 1
  AND account.status = 2;

-- name: RevokeStudentSessionsByEnrollmentYear :exec
UPDATE auth_session
SET status = 2
FROM account
JOIN organization_unit AS class ON class.tenant_id = account.tenant_id
  AND class.id = account.org_unit_id AND class.kind = 3 AND class.is_deleted = false
WHERE auth_session.account_id = account.id
  AND auth_session.tenant_id = account.tenant_id
  AND auth_session.tenant_id = $1
  AND class.enrollment_year = $2
  AND account.base_identity = 1
  AND account.status = 4
  AND auth_session.status = 1;

-- name: PromoteClasses :execrows
UPDATE organization_unit
SET name = regexp_replace(name, enrollment_year::text, (sqlc.arg(target_year)::smallint)::text, 'g'),
    enrollment_year = sqlc.arg(target_year)::smallint
WHERE tenant_id = sqlc.arg(tenant_id)
  AND id = ANY(sqlc.arg(class_ids)::bigint[])
  AND kind = 3
  AND status = 1
  AND enrollment_year < sqlc.arg(target_year)::smallint
  AND is_deleted = false;

-- name: CreateAccount :one
WITH created AS (
    INSERT INTO account AS a (id,tenant_id,phone_enc,phone_hash,password_hash,name,base_identity,status,must_change_pwd,activated_at,is_school_admin,no,org_unit_id,title)
    VALUES (sqlc.arg(id),sqlc.arg(tenant_id),sqlc.arg(phone_enc),sqlc.arg(phone_hash),sqlc.narg(password_hash),sqlc.arg(name),sqlc.arg(base_identity),sqlc.arg(status),sqlc.arg(must_change_pwd),sqlc.narg(activated_at),sqlc.arg(is_school_admin),sqlc.narg(no),sqlc.narg(org_id),sqlc.narg(title))
    RETURNING a.*
)
SELECT a.id, a.tenant_id, a.phone_enc, a.phone_hash, a.password_hash, a.name, a.base_identity, a.status,
       a.must_change_pwd, a.pwd_failed_count, a.locked_until, a.activated_at, a.created_at,
       a.no, COALESCE(a.org_unit_id, 0)::bigint AS org_id, class.enrollment_year, a.title,
       (CASE WHEN a.is_school_admin THEN ARRAY[2,3]::smallint[] WHEN a.base_identity = 2 THEN ARRAY[3]::smallint[] ELSE ARRAY[4]::smallint[] END)::smallint[] AS roles
FROM created a
LEFT JOIN organization_unit AS class ON class.tenant_id = a.tenant_id AND class.id = a.org_unit_id AND class.kind = 3;

-- name: SetSchoolAdmin :exec
UPDATE account SET is_school_admin = sqlc.arg(is_school_admin)
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id) AND status <> 5;



-- name: CountActiveSchoolAdmins :one
SELECT COUNT(*) FROM account WHERE tenant_id = $1 AND is_school_admin AND status = 2;

-- name: LockAccount :one
SELECT id FROM account
WHERE tenant_id = $1 AND id = $2 AND status <> 5
FOR UPDATE;

-- name: GetAccountByID :one
SELECT a.id, a.tenant_id, a.phone_enc, a.phone_hash, a.password_hash, a.name, a.base_identity, a.status,
       a.must_change_pwd, a.pwd_failed_count, a.locked_until, a.activated_at, a.created_at,
       a.no, COALESCE(a.org_unit_id, 0)::bigint AS org_id, class.enrollment_year, a.title,
       (CASE WHEN a.is_school_admin THEN ARRAY[2,3]::smallint[] WHEN a.base_identity = 2 THEN ARRAY[3]::smallint[] ELSE ARRAY[4]::smallint[] END)::smallint[] AS roles
FROM account a
LEFT JOIN organization_unit AS class ON class.tenant_id = a.tenant_id AND class.id = a.org_unit_id AND class.kind = 3
WHERE a.id = $1 AND a.tenant_id = $2 AND a.status <> 5;

-- name: BatchGetAccounts :many
SELECT a.id, a.tenant_id, a.phone_enc, a.phone_hash, a.password_hash, a.name, a.base_identity, a.status,
       a.must_change_pwd, a.pwd_failed_count, a.locked_until, a.activated_at, a.created_at,
       a.no, COALESCE(a.org_unit_id, 0)::bigint AS org_id, class.enrollment_year, a.title,
       (CASE WHEN a.is_school_admin THEN ARRAY[2,3]::smallint[] WHEN a.base_identity = 2 THEN ARRAY[3]::smallint[] ELSE ARRAY[4]::smallint[] END)::smallint[] AS roles
FROM account a
LEFT JOIN organization_unit AS class ON class.tenant_id = a.tenant_id AND class.id = a.org_unit_id AND class.kind = 3
WHERE a.id = ANY(sqlc.arg(account_ids)::bigint[]) AND a.tenant_id = sqlc.arg(tenant_id) AND a.status <> 5;

-- name: PlatformAccountNames :many
SELECT id, name FROM account
WHERE id = ANY(sqlc.arg(account_ids)::bigint[]) AND status <> 5;

-- name: ListAccountsByPhoneHashPrivileged :many
SELECT a.id, a.tenant_id, a.phone_enc, a.phone_hash, a.password_hash, a.name, a.base_identity, a.status,
       a.must_change_pwd, a.pwd_failed_count, a.locked_until, a.activated_at, a.created_at,
       t.code AS tenant_code, t.name AS tenant_name
FROM account a
JOIN tenant t ON t.id = a.tenant_id
WHERE a.phone_hash = $1 AND a.status <> 5
ORDER BY t.name, a.id;

-- name: GetAccountByPhoneHash :one
SELECT a.id, a.tenant_id, a.phone_enc, a.phone_hash, a.password_hash, a.name, a.base_identity, a.status,
       a.must_change_pwd, a.pwd_failed_count, a.locked_until, a.activated_at, a.created_at,
       a.no, COALESCE(a.org_unit_id, 0)::bigint AS org_id, class.enrollment_year, a.title,
       (CASE WHEN a.is_school_admin THEN ARRAY[2,3]::smallint[] WHEN a.base_identity = 2 THEN ARRAY[3]::smallint[] ELSE ARRAY[4]::smallint[] END)::smallint[] AS roles
FROM account a
LEFT JOIN organization_unit AS class ON class.tenant_id = a.tenant_id AND class.id = a.org_unit_id AND class.kind = 3
WHERE a.tenant_id = $1 AND a.phone_hash = $2 AND a.status <> 5;

-- name: GetAccountByNo :one
SELECT a.id, a.tenant_id, a.phone_enc, a.phone_hash, a.password_hash, a.name, a.base_identity, a.status,
       a.must_change_pwd, a.pwd_failed_count, a.locked_until, a.activated_at, a.created_at,
       a.no, COALESCE(a.org_unit_id, 0)::bigint AS org_id, class.enrollment_year, a.title,
       (CASE WHEN a.is_school_admin THEN ARRAY[2,3]::smallint[] WHEN a.base_identity = 2 THEN ARRAY[3]::smallint[] ELSE ARRAY[4]::smallint[] END)::smallint[] AS roles
FROM account a
LEFT JOIN organization_unit AS class ON class.tenant_id = a.tenant_id AND class.id = a.org_unit_id AND class.kind = 3
WHERE a.no = $1 AND a.tenant_id = $2 AND a.status <> 5;

-- name: ListAccounts :many
SELECT a.id, a.tenant_id, a.phone_enc, a.phone_hash, a.password_hash, a.name, a.base_identity, a.status,
       a.must_change_pwd, a.pwd_failed_count, a.locked_until, a.activated_at, a.created_at,
       a.no, COALESCE(a.org_unit_id, 0)::bigint AS org_id, class.enrollment_year, a.title,
       (CASE WHEN a.is_school_admin THEN ARRAY[2,3]::smallint[] WHEN a.base_identity = 2 THEN ARRAY[3]::smallint[] ELSE ARRAY[4]::smallint[] END)::smallint[] AS roles
FROM account a
LEFT JOIN organization_unit AS class ON class.tenant_id = a.tenant_id AND class.id = a.org_unit_id AND class.kind = 3
WHERE a.tenant_id = $8 AND a.status <> 5
  AND ($1::smallint = 0 OR a.status = $1)
  AND ($2::smallint = 0 OR a.base_identity = $2)
  AND ($3::bigint = 0 OR a.org_unit_id = $3)
  AND ($4::text = '' OR a.name ILIKE '%' || $4 || '%' OR a.no ILIKE '%' || $4 || '%'
       OR (COALESCE(octet_length($7::bytea), 0) = 32 AND a.phone_hash = $7))
ORDER BY a.created_at DESC, a.id DESC
LIMIT $5 OFFSET $6;

-- name: CountAccountsByStatus :many
-- 账号管理列表的状态分段计数:套用身份、班级与关键词筛选,不套用状态筛选;口径同 ListAccounts(未删除)。
SELECT a.status, COUNT(*)::bigint AS count
FROM account a
WHERE a.tenant_id = sqlc.arg(tenant_id) AND a.status <> 5
  AND (sqlc.arg(base_identity)::smallint = 0 OR a.base_identity = sqlc.arg(base_identity)::smallint)
  AND (sqlc.arg(class_id)::bigint = 0 OR a.org_unit_id = sqlc.arg(class_id)::bigint)
  AND (sqlc.arg(keyword)::text = '' OR a.name ILIKE '%' || sqlc.arg(keyword)::text || '%' OR a.no ILIKE '%' || sqlc.arg(keyword)::text || '%'
       OR (COALESCE(octet_length(sqlc.arg(phone_hash)::bytea), 0) = 32 AND a.phone_hash = sqlc.arg(phone_hash)::bytea))
GROUP BY a.status;

-- name: ListClassStudents :many
-- 按账号班级外键取在校学生摘要，供 M6 按班级批量选课。
-- 只回在用学生:停用/归档/注销账号不该被加进新课程。
SELECT a.id, a.tenant_id, a.name, a.base_identity, a.status, a.no
FROM account a
WHERE a.tenant_id = $1
  AND a.org_unit_id = $2
  AND a.base_identity = 1
  AND a.status = 2
  AND a.status <> 5
ORDER BY a.no, a.id
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountClassStudents :one
SELECT count(*)
FROM account a
WHERE a.tenant_id = $1
  AND a.org_unit_id = $2
  AND a.base_identity = 1
  AND a.status = 2
  AND a.status <> 5;

-- name: UpdateAccountStatus :one
UPDATE account
SET status = $3
WHERE id = $1 AND tenant_id = $2 AND status <> 5
RETURNING id, tenant_id, phone_enc, phone_hash, password_hash, name, base_identity, status, must_change_pwd, pwd_failed_count, locked_until, activated_at, created_at;

-- name: UpdateAccountEditable :exec
UPDATE account SET name = sqlc.arg(name),
    org_unit_id = sqlc.arg(org_id)::bigint,
    title = CASE WHEN base_identity = 2 THEN sqlc.narg(title)::text ELSE NULL END
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) AND status <> 5;



-- name: UpdateAccountPassword :one
UPDATE account
SET password_hash = $3, must_change_pwd = $4, status = $5, activated_at = $6, pwd_failed_count = 0, locked_until = NULL
WHERE id = $1 AND tenant_id = $2 AND status <> 5 AND status IN (1, 2)
RETURNING id, tenant_id, phone_enc, phone_hash, password_hash, name, base_identity, status, must_change_pwd, pwd_failed_count, locked_until, activated_at, created_at;

-- name: ActivateSSOAccount :one
UPDATE account
SET status = 2, activated_at = COALESCE(activated_at, now())
WHERE id = $1 AND tenant_id = $2 AND status = 1
RETURNING id, tenant_id, phone_enc, phone_hash, password_hash, name, base_identity, status, must_change_pwd, pwd_failed_count, locked_until, activated_at, created_at;

-- name: UpdateAccountPhone :exec
UPDATE account
SET phone_enc = $3, phone_hash = $4
WHERE id = $1 AND tenant_id = $2 AND status <> 5;

-- name: RecordPasswordFailure :one
UPDATE account
SET pwd_failed_count = LEAST(pwd_failed_count::integer + 1, sqlc.arg(max_failures)::smallint)::smallint,
    locked_until = CASE WHEN pwd_failed_count::integer + 1 >= sqlc.arg(max_failures)::smallint
                        THEN sqlc.narg(lock_until)::timestamptz ELSE locked_until END
WHERE id = sqlc.arg(account_id)::bigint AND tenant_id = sqlc.arg(tenant_id)::bigint AND status <> 5
RETURNING id, tenant_id, phone_enc, phone_hash, password_hash, name, base_identity, status, must_change_pwd, pwd_failed_count, locked_until, activated_at, created_at;

-- name: ClearPasswordFailure :exec
UPDATE account SET pwd_failed_count = 0, locked_until = NULL
WHERE id = $1 AND tenant_id = $2;

-- name: RevokeAccountSessions :exec
UPDATE auth_session SET status = 2
WHERE tenant_id = $1 AND account_id = $2 AND status = 1;

-- name: RevokeOtherAccountSessions :exec
UPDATE auth_session SET status = 2
WHERE tenant_id = $1 AND account_id = $2 AND id <> $3 AND status = 1;

-- name: CreateAuthSession :one
INSERT INTO auth_session (id, tenant_id, account_id, login_id, refresh_token_hash, device_info, ip, status, expire_at, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now())
RETURNING id, tenant_id, account_id, login_id, refresh_token_hash, device_info, ip, status, expire_at, created_at;

-- name: GetAuthSessionByRefreshHashPrivileged :one
SELECT id, tenant_id, account_id, login_id, refresh_token_hash, device_info, ip, status, expire_at, created_at
FROM auth_session
WHERE refresh_token_hash = $1;

-- name: GetAuthSessionByID :one
SELECT id, tenant_id, account_id, login_id, refresh_token_hash, device_info, ip, status, expire_at, created_at
FROM auth_session
WHERE tenant_id = $1 AND id = $2;

-- name: GetActiveAuthSessionByLogin :one
SELECT id, tenant_id, account_id, login_id, refresh_token_hash, device_info, ip, status, expire_at, created_at
FROM auth_session
WHERE tenant_id = $1 AND account_id = $2 AND login_id = $3 AND status = 1;

-- name: ListAuthSessionsByAccount :many
SELECT id, tenant_id, account_id, login_id, refresh_token_hash, device_info, ip, status, expire_at, created_at
FROM auth_session
WHERE tenant_id = $1 AND account_id = $2
ORDER BY created_at DESC, id DESC;

-- name: RevokeAuthSessionByID :execrows
UPDATE auth_session SET status = 2
WHERE tenant_id = $1 AND id = $2 AND status = 1;

-- name: RevokePlatformSessions :exec
UPDATE platform_auth_session SET status = 2
WHERE platform_admin_id = $1 AND status = 1;

-- name: RevokeOtherPlatformSessions :exec
UPDATE platform_auth_session SET status = 2
WHERE platform_admin_id = $1 AND id <> $2 AND status = 1;

-- name: CreatePlatformAuthSession :one
INSERT INTO platform_auth_session (id, platform_admin_id, refresh_token_hash, device_info, ip, status, expire_at, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, now())
RETURNING id, platform_admin_id, refresh_token_hash, device_info, ip, status, expire_at, created_at;

-- name: GetPlatformAuthSessionByRefreshHash :one
SELECT id, platform_admin_id, refresh_token_hash, device_info, ip, status, expire_at, created_at
FROM platform_auth_session
WHERE refresh_token_hash = $1;

-- name: GetPlatformAuthSessionByID :one
SELECT id, platform_admin_id, refresh_token_hash, device_info, ip, status, expire_at, created_at
FROM platform_auth_session
WHERE id = $1;

-- name: ListPlatformAuthSessionsByAdmin :many
SELECT id, platform_admin_id, refresh_token_hash, device_info, ip, status, expire_at, created_at
FROM platform_auth_session
WHERE platform_admin_id = $1
ORDER BY created_at DESC, id DESC;

-- name: RevokePlatformAuthSessionByID :execrows
UPDATE platform_auth_session SET status = 2
WHERE id = $1 AND status = 1;

-- name: CreateSMSCode :one
INSERT INTO sms_code (tenant_id, phone_hash, code_hash, scene, expire_at, verify_attempts)
VALUES ($1, $2, $3, $4, $5, 0)
ON CONFLICT (tenant_id, phone_hash, scene) DO UPDATE
SET code_hash = EXCLUDED.code_hash,
    expire_at = EXCLUDED.expire_at,
    verify_attempts = 0
RETURNING tenant_id, phone_hash, code_hash, scene, expire_at, verify_attempts;

-- name: GetSMSCode :one
SELECT tenant_id, phone_hash, code_hash, scene, expire_at, verify_attempts
FROM sms_code
WHERE tenant_id = $1 AND phone_hash = $2 AND scene = $3
FOR UPDATE;

-- name: ConsumeSMSCode :execrows
DELETE FROM sms_code
WHERE tenant_id = $1 AND phone_hash = $2 AND scene = $3;

-- name: IncrementSMSVerifyAttempts :exec
UPDATE sms_code SET verify_attempts = verify_attempts + 1
WHERE tenant_id = $1 AND phone_hash = $2 AND scene = $3;

-- name: DeleteExpiredSMSCodes :execrows
WITH expired AS (
    SELECT tenant_id, phone_hash, scene
    FROM sms_code
    WHERE expire_at <= now()
    ORDER BY expire_at
    LIMIT $1
)
DELETE FROM sms_code AS code
USING expired
WHERE code.tenant_id = expired.tenant_id
  AND code.phone_hash = expired.phone_hash
  AND code.scene = expired.scene;

-- name: CreateActivationCode :one
INSERT INTO activation_code (tenant_id, account_id, code_hash, expire_at)
VALUES ($1, $2, $3, $4)
RETURNING tenant_id, account_id, code_hash, expire_at;

-- name: GetActivationCodeByHashPrivileged :one
SELECT tenant_id, account_id, code_hash, expire_at
FROM activation_code
WHERE code_hash = $1;

-- name: ConsumeActivationCode :execrows
DELETE FROM activation_code
WHERE tenant_id = $1 AND account_id = $2 AND code_hash = $3 AND expire_at > now();

-- name: DeleteActivationCodesForAccount :exec
DELETE FROM activation_code
WHERE tenant_id = $1 AND account_id = $2;

-- name: DeleteExpiredActivationCodes :execrows
WITH expired AS (
    SELECT code_hash
    FROM activation_code
    WHERE expire_at <= now()
    ORDER BY expire_at
    LIMIT $1
)
DELETE FROM activation_code AS code
USING expired
WHERE code.code_hash = expired.code_hash;

-- name: UpsertSSOConfig :one
INSERT INTO sso_config (tenant_id, type, config, match_field, enabled)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (tenant_id, type) DO UPDATE
SET config = EXCLUDED.config, match_field = EXCLUDED.match_field, enabled = EXCLUDED.enabled
RETURNING tenant_id, type, config, match_field, enabled;

-- name: GetSSOConfig :one
SELECT tenant_id, type, config, match_field, enabled
FROM sso_config
WHERE tenant_id = $1 AND type = $2;

-- name: ListSSOConfigs :many
SELECT tenant_id, type, config, match_field, enabled
FROM sso_config
WHERE tenant_id = $1
ORDER BY type;

-- name: CreateImportPreview :one
INSERT INTO import_batch (id, tenant_id, operator_id, target_type, file_name, rows, result, expire_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING id, tenant_id, operator_id, target_type, file_name, rows, result AS preview_result,
       (CASE WHEN submitted_at IS NULL THEN 1 ELSE 2 END)::smallint AS status, expire_at;

-- name: GetImportPreview :one
SELECT id, tenant_id, operator_id, target_type, file_name, rows, result AS preview_result,
       (CASE WHEN submitted_at IS NULL THEN 1 ELSE 2 END)::smallint AS status, expire_at
FROM import_batch
WHERE id = $1 AND tenant_id = $2 AND operator_id = $3
FOR UPDATE;

-- name: ListPendingImportPreviews :many
SELECT id, target_type, file_name, result AS preview_result, expire_at
FROM import_batch
WHERE tenant_id = $1 AND operator_id = $2 AND target_type = $3 AND submitted_at IS NULL AND expire_at > now()
ORDER BY created_at DESC, id DESC
LIMIT $4 OFFSET $5;

-- name: CountPendingImportPreviews :one
SELECT COUNT(*)::bigint FROM import_batch
WHERE tenant_id = $1 AND operator_id = $2 AND target_type = $3 AND submitted_at IS NULL AND expire_at > now();

-- name: DiscardImportPreview :execrows
DELETE FROM import_batch WHERE id = $1 AND tenant_id = $2 AND operator_id = $3 AND submitted_at IS NULL;

-- name: CompleteImportBatch :one
UPDATE import_batch SET submitted_at = now(), rows = NULL, result = $4
WHERE id = $1 AND tenant_id = $2 AND operator_id = $3 AND submitted_at IS NULL AND expire_at > now()
RETURNING id, tenant_id, operator_id, target_type, file_name,
       jsonb_array_length(result)::int AS total,
       (SELECT count(*)::int FROM jsonb_array_elements(result) AS row WHERE COALESCE(row->>'error', '') = '') AS success,
       (SELECT count(*)::int FROM jsonb_array_elements(result) AS row WHERE COALESCE(row->>'error', '') <> '') AS failed,
       submitted_at AS created_at;

-- name: ListImportBatches :many
SELECT id, tenant_id, operator_id, target_type, file_name,
       jsonb_array_length(result)::int AS total,
       (SELECT count(*)::int FROM jsonb_array_elements(result) AS row WHERE COALESCE(row->>'error', '') = '') AS success,
       (SELECT count(*)::int FROM jsonb_array_elements(result) AS row WHERE COALESCE(row->>'error', '') <> '') AS failed,
       submitted_at AS created_at
FROM import_batch
WHERE tenant_id = $1 AND submitted_at IS NOT NULL
ORDER BY submitted_at DESC, id DESC;

-- name: CreateAuditLog :exec
INSERT INTO audit_log (id, tenant_id, actor_id, actor_role, action, target_type, target_id, detail, ip, trace_id, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, now());

-- name: QueryAuditLogs :many
SELECT id, tenant_id, actor_id, actor_role, action, target_type, target_id, detail, ip, trace_id, created_at
FROM audit_log
WHERE (sqlc.arg(all_tenants)::boolean OR tenant_id = sqlc.arg(tenant_id)::bigint)
  AND (sqlc.arg(actor_id)::bigint = 0 OR actor_id = sqlc.arg(actor_id)::bigint)
  AND (sqlc.arg(action)::text = '' OR action = sqlc.arg(action)::text)
  AND (sqlc.arg(target_type)::text = '' OR target_type = sqlc.arg(target_type)::text)
  AND (sqlc.narg(from_at)::timestamptz IS NULL OR created_at >= sqlc.narg(from_at)::timestamptz)
  AND (sqlc.narg(to_at)::timestamptz IS NULL OR created_at <= sqlc.narg(to_at)::timestamptz)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: QueryAuditActionFacets :many
-- 动作下拉的分组计数:套用学校、操作人、对象类型与时间范围,不套用动作筛选(接口总览「分段计数」)。
SELECT action, COUNT(*)::bigint AS count
FROM audit_log
WHERE (sqlc.arg(all_tenants)::boolean OR tenant_id = sqlc.arg(tenant_id)::bigint)
  AND (sqlc.arg(actor_id)::bigint = 0 OR actor_id = sqlc.arg(actor_id)::bigint)
  AND (sqlc.arg(target_type)::text = '' OR target_type = sqlc.arg(target_type)::text)
  AND (sqlc.narg(from_at)::timestamptz IS NULL OR created_at >= sqlc.narg(from_at)::timestamptz)
  AND (sqlc.narg(to_at)::timestamptz IS NULL OR created_at <= sqlc.narg(to_at)::timestamptz)
GROUP BY action
ORDER BY action;

-- name: PlatformStats :one
SELECT
  (SELECT COUNT(*) FROM tenant) AS tenant_count,
  (SELECT COUNT(*) FROM account) AS account_count,
  (SELECT COUNT(*) FROM account WHERE base_identity = 2) AS teacher_count,
  (SELECT COUNT(*) FROM account WHERE base_identity = 1) AS student_count,
  (SELECT COUNT(*) FROM account WHERE is_school_admin) AS school_admin_count,
  (SELECT COUNT(*) FROM platform_admin WHERE status = 1) AS platform_admin_count,
  (SELECT COUNT(*) FROM account WHERE status = 2) AS active_account_count,
  (SELECT COUNT(*) FROM tenant WHERE status = 1) AS active_tenant_count,
  (SELECT COUNT(*) FROM tenant_application WHERE status = 1) AS pending_apply_count,
  (SELECT COUNT(*) FROM account WHERE status = 3) AS disabled_account_count;

-- name: TenantStats :one
SELECT
  COUNT(*) AS account_count,
  COUNT(*) FILTER (WHERE base_identity = 2) AS teacher_count,
  COUNT(*) FILTER (WHERE base_identity = 1) AS student_count,
  COUNT(*) FILTER (WHERE status = 2) AS active_account_count,
  COUNT(*) FILTER (WHERE status = 3) AS disabled_account_count
FROM account
WHERE tenant_id = $1;

-- name: CountLoginFailures :one
SELECT count(*)::bigint FROM audit_log WHERE tenant_id=$1 AND action='auth.login.failed' AND created_at BETWEEN $2 AND $3;

-- name: ListAlertRecipients :many
SELECT a.id FROM account a WHERE a.tenant_id=$1 AND a.status=2 AND a.status <> 5
AND a.is_school_admin
ORDER BY a.id;
