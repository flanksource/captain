-- phase: post
-- dependsOn: 88_session_overview_rows.sql, 89_prompt_run_overview_rows.sql

-- The session (88) and prompt-run (89) overview rows are recomputed at commit,
-- not inside the statement that changed their sources. Maintaining them in the
-- writing statement held a run's or session's overview row lock until commit
-- for every transaction that wrote to it, so writers that never waited on each
-- other before queued behind each other, and an approval paused mid-transaction
-- deadlocked a run update that had to finish first.
--
-- Instead every source table queues the sessions and runs a statement touched,
-- keyed on the transaction, and one deferred constraint trigger flushes the
-- queue at commit through the exact recomputes 88 and 89 define. The queueing
-- triggers take no lock on any base-table or overview row, so a writer never
-- waits on another writer's overview maintenance; the overview row locks are
-- taken only at commit, in id order, for as long as the recompute runs.
--
-- Inside an open transaction the overview reflects what had committed when it
-- began; it is exact once the transaction commits. SET CONSTRAINTS ALL
-- IMMEDIATE flushes after each statement instead, and a later write in the
-- same transaction queues and flushes again.
--
-- The queueing triggers live here rather than in 88 and 89 so they can name
-- both recomputes' inputs in one place and depend on both scripts without a
-- cycle; 88 and 89 drop the immediate triggers they used to install by name.

-- UNLOGGED is not expressible in HCL. A no-op once the table is unlogged.
ALTER TABLE public.captain_overview_pending SET UNLOGGED;

DROP TRIGGER IF EXISTS captain_overview_pending_flush ON public.captain_overview_pending;
CREATE CONSTRAINT TRIGGER captain_overview_pending_flush
AFTER INSERT ON public.captain_overview_pending
DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW EXECUTE FUNCTION public.captain_overview_flush();

-- Statement-level with transition tables, one trigger per event. These run
-- whatever captain.suppress_session_change says: a backfill must still leave
-- both overviews exact.
DO $$
DECLARE
  binding record;
  event text;
  trigger_name text;
  arguments text;
BEGIN
  FOR binding IN
    SELECT * FROM (VALUES
      ('captain_sessions', 'captain_overview_queue_sessions', ARRAY[]::text[]),
      ('captain_session_processes', 'captain_overview_queue', ARRAY['session', 'c.session_id']),
      ('captain_session_sources', 'captain_overview_queue', ARRAY['session', 'c.session_id']),
      ('captain_turns', 'captain_overview_queue', ARRAY['session', 'c.session_id']),
      ('captain_messages', 'captain_overview_queue', ARRAY['session', 'c.session_id']),
      ('captain_events', 'captain_overview_queue', ARRAY['session', 'c.session_id']),
      ('captain_artifacts', 'captain_overview_queue', ARRAY['session', 'c.session_id']),
      -- A call whose turn this statement's cascade already deleted maps to no
      -- session; the turn's own trigger queued it.
      ('captain_model_calls', 'captain_overview_queue', ARRAY[
        'session', '(SELECT t.session_id FROM public.captain_turns t WHERE t.id = c.turn_id)',
        'prompt_run', 'c.prompt_run_id']),
      ('captain_prompt_runs', 'captain_overview_queue', ARRAY[
        'session', 'c.session_id',
        'session', 'c.execution_session_id',
        'prompt_run', 'c.id']),
      ('captain_prompt_run_iterations', 'captain_overview_queue', ARRAY['prompt_run', 'c.prompt_run_id']),
      ('captain_plans', 'captain_overview_queue', ARRAY[
        'session', 'c.source_session_id',
        'prompt_run', 'c.source_prompt_run_id']),
      -- A revision deleted by its plan's cascade finds no plan; the plan's own
      -- trigger queued that run.
      ('captain_plan_revisions', 'captain_overview_queue', ARRAY[
        'prompt_run', '(SELECT p.source_prompt_run_id FROM public.captain_plans p WHERE p.id = c.plan_id)']),
      -- A run counts only pending requests; any request feeds its session.
      ('captain_turn_requests', 'captain_overview_queue', ARRAY[
        'session', 'c.session_id',
        'prompt_run', 'CASE WHEN c.state = ''pending'' THEN c.prompt_run_id END'])
    ) AS b(table_name, function_name, queue_arguments)
  LOOP
    arguments := (SELECT string_agg(quote_literal(a), ', ' ORDER BY ord)
                  FROM unnest(binding.queue_arguments) WITH ORDINALITY AS arg(a, ord));
    FOREACH event IN ARRAY ARRAY['INSERT', 'UPDATE', 'DELETE'] LOOP
      trigger_name := binding.table_name || '_overview_queue_' || lower(event) || '_after';
      EXECUTE format('DROP TRIGGER IF EXISTS %I ON public.%I', trigger_name, binding.table_name);
      EXECUTE format(
        'CREATE TRIGGER %I AFTER %s ON public.%I REFERENCING %s FOR EACH STATEMENT EXECUTE FUNCTION public.%I(%s)',
        trigger_name, event, binding.table_name,
        CASE event
          WHEN 'INSERT' THEN 'NEW TABLE AS new_rows'
          WHEN 'UPDATE' THEN 'OLD TABLE AS old_rows NEW TABLE AS new_rows'
          ELSE 'OLD TABLE AS old_rows'
        END,
        binding.function_name, COALESCE(arguments, ''));
    END LOOP;
  END LOOP;
END;
$$;

-- Internal functions are not PostgREST RPC endpoints.
REVOKE ALL ON FUNCTION public.captain_overview_enqueue(text, uuid[]) FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_overview_queue() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_overview_queue_sessions() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_overview_flush() FROM PUBLIC;
