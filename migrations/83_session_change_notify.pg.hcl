# A session row notifies itself when its state_version advances (lifecycle,
# activity and health changes, per 51; heartbeats and activity touches do not
# advance it and stay silent) or its metadata changes (ingest projects the
# plan, todos and changed files there, sometimes with no new message to wake a
# follower; an unchanged merge compares equal and stays silent), and notifies
# its parent when it is inserted as
# a child, so a follower of the parent re-resolves its thread and finds a
# transcript row or sub-agent created after it started following.
function "captain_notify_session_change" {
  schema   = schema.public
  lang     = PLpgSQL
  return   = trigger
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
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
  SQL
}

function "captain_notify_plan_change" {
  schema   = schema.public
  lang     = PLpgSQL
  return   = trigger
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    BEGIN
      IF current_setting('captain.suppress_session_change', true) = 'on' THEN
        RETURN NEW;
      END IF;
      PERFORM pg_notify('captain_session_change', NEW.source_session_id::text);
      RETURN NEW;
    END;
  SQL
}

# Appending a revision is how a plan's content changes, and it writes only
# captain_plan_revisions: the plan row is locked, never updated.
function "captain_notify_plan_revision_change" {
  schema   = schema.public
  lang     = PLpgSQL
  return   = trigger
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      session_id_value uuid;
    BEGIN
      IF current_setting('captain.suppress_session_change', true) = 'on' THEN
        RETURN NEW;
      END IF;
      SELECT p.source_session_id
        INTO STRICT session_id_value
        FROM public.captain_plans p
       WHERE p.id = NEW.plan_id;
      PERFORM pg_notify('captain_session_change', session_id_value::text);
      RETURN NEW;
    END;
  SQL
}
