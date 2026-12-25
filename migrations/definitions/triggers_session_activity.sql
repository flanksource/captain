CREATE TRIGGER captain_prompt_runs_activity_after
AFTER INSERT OR UPDATE ON public.captain_prompt_runs
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

CREATE TRIGGER captain_prompt_run_iterations_activity_after
AFTER INSERT OR UPDATE ON public.captain_prompt_run_iterations
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

CREATE TRIGGER captain_turns_activity_after
AFTER INSERT OR UPDATE ON public.captain_turns
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

CREATE TRIGGER captain_model_calls_activity_after
AFTER INSERT OR UPDATE ON public.captain_model_calls
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

CREATE TRIGGER captain_messages_activity_after
AFTER INSERT OR UPDATE ON public.captain_messages
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

CREATE TRIGGER captain_events_activity_after
AFTER INSERT OR UPDATE ON public.captain_events
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

CREATE TRIGGER captain_turn_requests_activity_after
AFTER INSERT OR UPDATE ON public.captain_turn_requests
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

CREATE TRIGGER captain_artifacts_activity_after
AFTER INSERT OR UPDATE ON public.captain_artifacts
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();
