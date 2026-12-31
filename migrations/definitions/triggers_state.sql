CREATE TRIGGER captain_sessions_state_before
BEFORE INSERT OR UPDATE ON public.captain_sessions
FOR EACH ROW EXECUTE FUNCTION public.captain_set_session_state();

CREATE TRIGGER captain_prompt_runs_state_before
BEFORE INSERT OR UPDATE ON public.captain_prompt_runs
FOR EACH ROW EXECUTE FUNCTION public.captain_set_prompt_run_state();

CREATE TRIGGER captain_prompt_run_iterations_state_before
BEFORE INSERT OR UPDATE ON public.captain_prompt_run_iterations
FOR EACH ROW EXECUTE FUNCTION public.captain_set_prompt_iteration_state();

CREATE TRIGGER captain_turns_state_before
BEFORE INSERT OR UPDATE ON public.captain_turns
FOR EACH ROW EXECUTE FUNCTION public.captain_set_turn_state();

CREATE TRIGGER captain_model_calls_state_before
BEFORE INSERT OR UPDATE ON public.captain_model_calls
FOR EACH ROW EXECUTE FUNCTION public.captain_set_model_call_state();

CREATE TRIGGER captain_turn_requests_state_before
BEFORE INSERT OR UPDATE ON public.captain_turn_requests
FOR EACH ROW EXECUTE FUNCTION public.captain_set_turn_request_state();

CREATE TRIGGER captain_plans_state_before
BEFORE INSERT OR UPDATE ON public.captain_plans
FOR EACH ROW EXECUTE FUNCTION public.captain_set_plan_state();

CREATE TRIGGER captain_sessions_updated_at_before
BEFORE UPDATE ON public.captain_sessions
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

CREATE TRIGGER captain_session_processes_updated_at_before
BEFORE UPDATE ON public.captain_session_processes
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

CREATE TRIGGER captain_prompt_runs_updated_at_before
BEFORE UPDATE ON public.captain_prompt_runs
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

CREATE TRIGGER captain_prompt_run_iterations_updated_at_before
BEFORE UPDATE ON public.captain_prompt_run_iterations
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

CREATE TRIGGER captain_plans_updated_at_before
BEFORE UPDATE ON public.captain_plans
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

CREATE TRIGGER captain_turns_updated_at_before
BEFORE UPDATE ON public.captain_turns
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

CREATE TRIGGER captain_model_calls_updated_at_before
BEFORE UPDATE ON public.captain_model_calls
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

CREATE TRIGGER captain_session_sources_updated_at_before
BEFORE UPDATE ON public.captain_session_sources
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

CREATE TRIGGER captain_prompt_run_iterations_sync_after
AFTER INSERT OR UPDATE OF iteration, prompt_run_id ON public.captain_prompt_run_iterations
FOR EACH ROW EXECUTE FUNCTION public.captain_sync_prompt_run_iteration();
