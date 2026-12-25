CREATE OR REPLACE FUNCTION captain_sync_prompt_run_iteration()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path FROM CURRENT
AS $$
BEGIN
  UPDATE captain_prompt_runs
     SET current_iteration = GREATEST(current_iteration, NEW.iteration)
   WHERE id = NEW.prompt_run_id
     AND current_iteration < NEW.iteration;
  RETURN NEW;
END;
$$;

REVOKE ALL ON FUNCTION captain_sync_prompt_run_iteration() FROM PUBLIC;
