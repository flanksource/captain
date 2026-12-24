-- phase: post
-- dependsOn: 51_state_triggers.sql, 83_session_change_notify.sql

DROP TRIGGER IF EXISTS captain_prompt_runs_session_lifecycle_after ON public.captain_prompt_runs;
CREATE TRIGGER captain_prompt_runs_session_lifecycle_after
AFTER INSERT OR UPDATE OF state, session_id, execution_session_id ON public.captain_prompt_runs
FOR EACH ROW EXECUTE FUNCTION public.captain_project_prompt_run_lifecycle();

-- Internal trigger functions are not PostgREST RPC endpoints.
REVOKE ALL ON FUNCTION public.captain_project_prompt_run_lifecycle() FROM PUBLIC;

-- One-time repair of the sessions runs finished in before the trigger existed:
-- each session still `created` or `running` whose latest started run (the
-- trigger's ordering) is terminal takes that run's outcome, exactly as the
-- trigger would have projected it. A session whose latest run is still running
-- is left alone -- the trigger projects its next change, as is one whose latest
-- run is a chat turn: its chat owns the lifecycle. Idempotent: a repaired
-- session is terminal and no longer matches.
WITH run_sessions AS (
  SELECT r.session_id AS target, r.id, r.state, r.error, r.created_at, r.started_at, r.finished_at,
         r.runtime ->> 'mode' AS mode
    FROM public.captain_prompt_runs r
   WHERE r.state <> 'pending'
  UNION
  SELECT r.execution_session_id, r.id, r.state, r.error, r.created_at, r.started_at, r.finished_at,
         r.runtime ->> 'mode'
    FROM public.captain_prompt_runs r
   WHERE r.state <> 'pending'
     AND r.execution_session_id IS NOT NULL
), latest AS (
  SELECT DISTINCT ON (target) *
    FROM run_sessions
   ORDER BY target, created_at DESC, id DESC
)
UPDATE public.captain_sessions s
   SET lifecycle_status = latest.state::text::public.captain_session_lifecycle_status,
       activity_state = 'idle',
       state_reason = NULLIF(btrim(latest.error), ''),
       started_at = COALESCE(s.started_at, latest.started_at),
       ended_at = GREATEST(latest.finished_at, COALESCE(s.started_at, latest.started_at))
  FROM latest
 WHERE s.id = latest.target
   AND latest.state IN ('succeeded', 'failed', 'cancelled')
   AND latest.mode IS DISTINCT FROM 'chat'
   AND s.lifecycle_status IN ('created', 'running');
