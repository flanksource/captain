CREATE OR REPLACE FUNCTION captain_notify_session_change()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path FROM CURRENT
AS $$
BEGIN
  IF current_setting('captain.suppress_session_change', true) = 'on' THEN
    RETURN NEW;
  END IF;
  IF TG_OP = 'INSERT' THEN
    PERFORM pg_notify('captain_session_change', NEW.parent_session_id::text);
  ELSE
    PERFORM pg_notify('captain_session_change', NEW.id::text);
  END IF;
  RETURN NEW;
END;
$$;

REVOKE ALL ON FUNCTION captain_notify_session_change() FROM PUBLIC;
