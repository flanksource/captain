CREATE OR REPLACE FUNCTION captain_unregister_row_hook(p_target_table text, p_hook text)
RETURNS void
LANGUAGE plpgsql
SET search_path FROM CURRENT
AS $$
DECLARE
  hook_name text := COALESCE(captain_row_hook_name(to_regprocedure(p_hook)), p_hook);
BEGIN
  DELETE FROM captain_row_hooks
   WHERE target_table = p_target_table
     AND hook_function = hook_name;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'row hook % on % is not registered', hook_name, p_target_table
      USING ERRCODE = 'undefined_object';
  END IF;
END;
$$;

REVOKE ALL ON FUNCTION captain_unregister_row_hook(text, text) FROM PUBLIC;
