-- phase: post

-- Row hooks let a host keep a projection of Captain rows exact inside the
-- writer's transaction (see 23_row_hooks.pg.hcl), where captain_row_change
-- (85) only tells a listening host after commit. A registered hook is called
-- after every INSERT, UPDATE and DELETE of a row in a supported table --
-- including a row removed by a cascade -- and an error it raises aborts the
-- Captain write, exactly as a delete guard's rejection does (86).
--
-- Hook signature. A hook is
--
--   f(p_table text, p_op text, p_id uuid, p_session_id uuid,
--     p_root_session_id uuid, p_prompt_run_id uuid) RETURNS void
--
-- and receives the captain_row_change identity: the row's id plus the
-- session, family root and prompt run it belongs to, NULL where 85 leaves a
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

DO $$
DECLARE
  target text;
BEGIN
  FOREACH target IN ARRAY public.captain_row_hook_tables() LOOP
    CONTINUE WHEN target LIKE '%\_overview\_rows';
    EXECUTE format('DROP TRIGGER IF EXISTS %I ON public.%I', target || '_row_hooks_after', target);
    EXECUTE format('CREATE TRIGGER %I AFTER INSERT OR UPDATE OR DELETE ON public.%I '
      'FOR EACH ROW EXECUTE FUNCTION public.captain_dispatch_row_hooks()', target || '_row_hooks_after', target);
  END LOOP;
END;
$$;

-- Registration is a host API reached through the application role, not a
-- PostgREST RPC endpoint; the dispatch functions are internal.
REVOKE ALL ON FUNCTION public.captain_register_row_hook(text, regprocedure, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_unregister_row_hook(text, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_call_row_hooks(text, text, uuid[]) FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_dispatch_row_hooks() FROM PUBLIC;
