CREATE OR REPLACE FUNCTION captain_set_turn_state()
RETURNS trigger
LANGUAGE plpgsql
SET search_path FROM CURRENT
AS $$
DECLARE
  observed_at timestamptz := clock_timestamp();
BEGIN
  IF NEW.status = 'open' THEN
    NEW.started_at := COALESCE(NEW.started_at, NEW.created_at, observed_at);
    NEW.ended_at := NULL;
  ELSIF NEW.status IN ('ended', 'error', 'interrupted') THEN
    NEW.started_at := COALESCE(NEW.started_at, NEW.ended_at, NEW.created_at, observed_at);
    NEW.ended_at := COALESCE(NEW.ended_at, observed_at);
  END IF;
  RETURN NEW;
END;
$$;

REVOKE ALL ON FUNCTION captain_set_turn_state() FROM PUBLIC;
