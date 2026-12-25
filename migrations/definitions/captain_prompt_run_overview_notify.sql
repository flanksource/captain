CREATE OR REPLACE FUNCTION captain_prompt_run_overview_notify()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path FROM CURRENT
AS $$
BEGIN
  -- Row hooks registered on this table (90) see the run once its overview row
  -- has settled at commit (91), which a hook on captain_prompt_runs (a row
  -- trigger, fired during the statement) does not.
  PERFORM captain_call_row_hooks(TG_TABLE_NAME, TG_OP,
    ARRAY[NEW.id, NEW.session_id, NEW.root_session_id, NEW.id]);
  PERFORM pg_notify('captain_prompt_run_overview_change', NEW.id::text);
  RETURN NULL;
END;
$$;

REVOKE ALL ON FUNCTION captain_prompt_run_overview_notify() FROM PUBLIC;
