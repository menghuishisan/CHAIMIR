-- name: GetPlatformAdminByUsername :one
SELECT id, username, password_hash, name, status, created_at, updated_at
FROM platform_admin
WHERE username = $1;

-- name: GetPlatformAdminByID :one
SELECT id, username, password_hash, name, status, created_at, updated_at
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
INSERT INTO platform_admin (id, username, password_hash, name, status, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, now(), now())
ON CONFLICT (username) DO NOTHING;

-- name: UpdatePlatformAdminPassword :exec
UPDATE platform_admin
SET password_hash = $2, updated_at = now()
WHERE id = $1 AND status = 1;

-- name: GetTenantByCode :one
SELECT id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, feature_flags, auth_mode, enable_activation_code, created_at, updated_at
FROM tenant
WHERE code = $1;

-- name: GetTenantByID :one
SELECT id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, feature_flags, auth_mode, enable_activation_code, created_at, updated_at
FROM tenant
WHERE id = $1;

-- name: GetTenantForUpdate :one
SELECT id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, feature_flags, auth_mode, enable_activation_code, created_at, updated_at
FROM tenant
WHERE id = $1
FOR UPDATE;

-- name: ListTenantsPaged :many
SELECT id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, feature_flags, auth_mode, enable_activation_code, created_at, updated_at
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
SELECT id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, feature_flags, auth_mode, enable_activation_code, created_at, updated_at
FROM tenant
ORDER BY created_at DESC, id DESC;

-- name: CreateTenant :one
INSERT INTO tenant (id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, feature_flags, auth_mode, enable_activation_code, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, now(), now())
RETURNING id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, feature_flags, auth_mode, enable_activation_code, created_at, updated_at;

-- name: CreateTenantProvisionOutbox :exec
INSERT INTO tenant_provision_outbox (id, tenant_id, deploy_mode, trace_id, provisioned_at, status, retry_count, last_error, created_at, updated_at, lease_token, lease_until)
VALUES ($1, $2, $3, $4, $5, 1, 0, NULL, now(), now(), '', NULL);

-- name: ClaimTenantProvisionOutbox :one
WITH candidate AS MATERIALIZED (
    SELECT o.id
    FROM tenant_provision_outbox o
    WHERE o.status = 1
       OR (o.status = 4 AND (o.next_attempt_at <= statement_timestamp() OR o.retry_count >= sqlc.arg(max_attempts)::int))
       OR (o.status = 2 AND o.lease_until <= statement_timestamp())
    ORDER BY COALESCE(o.next_attempt_at, o.lease_until, o.created_at), o.id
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
    updated_at = claim_clock.claimed_at,
    lease_token = CASE WHEN outbox.retry_count >= sqlc.arg(max_attempts)::int THEN '' ELSE sqlc.arg(lease_token)::varchar END,
    lease_until = CASE WHEN outbox.retry_count < sqlc.arg(max_attempts)::int THEN claim_clock.claimed_at + sqlc.arg(lease_ms)::bigint * interval '1 millisecond' END
FROM claim_clock
WHERE outbox.id = claim_clock.id
RETURNING outbox.*;

-- name: MarkTenantProvisionOutboxPublished :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM tenant_provision_outbox AS owned
    WHERE owned.id = sqlc.arg(id) AND owned.status = 2 AND owned.lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE tenant_provision_outbox AS t
SET status = 3, last_error = NULL, updated_at = clock_timestamp(), lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp()
RETURNING t.id;

-- name: MarkTenantProvisionOutboxFailed :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM tenant_provision_outbox AS owned
    WHERE owned.id = sqlc.arg(id) AND owned.status = 2 AND owned.lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE tenant_provision_outbox AS t
SET status = CASE WHEN t.retry_count >= sqlc.arg(max_attempts)::int THEN 5 ELSE 4 END,
    next_attempt_at = CASE WHEN t.retry_count < sqlc.arg(max_attempts)::int THEN clock_timestamp() + sqlc.arg(retry_ms)::bigint * interval '1 millisecond' END,
    last_error = sqlc.arg(last_error), updated_at = clock_timestamp(), lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp()
RETURNING t.id;

-- name: UpdateTenantConfig :one
UPDATE tenant
SET logo_ref = $2, display_name = $3, feature_flags = $4, auth_mode = $5, enable_activation_code = $6, updated_at = now()
WHERE id = $1
RETURNING id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, feature_flags, auth_mode, enable_activation_code, created_at, updated_at;

-- name: UpdateTenantStatus :one
UPDATE tenant
SET status = $2, expire_at = $3, updated_at = now()
WHERE id = $1
RETURNING id, code, name, type, status, deploy_mode, expire_at, logo_ref, display_name, feature_flags, auth_mode, enable_activation_code, created_at, updated_at;

-- name: CreateTenantApplication :one
INSERT INTO tenant_application (id, school_name, school_type, contact_name, contact_phone, contact_email, status, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, now(), now())
RETURNING id, school_name, school_type, contact_name, contact_phone, contact_email, status, reject_reason, reviewed_by, tenant_id, created_at, updated_at;

-- name: HasPendingTenantApplication :one
SELECT EXISTS(
  SELECT 1 FROM tenant_application
  WHERE status = 1 AND (contact_phone = $1 OR lower(contact_email) = lower($2))
);

-- name: GetTenantApplication :one
SELECT id, school_name, school_type, contact_name, contact_phone, contact_email, status, reject_reason, reviewed_by, tenant_id, created_at, updated_at
FROM tenant_application
WHERE id = $1;

-- name: ListTenantApplications :many
SELECT id, school_name, school_type, contact_name, contact_phone, contact_email, status, reject_reason, reviewed_by, tenant_id, created_at, updated_at
FROM tenant_application
WHERE ($1::smallint = 0 OR status = $1)
ORDER BY created_at DESC, id DESC;

-- name: ApproveTenantApplication :one
UPDATE tenant_application
SET status = $2, reviewed_by = $3, tenant_id = $4, updated_at = now()
WHERE id = $1 AND status = 1
RETURNING id, school_name, school_type, contact_name, contact_phone, contact_email, status, reject_reason, reviewed_by, tenant_id, created_at, updated_at;

-- name: RejectTenantApplication :one
UPDATE tenant_application
SET status = $2, reject_reason = $3, reviewed_by = $4, updated_at = now()
WHERE id = $1 AND status = 1
RETURNING id, school_name, school_type, contact_name, contact_phone, contact_email, status, reject_reason, reviewed_by, tenant_id, created_at, updated_at;

-- name: LockOrganizationScope :exec
SELECT pg_advisory_xact_lock(hashtextextended('identity.organization', $1::bigint));

-- name: LockSchoolAdministrationScope :exec
SELECT pg_advisory_xact_lock(hashtextextended('identity.school_administration', $1::bigint));

-- name: CreateDepartment :one
INSERT INTO department (id, tenant_id, name, code)
VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id, code) WHERE deleted_at IS NULL DO NOTHING
RETURNING id, tenant_id, name, code, deleted_at;

-- name: ListDepartments :many
SELECT id, tenant_id, name, code, deleted_at
FROM department
WHERE tenant_id = $1 AND deleted_at IS NULL
ORDER BY name, id;

-- name: UpdateDepartment :one
UPDATE department
SET name = $3, code = $4
WHERE department.id = $1 AND department.tenant_id = $2 AND department.deleted_at IS NULL
  AND NOT EXISTS (
      SELECT 1 FROM department other
      WHERE other.tenant_id = $2 AND other.id <> $1 AND other.deleted_at IS NULL AND other.code = $4
  )
RETURNING department.id, department.tenant_id, department.name, department.code, department.deleted_at;

-- name: SoftDeleteDepartment :execrows
UPDATE department SET deleted_at = now()
WHERE department.id = $1 AND department.tenant_id = $2 AND department.deleted_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM major WHERE tenant_id = $2 AND department_id = $1 AND deleted_at IS NULL)
  AND NOT EXISTS (
      SELECT 1 FROM account_profile p JOIN account a ON a.id = p.account_id AND a.tenant_id = p.tenant_id
      WHERE p.tenant_id = $2 AND p.org_id = $1 AND a.base_identity = 2 AND a.deleted_at IS NULL
  );

-- name: DepartmentExists :one
SELECT EXISTS(SELECT 1 FROM department WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL);

-- name: CreateMajor :one
INSERT INTO major (id, tenant_id, department_id, name)
VALUES ($1, $2, $3, $4)
RETURNING id, tenant_id, department_id, name, deleted_at;

-- name: ListMajors :many
SELECT id, tenant_id, department_id, name, deleted_at
FROM major
WHERE tenant_id = sqlc.arg(tenant_id) AND deleted_at IS NULL AND (sqlc.arg(department_id)::bigint = 0 OR department_id = sqlc.arg(department_id))
ORDER BY name, id;

-- name: MajorExists :one
SELECT EXISTS(SELECT 1 FROM major WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL);

-- name: UpdateMajor :one
UPDATE major
SET department_id = $3, name = $4
WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, department_id, name, deleted_at;

-- name: SoftDeleteMajor :execrows
UPDATE major SET deleted_at = now()
WHERE major.id = $1 AND major.tenant_id = $2 AND major.deleted_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM class WHERE tenant_id = $2 AND major_id = $1 AND deleted_at IS NULL);

-- name: CreateClass :one
INSERT INTO class (id, tenant_id, major_id, name, enrollment_year, status)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, tenant_id, major_id, name, enrollment_year, status, deleted_at;

-- name: ListClasses :many
SELECT id, tenant_id, major_id, name, enrollment_year, status, deleted_at
FROM class
WHERE tenant_id = sqlc.arg(tenant_id) AND deleted_at IS NULL AND (sqlc.arg(major_id)::bigint = 0 OR major_id = sqlc.arg(major_id))
ORDER BY enrollment_year DESC, name, id;

-- name: ClassExists :one
SELECT EXISTS(SELECT 1 FROM class WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL);

-- name: UpdateClass :one
UPDATE class
SET major_id = $3, name = $4, enrollment_year = $5, status = $6
WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, major_id, name, enrollment_year, status, deleted_at;

-- name: SoftDeleteClass :execrows
UPDATE class SET deleted_at = now()
WHERE class.id = $1 AND class.tenant_id = $2 AND class.deleted_at IS NULL
  AND NOT EXISTS (
      SELECT 1 FROM account_profile p JOIN account a ON a.id = p.account_id AND a.tenant_id = p.tenant_id
      WHERE p.tenant_id = $2 AND p.org_id = $1 AND a.base_identity = 1 AND a.deleted_at IS NULL
  );

-- name: ArchiveClassesByEnrollmentYear :exec
UPDATE class
SET status = 2
WHERE tenant_id = $1 AND enrollment_year = $2 AND deleted_at IS NULL;

-- name: ArchiveStudentAccountsByEnrollmentYear :exec
UPDATE account
SET status = 4, updated_at = now()
FROM account_profile
WHERE account.id = account_profile.account_id
  AND account.tenant_id = account_profile.tenant_id
  AND account.tenant_id = $1
  AND account_profile.enrollment_year = $2
  AND account.base_identity = 1
  AND account.status = 2
  AND account.deleted_at IS NULL;

-- name: RevokeStudentSessionsByEnrollmentYear :exec
UPDATE auth_session
SET status = 2
FROM account
JOIN account_profile ON account.id = account_profile.account_id AND account.tenant_id = account_profile.tenant_id
WHERE auth_session.account_id = account.id
  AND auth_session.tenant_id = account.tenant_id
  AND auth_session.tenant_id = $1
  AND account_profile.enrollment_year = $2
  AND account.base_identity = 1
  AND account.status = 4
  AND auth_session.status = 1;

-- name: PromoteClasses :execrows
UPDATE class
SET name = regexp_replace(name, enrollment_year::text, (sqlc.arg(target_year)::smallint)::text, 'g'),
    enrollment_year = sqlc.arg(target_year)::smallint
WHERE tenant_id = sqlc.arg(tenant_id)
  AND id = ANY(sqlc.arg(class_ids)::bigint[])
  AND status = 1
  AND enrollment_year < sqlc.arg(target_year)::smallint
  AND deleted_at IS NULL;

-- name: PromoteClassStudentProfiles :exec
UPDATE account_profile
SET enrollment_year = sqlc.arg(target_year)
WHERE tenant_id = sqlc.arg(tenant_id)
  AND org_id = ANY(sqlc.arg(class_ids)::bigint[]);

-- name: CreateAccount :one
INSERT INTO account (id, tenant_id, phone_enc, phone_hash, password_hash, name, base_identity, status, must_change_pwd, activated_at, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, now(), now())
RETURNING id, tenant_id, phone_enc, phone_hash, password_hash, name, base_identity, status, must_change_pwd, pwd_failed_count, locked_until, activated_at, deleted_at, created_at, updated_at;

-- name: CreateAccountRole :exec
INSERT INTO account_role (id, tenant_id, account_id, role)
VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id, account_id, role) DO NOTHING;

-- name: DeleteAccountRole :exec
DELETE FROM account_role
WHERE tenant_id = $1 AND account_id = $2 AND role = $3;

-- name: CountActiveRoleAccounts :one
SELECT COUNT(DISTINCT a.id)
FROM account a
JOIN account_role ar ON ar.tenant_id = a.tenant_id AND ar.account_id = a.id
WHERE a.tenant_id = $1
  AND ar.role = $2
  AND a.status = 2
  AND a.deleted_at IS NULL;

-- name: CreateAccountProfile :exec
INSERT INTO account_profile (account_id, tenant_id, no, org_id, enrollment_year, title)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: LockAccount :one
SELECT id FROM account
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
FOR UPDATE;

-- name: GetAccountByID :one
SELECT a.id, a.tenant_id, a.phone_enc, a.phone_hash, a.password_hash, a.name, a.base_identity, a.status,
       a.must_change_pwd, a.pwd_failed_count, a.locked_until, a.activated_at, a.deleted_at, a.created_at, a.updated_at,
       p.no, p.org_id, p.enrollment_year, p.title,
       COALESCE(array_agg(ar.role ORDER BY ar.role) FILTER (WHERE ar.role IS NOT NULL), ARRAY[]::smallint[])::smallint[] AS roles
FROM account a
LEFT JOIN account_profile p ON p.account_id = a.id AND p.tenant_id = a.tenant_id
LEFT JOIN account_role ar ON ar.account_id = a.id AND ar.tenant_id = a.tenant_id
WHERE a.id = $1 AND a.tenant_id = $2 AND a.deleted_at IS NULL
GROUP BY a.id, p.no, p.org_id, p.enrollment_year, p.title;

-- name: BatchGetAccounts :many
SELECT a.id, a.tenant_id, a.phone_enc, a.phone_hash, a.password_hash, a.name, a.base_identity, a.status,
       a.must_change_pwd, a.pwd_failed_count, a.locked_until, a.activated_at, a.deleted_at, a.created_at, a.updated_at,
       p.no, p.org_id, p.enrollment_year, p.title,
       COALESCE(array_agg(ar.role ORDER BY ar.role) FILTER (WHERE ar.role IS NOT NULL), ARRAY[]::smallint[])::smallint[] AS roles
FROM account a
LEFT JOIN account_profile p ON p.account_id = a.id AND p.tenant_id = a.tenant_id
LEFT JOIN account_role ar ON ar.account_id = a.id AND ar.tenant_id = a.tenant_id
WHERE a.id = ANY(sqlc.arg(account_ids)::bigint[]) AND a.tenant_id = sqlc.arg(tenant_id) AND a.deleted_at IS NULL
GROUP BY a.id, p.no, p.org_id, p.enrollment_year, p.title;

-- name: PlatformAccountNames :many
SELECT id, name FROM account
WHERE id = ANY(sqlc.arg(account_ids)::bigint[]) AND deleted_at IS NULL;

-- name: ListAccountsByPhoneHashPrivileged :many
SELECT a.id, a.tenant_id, a.phone_enc, a.phone_hash, a.password_hash, a.name, a.base_identity, a.status,
       a.must_change_pwd, a.pwd_failed_count, a.locked_until, a.activated_at, a.deleted_at, a.created_at, a.updated_at,
       t.code AS tenant_code, t.name AS tenant_name
FROM account a
JOIN tenant t ON t.id = a.tenant_id
WHERE a.phone_hash = $1 AND a.deleted_at IS NULL
ORDER BY t.name, a.id;

-- name: GetAccountByPhoneHash :one
SELECT a.id, a.tenant_id, a.phone_enc, a.phone_hash, a.password_hash, a.name, a.base_identity, a.status,
       a.must_change_pwd, a.pwd_failed_count, a.locked_until, a.activated_at, a.deleted_at, a.created_at, a.updated_at,
       p.no, p.org_id, p.enrollment_year, p.title,
       COALESCE(array_agg(ar.role ORDER BY ar.role) FILTER (WHERE ar.role IS NOT NULL), ARRAY[]::smallint[])::smallint[] AS roles
FROM account a
LEFT JOIN account_profile p ON p.account_id = a.id AND p.tenant_id = a.tenant_id
LEFT JOIN account_role ar ON ar.account_id = a.id AND ar.tenant_id = a.tenant_id
WHERE a.tenant_id = $1 AND a.phone_hash = $2 AND a.deleted_at IS NULL
GROUP BY a.id, p.no, p.org_id, p.enrollment_year, p.title;

-- name: GetAccountByNo :one
SELECT a.id, a.tenant_id, a.phone_enc, a.phone_hash, a.password_hash, a.name, a.base_identity, a.status,
       a.must_change_pwd, a.pwd_failed_count, a.locked_until, a.activated_at, a.deleted_at, a.created_at, a.updated_at,
       p.no, p.org_id, p.enrollment_year, p.title,
       COALESCE(array_agg(ar.role ORDER BY ar.role) FILTER (WHERE ar.role IS NOT NULL), ARRAY[]::smallint[])::smallint[] AS roles
FROM account a
JOIN account_profile p ON p.account_id = a.id AND p.tenant_id = a.tenant_id
LEFT JOIN account_role ar ON ar.account_id = a.id AND ar.tenant_id = a.tenant_id
WHERE p.no = $1 AND a.tenant_id = $2 AND a.deleted_at IS NULL
GROUP BY a.id, p.no, p.org_id, p.enrollment_year, p.title;

-- name: ListAccounts :many
SELECT a.id, a.tenant_id, a.phone_enc, a.phone_hash, a.password_hash, a.name, a.base_identity, a.status,
       a.must_change_pwd, a.pwd_failed_count, a.locked_until, a.activated_at, a.deleted_at, a.created_at, a.updated_at,
       p.no, p.org_id, p.enrollment_year, p.title,
       COALESCE(array_agg(ar.role ORDER BY ar.role) FILTER (WHERE ar.role IS NOT NULL), ARRAY[]::smallint[])::smallint[] AS roles
FROM account a
LEFT JOIN account_profile p ON p.account_id = a.id AND p.tenant_id = a.tenant_id
LEFT JOIN account_role ar ON ar.account_id = a.id AND ar.tenant_id = a.tenant_id
WHERE a.tenant_id = $8 AND a.deleted_at IS NULL
  AND ($1::smallint = 0 OR a.status = $1)
  AND ($2::smallint = 0 OR a.base_identity = $2)
  AND ($3::bigint = 0 OR p.org_id = $3)
  AND ($4::text = '' OR a.name ILIKE '%' || $4 || '%' OR p.no ILIKE '%' || $4 || '%'
       OR ($7::text <> '' AND a.phone_hash = $7))
GROUP BY a.id, p.no, p.org_id, p.enrollment_year, p.title
ORDER BY a.created_at DESC, a.id DESC
LIMIT $5 OFFSET $6;

-- name: CountAccountsByStatus :many
-- 账号管理列表的状态分段计数:套用身份、班级与关键词筛选,不套用状态筛选;口径同 ListAccounts(未删除)。
SELECT a.status, COUNT(*)::bigint AS count
FROM account a
LEFT JOIN account_profile p ON p.account_id = a.id AND p.tenant_id = a.tenant_id
WHERE a.tenant_id = sqlc.arg(tenant_id) AND a.deleted_at IS NULL
  AND (sqlc.arg(base_identity)::smallint = 0 OR a.base_identity = sqlc.arg(base_identity)::smallint)
  AND (sqlc.arg(class_id)::bigint = 0 OR p.org_id = sqlc.arg(class_id)::bigint)
  AND (sqlc.arg(keyword)::text = '' OR a.name ILIKE '%' || sqlc.arg(keyword)::text || '%' OR p.no ILIKE '%' || sqlc.arg(keyword)::text || '%'
       OR (sqlc.arg(phone_hash)::text <> '' AND a.phone_hash = sqlc.arg(phone_hash)::text))
GROUP BY a.status;

-- name: ListClassStudents :many
-- 按班级取在校学生摘要,供 M6 按班级批量选课。班级是 account_profile.org_id 指向的组织节点
-- (学生的 org_id 必为同租户在用班级,由 0001 迁移的触发器保证),故按 org_id 过滤即为按班级。
-- 只回在用学生:停用/归档/注销账号不该被加进新课程。
SELECT a.id, a.tenant_id, a.name, a.base_identity, a.status, p.no
FROM account a
JOIN account_profile p ON p.account_id = a.id AND p.tenant_id = a.tenant_id
WHERE a.tenant_id = $1
  AND p.org_id = $2
  AND a.base_identity = 1
  AND a.status = 2
  AND a.deleted_at IS NULL
ORDER BY p.no, a.id
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountClassStudents :one
SELECT count(*)
FROM account a
JOIN account_profile p ON p.account_id = a.id AND p.tenant_id = a.tenant_id
WHERE a.tenant_id = $1
  AND p.org_id = $2
  AND a.base_identity = 1
  AND a.status = 2
  AND a.deleted_at IS NULL;

-- name: UpdateAccountStatus :one
UPDATE account
SET status = $3, deleted_at = $4, updated_at = now()
WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, phone_enc, phone_hash, password_hash, name, base_identity, status, must_change_pwd, pwd_failed_count, locked_until, activated_at, deleted_at, created_at, updated_at;

-- name: UpdateAccountBasic :exec
UPDATE account
SET name = $3, updated_at = now()
WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL;

-- name: UpdateAccountProfileEditable :exec
UPDATE account_profile
SET org_id = $3, enrollment_year = $4, title = $5
WHERE account_id = $1 AND tenant_id = $2;

-- name: UpdateAccountPassword :one
UPDATE account
SET password_hash = $3, must_change_pwd = $4, status = $5, activated_at = $6, pwd_failed_count = 0, locked_until = NULL, updated_at = now()
WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL AND status IN (1, 2)
RETURNING id, tenant_id, phone_enc, phone_hash, password_hash, name, base_identity, status, must_change_pwd, pwd_failed_count, locked_until, activated_at, deleted_at, created_at, updated_at;

-- name: ActivateSSOAccount :one
UPDATE account
SET status = 2, activated_at = COALESCE(activated_at, now()), updated_at = now()
WHERE id = $1 AND tenant_id = $2 AND status = 1 AND deleted_at IS NULL
RETURNING id, tenant_id, phone_enc, phone_hash, password_hash, name, base_identity, status, must_change_pwd, pwd_failed_count, locked_until, activated_at, deleted_at, created_at, updated_at;

-- name: UpdateAccountPhone :exec
UPDATE account
SET phone_enc = $3, phone_hash = $4, updated_at = now()
WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL;

-- name: RecordPasswordFailure :one
UPDATE account
SET pwd_failed_count = LEAST(pwd_failed_count::integer + 1, sqlc.arg(max_failures)::smallint)::smallint,
    locked_until = CASE WHEN pwd_failed_count::integer + 1 >= sqlc.arg(max_failures)::smallint
                        THEN sqlc.narg(lock_until)::timestamptz ELSE locked_until END,
    updated_at = now()
WHERE id = sqlc.arg(account_id)::bigint AND tenant_id = sqlc.arg(tenant_id)::bigint AND deleted_at IS NULL
RETURNING id, tenant_id, phone_enc, phone_hash, password_hash, name, base_identity, status, must_change_pwd, pwd_failed_count, locked_until, activated_at, deleted_at, created_at, updated_at;

-- name: ClearPasswordFailure :exec
UPDATE account SET pwd_failed_count = 0, locked_until = NULL, updated_at = now()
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
INSERT INTO sms_code (id, tenant_id, phone_hash, code_hash, scene, expire_at, used, created_at)
VALUES ($1, $2, $3, $4, $5, $6, false, now())
RETURNING id, tenant_id, phone_hash, code_hash, scene, expire_at, verify_attempts, used, created_at;

-- name: GetLatestSMSCode :one
SELECT id, tenant_id, phone_hash, code_hash, scene, expire_at, verify_attempts, used, created_at
FROM sms_code
WHERE tenant_id = $1 AND phone_hash = $2 AND scene = $3
ORDER BY created_at DESC, id DESC
LIMIT 1 FOR UPDATE;

-- name: MarkSMSCodeUsed :exec
UPDATE sms_code SET used = true
WHERE id = $1 AND tenant_id = $2;

-- name: IncrementSMSVerifyAttempts :exec
UPDATE sms_code SET verify_attempts = verify_attempts + 1
WHERE id = $1 AND tenant_id = $2;

-- name: CreateActivationCode :one
INSERT INTO activation_code (id, tenant_id, account_id, code_hash, status, expire_at, created_by, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, now())
RETURNING id, tenant_id, account_id, code_hash, status, expire_at, used_at, created_by, created_at;

-- name: GetActivationCodeByHashPrivileged :one
SELECT id, tenant_id, account_id, code_hash, status, expire_at, used_at, created_by, created_at
FROM activation_code
WHERE code_hash = $1;

-- name: UseActivationCode :execrows
UPDATE activation_code SET status = 2, used_at = now()
WHERE id = $1 AND tenant_id = $2 AND status = 1 AND expire_at > now();

-- name: UpsertSSOConfig :one
INSERT INTO sso_config (id, tenant_id, type, config, match_field, enabled, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, now(), now())
ON CONFLICT (tenant_id, type) DO UPDATE
SET config = EXCLUDED.config, match_field = EXCLUDED.match_field, enabled = EXCLUDED.enabled, updated_at = now()
RETURNING id, tenant_id, type, config, match_field, enabled, created_at, updated_at;

-- name: GetSSOConfig :one
SELECT id, tenant_id, type, config, match_field, enabled, created_at, updated_at
FROM sso_config
WHERE tenant_id = $1 AND type = $2;

-- name: ListSSOConfigs :many
SELECT id, tenant_id, type, config, match_field, enabled, created_at, updated_at
FROM sso_config
WHERE tenant_id = $1
ORDER BY type;

-- name: CreateImportPreview :one
INSERT INTO import_preview (id, tenant_id, operator_id, target_type, file_name, rows, preview_result, status, expire_at, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now())
RETURNING id, tenant_id, operator_id, target_type, file_name, rows, preview_result, status, expire_at, submitted_at, created_at;

-- name: GetImportPreview :one
SELECT id, tenant_id, operator_id, target_type, file_name, rows, preview_result, status, expire_at, submitted_at, created_at
FROM import_preview
WHERE id = $1 AND tenant_id = $2 AND operator_id = $3
FOR UPDATE;

-- name: ListPendingImportPreviews :many
-- 列表只读取公开预览结果,不取包含账号资料和密码哈希的原始rows。
SELECT id, target_type, file_name, preview_result, expire_at
FROM import_preview
WHERE tenant_id = $1 AND operator_id = $2 AND target_type = $3 AND status = 1 AND expire_at > now()
ORDER BY created_at DESC, id DESC
LIMIT $4 OFFSET $5;

-- name: CountPendingImportPreviews :one
SELECT COUNT(*)::bigint FROM import_preview
WHERE tenant_id = $1 AND operator_id = $2 AND target_type = $3 AND status = 1 AND expire_at > now();

-- name: DiscardImportPreview :execrows
-- 明确放弃待提交预览时同步清除暂存原始内容,不影响已提交批次。
DELETE FROM import_preview WHERE id = $1 AND tenant_id = $2 AND operator_id = $3 AND status = 1;

-- name: MarkImportPreviewSubmitted :execrows
UPDATE import_preview SET status = 2, submitted_at = now(), rows = '[]'::jsonb
WHERE id = $1 AND tenant_id = $2 AND operator_id = $3 AND status = 1 AND expire_at > now();

-- name: CreateImportBatch :one
INSERT INTO import_batch (id, tenant_id, operator_id, target_type, file_name, total, success, failed, error_detail, status, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, now())
RETURNING id, tenant_id, operator_id, target_type, file_name, total, success, failed, error_detail, status, created_at;

-- name: ListImportBatches :many
SELECT id, tenant_id, operator_id, target_type, file_name, total, success, failed, error_detail, status, created_at
FROM import_batch
WHERE tenant_id = $1
ORDER BY created_at DESC, id DESC;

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
  (SELECT COUNT(*) FROM account_role WHERE role = 2) AS school_admin_count,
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
SELECT a.id FROM account a WHERE a.tenant_id=$1 AND a.status=2 AND a.deleted_at IS NULL
AND EXISTS (SELECT 1 FROM account_role r WHERE r.account_id=a.id AND r.tenant_id=a.tenant_id AND r.role=2)
ORDER BY a.id;
