-- Drops the database and the role of an application when its pack is removed. The
-- pre-delete hook of the release <name>-database runs this file with psql as the
-- administrator of the server. Each statement can run again.
\set ON_ERROR_STOP on
\set VERBOSITY terse
\getenv app_role APP_ROLE

-- The removal never drops the administrator, a superuser or a database of another role.
SELECT format('DO $guard$ BEGIN RAISE EXCEPTION USING MESSAGE = %L; END $guard$',
              format('the role %s is the administrator or a superuser; the removal of a '
                     'pack does not drop it', rolname))
  FROM pg_roles
 WHERE rolname = :'app_role' AND (rolsuper OR rolname = current_user)
\gexec

SELECT format('DO $guard$ BEGIN RAISE EXCEPTION USING MESSAGE = %L; END $guard$',
              format('the database %s belongs to the role %s, not to %s; the removal of a '
                     'pack does not drop it', d.datname, r.rolname, :'app_role'))
  FROM pg_database d
  JOIN pg_roles r ON r.oid = d.datdba
 WHERE d.datname = :'app_role' AND r.rolname <> :'app_role'
\gexec

-- FORCE ends the sessions that are still open, from PostgreSQL 13.
SELECT format('DROP DATABASE IF EXISTS %I WITH (FORCE)', :'app_role')
\gexec

SELECT format('DROP ROLE IF EXISTS %I', :'app_role')
\gexec
