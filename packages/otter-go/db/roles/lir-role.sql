-- Restricted database roles for the LIR service. Optional: without them
-- the service and the worker use the DSN they are given, usually otter-go's.
--
--   dcim_lir         cmd/lir, the API
--   dcim_lir_worker  cmd/lir-worker, the ARIN job runner
--
-- Two roles because only the worker may read system_settings, which holds
-- the ARIN API key, and only the API may read accounts and tokens.
--
-- Run after the migrations, as the role that owns the tables and may
-- create roles, and run it again after an upgrade that changes it:
--
--   psql "$DCIM_POSTGRES_DSN" -v ON_ERROR_STOP=1 -f db/roles/lir-role.sql
--
-- The roles are created without a password, so they cannot sign in with
-- one yet. Set it with psql's \password, which does not send or log it in
-- clear text:
--
--   \password dcim_lir
--   \password dcim_lir_worker
--
-- Writes are granted by column. A query that writes a new column needs it
-- added here; TestRestrictedRole_Live in cmd/lir catches a missing one.
--
-- A rerun takes back what the two roles were granted by hand on tables,
-- views, sequences and columns, and CREATE on schema public and on this
-- database. If it cannot, it stops and changes nothing. Limits:
--
--   - It only warns about other rights (functions, types, other schemas,
--     default privileges), about objects the roles own, and about
--     membership in other roles. A warning means the role can do more than
--     this file says; psql still exits with 0.
--   - It does not look at rights inside other databases, or at what PUBLIC
--     may do.
--   - Two runs at the same time can fail with "tuple concurrently updated".
--     The failed run changes nothing; run it again.
--
-- To remove a role: DROP OWNED BY dcim_lir; DROP ROLE dcim_lir;
-- DROP OWNED also DELETES every table and other object the role owns, so
-- run this script first and look for warnings about that.
--
-- COMPLIANCE MAPPING:
-- - NIST 800-53: AC-6 (Least Privilege) — each process holds only the rights its queries use
-- - NIST 800-53: AU-9 (Protection of Audit Information) — audit rows can be added, not read, changed or deleted

BEGIN;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'dcim_lir') THEN
        CREATE ROLE dcim_lir LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'dcim_lir_worker') THEN
        CREATE ROLE dcim_lir_worker LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
END
$$;

-- Start clean: take away every table, view, sequence and column right
-- these two roles hold themselves, including ones granted by hand, and
-- CREATE on the schema and the database. The grants below put back what is
-- needed, in the same transaction. Rights of PUBLIC and of other roles are
-- not touched.
DO $$
DECLARE
    held record;
BEGIN
    -- Only change attributes that are set: a caller who is not a superuser
    -- may not name them all.
    FOR held IN
        SELECT rolname FROM pg_roles
        WHERE rolname IN ('dcim_lir', 'dcim_lir_worker')
          AND (rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls)
    LOOP
        EXECUTE format('ALTER ROLE %I NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS', held.rolname);
    END LOOP;

    -- The second pass finds what REVOKE left: it only takes back rights
    -- the owner granted.
    FOR pass IN 1..2 LOOP
        FOR held IN
            SELECT DISTINCT a.what, a.object, g.grantee::regrole AS role
            FROM (
                SELECT 'ALL' AS what, 'TABLE ' || oid::regclass AS object, relacl AS acl FROM pg_class
                UNION ALL
                SELECT 'ALL', 'TABLE ' || attrelid::regclass, attacl FROM pg_attribute WHERE NOT attisdropped
                UNION ALL
                SELECT 'CREATE', 'SCHEMA public', nspacl FROM pg_namespace WHERE nspname = 'public'
                UNION ALL
                SELECT 'CREATE', format('DATABASE %I', datname), datacl FROM pg_database WHERE datname = current_database()
            ) a, aclexplode(a.acl) g
            WHERE g.grantee IN ('dcim_lir'::regrole, 'dcim_lir_worker'::regrole)
              AND a.what IN ('ALL', g.privilege_type)
        LOOP
            IF pass = 2 THEN
                RAISE EXCEPTION '% still has rights (%) on %, which only the owner or the role that granted them can take back; revoke them as that role, then run this again',
                    held.role, held.what, held.object;
            END IF;
            EXECUTE format('REVOKE %s ON %s FROM %s', held.what, held.object, held.role);
        END LOOP;
    END LOOP;

    -- Everything else is only reported. Deptype o is an owned object, a is
    -- any other mention in a list of rights. Left out: what the loop above
    -- handled, and CONNECT or TEMPORARY on this database.
    FOR held IN
        SELECT d.refobjid::regrole AS role,
            CASE d.deptype WHEN 'o' THEN 'owns' ELSE 'has rights in' END AS relation,
            pg_describe_object(d.classid, d.objid, d.objsubid) AS object
        FROM pg_shdepend d
        WHERE d.refclassid = 'pg_authid'::regclass
          AND d.refobjid IN ('dcim_lir'::regrole, 'dcim_lir_worker'::regrole)
          AND d.dbid IN (0, (SELECT oid FROM pg_database WHERE datname = current_database()))
          AND (d.deptype = 'o' OR (d.deptype = 'a'
              AND d.classid <> 'pg_class'::regclass
              AND NOT (d.classid = 'pg_namespace'::regclass AND d.objid = 'public'::regnamespace)
              AND NOT (d.classid = 'pg_database'::regclass
                  AND d.objid = (SELECT oid FROM pg_database WHERE datname = current_database()))))
    LOOP
        RAISE WARNING '% % %; this script does not change that', held.role, held.relation, held.object;
    END LOOP;

    FOR held IN
        SELECT m.member::regrole AS role, m.roleid::regrole AS parent FROM pg_auth_members m
        WHERE m.member IN ('dcim_lir'::regrole, 'dcim_lir_worker'::regrole)
    LOOP
        RAISE WARNING '% is a member of % and has its rights too; this script does not change that', held.role, held.parent;
    END LOOP;
END
$$;

GRANT USAGE ON SCHEMA public TO dcim_lir, dcim_lir_worker;

-- ===== dcim_lir: authentication =====

GRANT SELECT ON users, user_roles, roles, role_scopes, oidc_role_mappings, revoked_jtis, api_tokens
    TO dcim_lir;
GRANT UPDATE (last_used_at) ON api_tokens TO dcim_lir;

-- The scope on an identity provider role mapping names its target by id,
-- code or name. Sign-in looks it up; fabrics are further down.
GRANT SELECT (id, code) ON regions TO dcim_lir;
GRANT SELECT (id, code, region_id, organization_id) ON sites TO dcim_lir;
GRANT SELECT (id, name) ON site_groups, organizations TO dcim_lir;

-- Whether a site named in a request is in the caller's scope, with the
-- region and organization of a site above.
GRANT SELECT (site_id, group_id) ON site_group_memberships TO dcim_lir;

-- First and later sign-ins through the console. Installs that only use
-- OTTER_AUTH_MODE=standalone can leave these two out. password_hash is
-- left out on purpose, so this role cannot create a local login.
GRANT INSERT (id, email, display_name, is_active, sso_subject, last_login_at, created_at, updated_at)
    ON users TO dcim_lir;
GRANT UPDATE (last_login_at, updated_at) ON users TO dcim_lir;

-- No rights on collectors: enroll_ tokens are refused with 401.

-- ===== dcim_lir: audit =====

GRANT INSERT ON audit_log TO dcim_lir;

-- ===== dcim_lir: pools, requests, allocations =====

GRANT SELECT, INSERT, DELETE ON lir_pools TO dcim_lir;
GRANT UPDATE (name, slug, description, fabric_id, classification, min_prefix_length,
    max_prefix_length, default_supernet_purpose, arin_parent_net_handle, enabled, updated_at)
    ON lir_pools TO dcim_lir;

GRANT SELECT, INSERT ON lir_requests TO dcim_lir;
GRANT UPDATE (status, decided_at, decided_by_user_id, decision_notes, approved_pool_id, updated_at)
    ON lir_requests TO dcim_lir;

GRANT SELECT, INSERT ON lir_allocations TO dcim_lir;
GRANT UPDATE (status, return_requested_at, return_requested_by_user_id, return_reason,
    returned_at, returned_by_user_id, arin_status, arin_attempts, arin_last_attempt_at,
    arin_last_error, updated_at)
    ON lir_allocations TO dcim_lir;

-- Approval creates the tenant's supernet; attach and detach set lir_pool_id.
GRANT SELECT ON supernets TO dcim_lir;
GRANT INSERT (id, fabric_id, vrf_id, prefix, owner_organization_id, purpose, created_at, updated_at)
    ON supernets TO dcim_lir;
GRANT UPDATE (lir_pool_id, updated_at) ON supernets TO dcim_lir;

-- The landing fabric lookup, scopes as above, and the names shown with the
-- supernets a pool can take.
GRANT SELECT (id, slug, name) ON fabrics TO dcim_lir;
GRANT SELECT (id, fabric_id, is_default, name) ON vrfs TO dcim_lir;

-- ===== dcim_lir_worker =====

GRANT SELECT ON system_settings, lir_pools, organizations, lir_allocations TO dcim_lir_worker;
GRANT UPDATE (arin_status, arin_net_handle, arin_attempts, arin_last_attempt_at,
    arin_last_error, updated_at)
    ON lir_allocations TO dcim_lir_worker;

COMMIT;
