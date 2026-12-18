-- phase: post

-- commons-db handles views around HCL column changes, but cannot see a
-- replacement inside a post script. Keep the entire rebuild in one CALL.
CREATE OR REPLACE PROCEDURE public.captain_rebuild_view(target text, ddl text)
LANGUAGE plpgsql
SET search_path = pg_catalog
AS $$
DECLARE
  v record;
  names text[] := '{}';
  definitions text[] := '{}';
  permissions text[] := '{}';
  recipient text;
BEGIN
  -- Compatible changes can keep the original object and all its dependents.
  BEGIN
    EXECUTE ddl;
    RETURN;
  EXCEPTION WHEN invalid_table_definition THEN
    IF to_regclass(target) IS NULL THEN RAISE; END IF;
  END;

  -- Deparse before dropping anything. The restricted search path makes
  -- pg_get_viewdef qualify references even across host schemas. Use the
  -- longest path so a view reading both a parent and its child comes last.
  FOR v IN
    WITH RECURSIVE deps(id, depth) AS (
      SELECT to_regclass(target)::oid, 0
      UNION
      SELECT r.ev_class, d.depth + 1
      FROM deps d
      JOIN pg_depend p ON p.refclassid = 'pg_class'::regclass AND p.refobjid = d.id
                      AND p.classid = 'pg_rewrite'::regclass
      JOIN pg_rewrite r ON r.oid = p.objid AND r.rulename = '_RETURN' AND r.ev_class <> d.id
      JOIN pg_class child ON child.oid = r.ev_class AND child.relkind = 'v'
    )
    SELECT c.oid, c.oid::regclass::text AS name, c.reloptions, c.relowner, c.relacl, depth
    FROM (SELECT id, max(depth) AS depth FROM deps GROUP BY id) ordered
    JOIN pg_class c ON c.oid = ordered.id
    ORDER BY depth, c.oid
  LOOP
    names := array_append(names, v.name);
    definitions := array_append(definitions, CASE WHEN v.depth = 0 THEN ddl ELSE
      format('CREATE VIEW %s %s AS %s; COMMENT ON VIEW %s IS %L', v.name,
        coalesce('WITH (' || array_to_string(v.reloptions, ', ') || ')', ''),
        pg_get_viewdef(v.oid), v.name, obj_description(v.oid, 'pg_class')) END);
    permissions := array_append(permissions,
      format('ALTER VIEW %s OWNER TO %I;', v.name, pg_get_userbyid(v.relowner)) ||
      coalesce((
        SELECT string_agg(format('GRANT %s%s ON %s TO %s%s;', a.privilege_type, g.col, v.name,
          CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE quote_ident(pg_get_userbyid(a.grantee)) END,
          CASE WHEN a.is_grantable THEN ' WITH GRANT OPTION' ELSE '' END), ' ')
        FROM (
          SELECT coalesce(v.relacl, acldefault('r', v.relowner)) AS acl, '' AS col
          UNION ALL
          SELECT attacl, format(' (%I)', attname) FROM pg_attribute
          WHERE attrelid = v.oid AND attacl IS NOT NULL
        ) g CROSS JOIN LATERAL aclexplode(g.acl) a
      ), ''));
  END LOOP;

  -- RESTRICT refuses unhandled dependents (e.g. materialized views) rather
  -- than silently discarding them, including any added since capture.
  FOR i IN REVERSE cardinality(names)..1 LOOP
    EXECUTE format('DROP VIEW %s RESTRICT', names[i]);
  END LOOP;
  FOR i IN 1..cardinality(names) LOOP
    BEGIN
      EXECUTE definitions[i];
      -- New default privileges may differ from the captured ACL.
      FOR recipient IN
        SELECT DISTINCT CASE WHEN grantee = 0 THEN 'PUBLIC' ELSE quote_ident(pg_get_userbyid(grantee)) END
        FROM pg_class c, aclexplode(coalesce(c.relacl, acldefault('r', c.relowner)))
        WHERE c.oid = names[i]::regclass
      LOOP
        EXECUTE format('REVOKE ALL ON %s FROM %s', names[i], recipient);
      END LOOP;
      EXECUTE permissions[i];
    EXCEPTION WHEN OTHERS THEN
      RAISE EXCEPTION 'Cannot restore view % while rebuilding %: %', names[i], target, SQLERRM
        USING ERRCODE = SQLSTATE;
    END;
  END LOOP;
END;
$$;

REVOKE ALL ON PROCEDURE public.captain_rebuild_view(text, text) FROM PUBLIC;
