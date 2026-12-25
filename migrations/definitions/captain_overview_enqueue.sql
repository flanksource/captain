CREATE OR REPLACE FUNCTION captain_overview_enqueue(p_kind text, p_ids uuid[])
RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path FROM CURRENT
AS $$
  INSERT INTO captain_overview_pending (txid, kind, id)
  SELECT DISTINCT pg_current_xact_id(), p_kind, queued.id
  FROM unnest(p_ids) AS queued(id)
  WHERE queued.id IS NOT NULL
  ON CONFLICT DO NOTHING
$$;

REVOKE ALL ON FUNCTION captain_overview_enqueue(text, uuid[]) FROM PUBLIC;
