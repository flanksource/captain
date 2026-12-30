CREATE TRIGGER captain_prompt_run_overview_rows_notify_insert_after
AFTER INSERT ON public.captain_prompt_run_overview_rows
FOR EACH ROW EXECUTE FUNCTION public.captain_prompt_run_overview_notify();

CREATE TRIGGER captain_prompt_run_overview_rows_notify_update_after
AFTER UPDATE ON public.captain_prompt_run_overview_rows
FOR EACH ROW
WHEN (OLD.* IS DISTINCT FROM NEW.*)
EXECUTE FUNCTION public.captain_prompt_run_overview_notify();
