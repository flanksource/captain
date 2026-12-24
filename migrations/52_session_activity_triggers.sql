-- phase: post

-- Remove the retired delivery queue and every producer attached by earlier
-- Captain migrations. These statements also make upgrades reclaim existing
-- outbox storage instead of merely omitting the table from fresh installs.
DROP TABLE IF EXISTS public.captain_outbox;

DROP TRIGGER IF EXISTS captain_sessions_emit_after ON public.captain_sessions;
DROP TRIGGER IF EXISTS captain_session_processes_emit_after ON public.captain_session_processes;
DROP TRIGGER IF EXISTS captain_prompt_runs_emit_after ON public.captain_prompt_runs;
DROP TRIGGER IF EXISTS captain_prompt_run_iterations_emit_after ON public.captain_prompt_run_iterations;
DROP TRIGGER IF EXISTS captain_plans_emit_after ON public.captain_plans;
DROP TRIGGER IF EXISTS captain_plan_revisions_emit_after ON public.captain_plan_revisions;
DROP TRIGGER IF EXISTS captain_turns_emit_after ON public.captain_turns;
DROP TRIGGER IF EXISTS captain_model_calls_emit_after ON public.captain_model_calls;
DROP TRIGGER IF EXISTS captain_messages_emit_after ON public.captain_messages;
DROP TRIGGER IF EXISTS captain_events_emit_after ON public.captain_events;
DROP TRIGGER IF EXISTS captain_turn_requests_emit_after ON public.captain_turn_requests;
DROP TRIGGER IF EXISTS captain_artifacts_emit_after ON public.captain_artifacts;
DROP TRIGGER IF EXISTS captain_session_sources_emit_after ON public.captain_session_sources;

DROP FUNCTION IF EXISTS public.captain_emit_session_change();
DROP FUNCTION IF EXISTS public.captain_notify_outbox();

DROP TRIGGER IF EXISTS captain_prompt_runs_activity_after ON public.captain_prompt_runs;
CREATE TRIGGER captain_prompt_runs_activity_after
AFTER INSERT OR UPDATE ON public.captain_prompt_runs
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

DROP TRIGGER IF EXISTS captain_prompt_run_iterations_activity_after ON public.captain_prompt_run_iterations;
CREATE TRIGGER captain_prompt_run_iterations_activity_after
AFTER INSERT OR UPDATE ON public.captain_prompt_run_iterations
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

DROP TRIGGER IF EXISTS captain_turns_activity_after ON public.captain_turns;
CREATE TRIGGER captain_turns_activity_after
AFTER INSERT OR UPDATE ON public.captain_turns
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

DROP TRIGGER IF EXISTS captain_model_calls_activity_after ON public.captain_model_calls;
CREATE TRIGGER captain_model_calls_activity_after
AFTER INSERT OR UPDATE ON public.captain_model_calls
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

DROP TRIGGER IF EXISTS captain_messages_activity_after ON public.captain_messages;
CREATE TRIGGER captain_messages_activity_after
AFTER INSERT OR UPDATE ON public.captain_messages
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

DROP TRIGGER IF EXISTS captain_events_activity_after ON public.captain_events;
CREATE TRIGGER captain_events_activity_after
AFTER INSERT OR UPDATE ON public.captain_events
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

DROP TRIGGER IF EXISTS captain_turn_requests_activity_after ON public.captain_turn_requests;
CREATE TRIGGER captain_turn_requests_activity_after
AFTER INSERT OR UPDATE ON public.captain_turn_requests
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

DROP TRIGGER IF EXISTS captain_artifacts_activity_after ON public.captain_artifacts;
CREATE TRIGGER captain_artifacts_activity_after
AFTER INSERT OR UPDATE ON public.captain_artifacts
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

-- Internal trigger functions are not PostgREST RPC endpoints.
REVOKE ALL ON FUNCTION public.captain_touch_session_activity() FROM PUBLIC;
