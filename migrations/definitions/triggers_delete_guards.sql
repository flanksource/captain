CREATE TRIGGER captain_prompt_runs_delete_guard_before
BEFORE DELETE ON public.captain_prompt_runs
FOR EACH ROW EXECUTE FUNCTION public.captain_enforce_delete_guards();

CREATE TRIGGER captain_plans_delete_guard_before
BEFORE DELETE ON public.captain_plans
FOR EACH ROW EXECUTE FUNCTION public.captain_enforce_delete_guards();
