CREATE OR REPLACE FUNCTION captain_notify_plan_change()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path FROM CURRENT
AS $$
BEGIN
  IF current_setting('captain.suppress_session_change', true) = 'on' THEN
    RETURN NEW;
  END IF;
  PERFORM pg_notify('captain_session_change', NEW.source_session_id::text);
  RETURN NEW;
END;
$$;

REVOKE ALL ON FUNCTION captain_notify_plan_change() FROM PUBLIC;
