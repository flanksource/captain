-- phase: post

-- Delete guards replace a host's ON DELETE RESTRICT foreign keys onto Captain
-- rows (see 22_delete_guards.pg.hcl). A registered guard makes deleting a
-- captain_prompt_runs or captain_plans row -- directly or through a session
-- cascade -- fail while any row of the registered host column still holds its
-- id. The rejection carries SQLSTATE 23503 (foreign_key_violation) and the
-- constraint name captain_delete_guard, as the foreign key's did.

DROP TRIGGER IF EXISTS captain_prompt_runs_delete_guard_before ON public.captain_prompt_runs;
CREATE TRIGGER captain_prompt_runs_delete_guard_before
BEFORE DELETE ON public.captain_prompt_runs
FOR EACH ROW EXECUTE FUNCTION public.captain_enforce_delete_guards();

DROP TRIGGER IF EXISTS captain_plans_delete_guard_before ON public.captain_plans;
CREATE TRIGGER captain_plans_delete_guard_before
BEFORE DELETE ON public.captain_plans
FOR EACH ROW EXECUTE FUNCTION public.captain_enforce_delete_guards();

-- Registration is a host API reached through the application role, not a
-- PostgREST RPC endpoint; the trigger function is internal.
REVOKE ALL ON FUNCTION public.captain_register_delete_guard(text, text, text, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_enforce_delete_guards() FROM PUBLIC;
