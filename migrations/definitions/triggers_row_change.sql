CREATE TRIGGER captain_sessions_row_change_notify_after
AFTER INSERT OR UPDATE OR DELETE ON public.captain_sessions
FOR EACH ROW EXECUTE FUNCTION public.captain_notify_row_change();

CREATE TRIGGER captain_prompt_runs_row_change_notify_after
AFTER INSERT OR UPDATE OR DELETE ON public.captain_prompt_runs
FOR EACH ROW EXECUTE FUNCTION public.captain_notify_row_change();

CREATE TRIGGER captain_turn_requests_row_change_notify_after
AFTER INSERT OR UPDATE OR DELETE ON public.captain_turn_requests
FOR EACH ROW EXECUTE FUNCTION public.captain_notify_row_change();

CREATE TRIGGER captain_prompt_run_iterations_row_change_notify_after
AFTER INSERT OR UPDATE OR DELETE ON public.captain_prompt_run_iterations
FOR EACH ROW EXECUTE FUNCTION public.captain_notify_row_change();
