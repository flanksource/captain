-- phase: post

-- Captain never installs extensions. The list's substring search uses a
-- trigram index only where an operator already installed pg_trgm. Its schema
-- may be outside the migration connection's search path.
DO $$
DECLARE
  trgm_schema name;
BEGIN
  SELECT n.nspname INTO trgm_schema
  FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace
  WHERE e.extname = 'pg_trgm';
  IF FOUND THEN
    EXECUTE format('CREATE INDEX IF NOT EXISTS captain_session_overview_rows_search_idx
      ON public.captain_session_overview_rows USING gin (search_text %I.gin_trgm_ops)', trgm_schema);
  END IF;
END;
$$;

-- Maintenance is deferred to commit: source tables only queue the
-- sessions they touched. A re-run of this script must not resurrect the
-- immediate, in-transaction maintenance it used to install, which held a
-- session's overview row lock until commit and made unrelated writers queue
-- behind each other.
DO $$
DECLARE
  source_table text;
  event text;
BEGIN
  FOREACH source_table IN ARRAY ARRAY['captain_sessions', 'captain_session_processes',
    'captain_session_sources', 'captain_turns', 'captain_model_calls', 'captain_messages',
    'captain_events', 'captain_prompt_runs', 'captain_plans', 'captain_turn_requests',
    'captain_artifacts']
  LOOP
    FOREACH event IN ARRAY ARRAY['insert', 'update', 'delete'] LOOP
      EXECUTE format('DROP TRIGGER IF EXISTS %I ON public.%I',
        source_table || '_session_overview_' || event || '_after', source_table);
    END LOOP;
  END LOOP;
END;
$$;

-- CASCADE: only triggers reference these, possibly under names an earlier
-- draft of this script used and the loop above does not know.
DROP FUNCTION IF EXISTS public.captain_session_overview_sessions_sync() CASCADE;
DROP FUNCTION IF EXISTS public.captain_session_overview_selections_sync() CASCADE;
DROP FUNCTION IF EXISTS public.captain_session_overview_turns_sync() CASCADE;
DROP FUNCTION IF EXISTS public.captain_session_overview_model_calls_sync() CASCADE;
DROP FUNCTION IF EXISTS public.captain_session_overview_messages_sync() CASCADE;
DROP FUNCTION IF EXISTS public.captain_session_overview_events_sync() CASCADE;
DROP FUNCTION IF EXISTS public.captain_session_overview_prompt_runs_sync() CASCADE;
DROP FUNCTION IF EXISTS public.captain_session_overview_plans_sync() CASCADE;
DROP FUNCTION IF EXISTS public.captain_session_overview_turn_requests_sync() CASCADE;
DROP FUNCTION IF EXISTS public.captain_session_overview_artifacts_sync() CASCADE;
DROP FUNCTION IF EXISTS public.captain_session_overview_refresh_selections(uuid[]) CASCADE;
DROP FUNCTION IF EXISTS public.captain_session_overview_add(jsonb) CASCADE;
DROP FUNCTION IF EXISTS public.captain_session_overview_sum_deltas(jsonb) CASCADE;
DROP FUNCTION IF EXISTS public.captain_session_overview_claim(uuid[]) CASCADE;
