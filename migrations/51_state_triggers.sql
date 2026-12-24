-- phase: post

DROP TRIGGER IF EXISTS captain_sessions_state_before ON public.captain_sessions;
CREATE TRIGGER captain_sessions_state_before
BEFORE INSERT OR UPDATE ON public.captain_sessions
FOR EACH ROW EXECUTE FUNCTION public.captain_set_session_state();

DROP TRIGGER IF EXISTS captain_prompt_runs_state_before ON public.captain_prompt_runs;
CREATE TRIGGER captain_prompt_runs_state_before
BEFORE INSERT OR UPDATE ON public.captain_prompt_runs
FOR EACH ROW EXECUTE FUNCTION public.captain_set_prompt_run_state();

DROP TRIGGER IF EXISTS captain_prompt_run_iterations_state_before ON public.captain_prompt_run_iterations;
CREATE TRIGGER captain_prompt_run_iterations_state_before
BEFORE INSERT OR UPDATE ON public.captain_prompt_run_iterations
FOR EACH ROW EXECUTE FUNCTION public.captain_set_prompt_iteration_state();

DROP TRIGGER IF EXISTS captain_turns_state_before ON public.captain_turns;
CREATE TRIGGER captain_turns_state_before
BEFORE INSERT OR UPDATE ON public.captain_turns
FOR EACH ROW EXECUTE FUNCTION public.captain_set_turn_state();

DROP TRIGGER IF EXISTS captain_model_calls_state_before ON public.captain_model_calls;
CREATE TRIGGER captain_model_calls_state_before
BEFORE INSERT OR UPDATE ON public.captain_model_calls
FOR EACH ROW EXECUTE FUNCTION public.captain_set_model_call_state();

DROP TRIGGER IF EXISTS captain_turn_requests_state_before ON public.captain_turn_requests;
CREATE TRIGGER captain_turn_requests_state_before
BEFORE INSERT OR UPDATE ON public.captain_turn_requests
FOR EACH ROW EXECUTE FUNCTION public.captain_set_turn_request_state();

DROP TRIGGER IF EXISTS captain_plans_state_before ON public.captain_plans;
CREATE TRIGGER captain_plans_state_before
BEFORE INSERT OR UPDATE ON public.captain_plans
FOR EACH ROW EXECUTE FUNCTION public.captain_set_plan_state();

DROP TRIGGER IF EXISTS captain_sessions_updated_at_before ON public.captain_sessions;
CREATE TRIGGER captain_sessions_updated_at_before
BEFORE UPDATE ON public.captain_sessions
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

DROP TRIGGER IF EXISTS captain_session_processes_updated_at_before ON public.captain_session_processes;
CREATE TRIGGER captain_session_processes_updated_at_before
BEFORE UPDATE ON public.captain_session_processes
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

DROP TRIGGER IF EXISTS captain_prompt_runs_updated_at_before ON public.captain_prompt_runs;
CREATE TRIGGER captain_prompt_runs_updated_at_before
BEFORE UPDATE ON public.captain_prompt_runs
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

DROP TRIGGER IF EXISTS captain_prompt_run_iterations_updated_at_before ON public.captain_prompt_run_iterations;
CREATE TRIGGER captain_prompt_run_iterations_updated_at_before
BEFORE UPDATE ON public.captain_prompt_run_iterations
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

DROP TRIGGER IF EXISTS captain_plans_updated_at_before ON public.captain_plans;
CREATE TRIGGER captain_plans_updated_at_before
BEFORE UPDATE ON public.captain_plans
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

DROP TRIGGER IF EXISTS captain_turns_updated_at_before ON public.captain_turns;
CREATE TRIGGER captain_turns_updated_at_before
BEFORE UPDATE ON public.captain_turns
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

DROP TRIGGER IF EXISTS captain_model_calls_updated_at_before ON public.captain_model_calls;
CREATE TRIGGER captain_model_calls_updated_at_before
BEFORE UPDATE ON public.captain_model_calls
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

DROP TRIGGER IF EXISTS captain_session_sources_updated_at_before ON public.captain_session_sources;
CREATE TRIGGER captain_session_sources_updated_at_before
BEFORE UPDATE ON public.captain_session_sources
FOR EACH ROW EXECUTE FUNCTION public.captain_set_updated_at();

DROP TRIGGER IF EXISTS captain_prompt_run_iterations_sync_after ON public.captain_prompt_run_iterations;
CREATE TRIGGER captain_prompt_run_iterations_sync_after
AFTER INSERT OR UPDATE OF iteration, prompt_run_id ON public.captain_prompt_run_iterations
FOR EACH ROW EXECUTE FUNCTION public.captain_sync_prompt_run_iteration();

-- Internal trigger functions are not PostgREST RPC endpoints.
REVOKE ALL ON FUNCTION public.captain_set_updated_at() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_set_session_state() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_set_prompt_run_state() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_set_prompt_iteration_state() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_set_turn_state() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_set_model_call_state() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_set_turn_request_state() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_set_plan_state() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_sync_prompt_run_iteration() FROM PUBLIC;
