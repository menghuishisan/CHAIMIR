-- identity 回滚迁移按依赖逆序删除身份与租户模块数据结构。
DROP TABLE IF EXISTS audit_log;
DROP TABLE IF EXISTS import_batch;
DROP TABLE IF EXISTS sso_config;
DROP TABLE IF EXISTS activation_code;
DROP TABLE IF EXISTS sms_code;
DROP TABLE IF EXISTS auth_session;
DROP TABLE IF EXISTS account;
DROP TABLE IF EXISTS organization_unit;
DROP TABLE IF EXISTS tenant_application;
DROP TABLE IF EXISTS tenant_provision_outbox;
DROP TRIGGER IF EXISTS tenant_deploy_mode_immutable ON tenant;
DROP FUNCTION IF EXISTS enforce_tenant_deploy_mode_immutable();
DROP TABLE IF EXISTS tenant;
DROP FUNCTION IF EXISTS tenant_modules_valid(TEXT[]);
DROP TABLE IF EXISTS platform_auth_session;
DROP TABLE IF EXISTS platform_admin;
