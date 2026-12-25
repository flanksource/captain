-- Row hooks let a host keep a projection of Captain rows exact inside the
-- writer's transaction (see 23_row_hooks.pg.hcl), where captain_row_change
-- only tells a listening host after commit. A registered hook is called
-- after every INSERT, UPDATE and DELETE of a row in a supported table --
-- including a row removed by a cascade -- and an error it raises aborts the
-- Captain write, exactly as a delete guard's rejection does.
--
-- Hook signature. A hook is
--
--   f(p_table text, p_op text, p_id uuid, p_session_id uuid,
--     p_root_session_id uuid, p_prompt_run_id uuid) RETURNS void
--
-- and receives the captain_row_change identity: the row's id plus the
-- session, family root and prompt run it belongs to, NULL where the notification leaves a
-- field absent. That is all a host needs to know which of its projected rows
-- to recompute, and the narrowest contract that lets it: unlike a jsonb copy
-- of OLD and NEW it does not tie hosts to Captain's column layout, and it
-- never detoasts a wide row the host would re-read anyway. An UPDATE that
-- moves a row between sessions or runs calls the hook with the old and then
-- the new identity; any other UPDATE calls it once. The hook runs AFTER the
-- row change, so it reads the row's new state (a deleted row is gone).
--
-- captain.suppress_session_change does not silence hooks: it keeps historical
-- backfills from waking transcript followers, whereas a host's projection of a
-- backfilled row must still be exact -- the same rule captain_row_change follows.

CREATE TRIGGER captain_prompt_run_iterations_row_hooks_after
AFTER INSERT OR DELETE OR UPDATE ON public.captain_prompt_run_iterations
FOR EACH ROW EXECUTE FUNCTION public.captain_dispatch_row_hooks();

CREATE TRIGGER captain_prompt_runs_row_hooks_after
AFTER INSERT OR DELETE OR UPDATE ON public.captain_prompt_runs
FOR EACH ROW EXECUTE FUNCTION public.captain_dispatch_row_hooks();

CREATE TRIGGER captain_sessions_row_hooks_after
AFTER INSERT OR DELETE OR UPDATE ON public.captain_sessions
FOR EACH ROW EXECUTE FUNCTION public.captain_dispatch_row_hooks();

CREATE TRIGGER captain_turn_requests_row_hooks_after
AFTER INSERT OR DELETE OR UPDATE ON public.captain_turn_requests
FOR EACH ROW EXECUTE FUNCTION public.captain_dispatch_row_hooks();
