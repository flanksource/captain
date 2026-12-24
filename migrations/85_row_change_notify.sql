-- phase: post

DROP TRIGGER IF EXISTS captain_sessions_row_change_notify_after ON public.captain_sessions;
CREATE TRIGGER captain_sessions_row_change_notify_after
AFTER INSERT OR UPDATE OR DELETE ON public.captain_sessions
FOR EACH ROW EXECUTE FUNCTION public.captain_notify_row_change();

DROP TRIGGER IF EXISTS captain_prompt_runs_row_change_notify_after ON public.captain_prompt_runs;
CREATE TRIGGER captain_prompt_runs_row_change_notify_after
AFTER INSERT OR UPDATE OR DELETE ON public.captain_prompt_runs
FOR EACH ROW EXECUTE FUNCTION public.captain_notify_row_change();

DROP TRIGGER IF EXISTS captain_turn_requests_row_change_notify_after ON public.captain_turn_requests;
CREATE TRIGGER captain_turn_requests_row_change_notify_after
AFTER INSERT OR UPDATE OR DELETE ON public.captain_turn_requests
FOR EACH ROW EXECUTE FUNCTION public.captain_notify_row_change();

DROP TRIGGER IF EXISTS captain_prompt_run_iterations_row_change_notify_after ON public.captain_prompt_run_iterations;
CREATE TRIGGER captain_prompt_run_iterations_row_change_notify_after
AFTER INSERT OR UPDATE OR DELETE ON public.captain_prompt_run_iterations
FOR EACH ROW EXECUTE FUNCTION public.captain_notify_row_change();

-- Internal trigger functions are not PostgREST RPC endpoints.
REVOKE ALL ON FUNCTION public.captain_notify_row_identity(text, text, uuid, uuid, uuid, uuid) FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_notify_row_change() FROM PUBLIC;
