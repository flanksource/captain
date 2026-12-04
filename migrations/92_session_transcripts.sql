-- phase: post
-- dependsOn: 83_session_change_notify.sql, 91_overview_queue.sql

-- Session transcripts live in the transcript object store; the
-- captain_session_transcripts row (43) points at one session's current
-- generation. Moving that pointer is how a transcript changes, so it carries
-- what message writes used to: the activity touch and captain_session_change
-- notification (83's function), and the overview recompute (91's queue).

DROP TRIGGER IF EXISTS captain_session_transcripts_activity_after ON public.captain_session_transcripts;
CREATE TRIGGER captain_session_transcripts_activity_after
AFTER INSERT OR UPDATE ON public.captain_session_transcripts
FOR EACH ROW EXECUTE FUNCTION public.captain_touch_session_activity();

DO $$
DECLARE
  event text;
  trigger_name text;
BEGIN
  FOREACH event IN ARRAY ARRAY['INSERT', 'UPDATE', 'DELETE'] LOOP
    trigger_name := 'captain_session_transcripts_overview_queue_' || lower(event) || '_after';
    EXECUTE format('DROP TRIGGER IF EXISTS %I ON public.captain_session_transcripts', trigger_name);
    EXECUTE format(
      'CREATE TRIGGER %I AFTER %s ON public.captain_session_transcripts REFERENCING %s FOR EACH STATEMENT EXECUTE FUNCTION public.captain_overview_queue(%L, %L)',
      trigger_name, event,
      CASE event
        WHEN 'INSERT' THEN 'NEW TABLE AS new_rows'
        WHEN 'UPDATE' THEN 'OLD TABLE AS old_rows NEW TABLE AS new_rows'
        ELSE 'OLD TABLE AS old_rows'
      END,
      'session', 'c.session_id');
  END LOOP;
END;
$$;

-- A deleted pointer (its session was deleted) leaves the session's objects
-- behind; queue them for the sweep, which deletes them from the store.
CREATE OR REPLACE FUNCTION public.captain_session_transcripts_garbage()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
BEGIN
  INSERT INTO public.captain_transcript_garbage (prefix)
  VALUES ('sessions/' || OLD.session_id::text || '/')
  ON CONFLICT (prefix) DO NOTHING;
  RETURN OLD;
END;
$$;

DROP TRIGGER IF EXISTS captain_session_transcripts_garbage_after ON public.captain_session_transcripts;
CREATE TRIGGER captain_session_transcripts_garbage_after
AFTER DELETE ON public.captain_session_transcripts
FOR EACH ROW EXECUTE FUNCTION public.captain_session_transcripts_garbage();

REVOKE ALL ON FUNCTION public.captain_session_transcripts_garbage() FROM PUBLIC;
