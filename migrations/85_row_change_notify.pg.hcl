# captain_row_change: the host-facing change feed for the rows a host projects
# Captain execution from. Hosts LISTEN here (database.ListenRowChanges) instead
# of installing their own triggers on Captain's tables.
#
# Contract. Every committed INSERT, UPDATE and DELETE of a row in
# captain_sessions, captain_prompt_runs, captain_turn_requests and
# captain_prompt_run_iterations -- including a row removed by a cascade --
# sends one JSON object:
#
#   table          the Captain table name
#   op             INSERT | UPDATE | DELETE
#   id             the row's id
#   sessionId      captain_sessions: id; captain_prompt_runs and
#                  captain_turn_requests: session_id; absent otherwise
#   rootSessionId  captain_sessions: root_session_id, or id for a root;
#                  captain_prompt_runs: root_session_id; absent otherwise
#   promptRunId    captain_prompt_runs: id; captain_turn_requests (when set)
#                  and captain_prompt_run_iterations: prompt_run_id
#
# The payload is identity only, never a timestamp or state, so PostgreSQL
# folds the identical notifications one transaction sends for the same row
# into one: a listener re-reads the row it is told about. An UPDATE that moves
# a row between sessions or runs notifies the old and the new identity. A
# rolled-back transaction delivers nothing, and nothing is delivered while no
# LISTEN is active, so a listener re-reads everything it projects whenever its
# LISTEN is (re)established. TRUNCATE is not notified.
#
# captain.suppress_session_change does not silence this channel: it keeps
# historical backfills from waking transcript followers, whereas a host's
# projection of a backfilled run must still see it.
function "captain_notify_row_identity" {
  schema = schema.public
  lang   = SQL
  arg "p_table" {
    type = text
  }
  arg "p_op" {
    type = text
  }
  arg "p_id" {
    type = uuid
  }
  arg "p_session_id" {
    type = uuid
  }
  arg "p_root_session_id" {
    type = uuid
  }
  arg "p_prompt_run_id" {
    type = uuid
  }
  return   = void
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    SELECT pg_notify('captain_row_change', jsonb_strip_nulls(jsonb_build_object(
      'table', p_table,
      'op', p_op,
      'id', p_id,
      'sessionId', p_session_id,
      'rootSessionId', p_root_session_id,
      'promptRunId', p_prompt_run_id
    ))::text);
  SQL
}

# Each table's identity is read in its own branch, as 83 does, so a column
# reference is only ever planned against the row type that has it.
function "captain_notify_row_change" {
  schema   = schema.public
  lang     = PLpgSQL
  return   = trigger
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    BEGIN
      CASE TG_TABLE_NAME
        WHEN 'captain_sessions' THEN
          IF TG_OP <> 'INSERT' THEN
            PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
              OLD.id, OLD.id, COALESCE(OLD.root_session_id, OLD.id), NULL);
          END IF;
          IF TG_OP <> 'DELETE' THEN
            PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
              NEW.id, NEW.id, COALESCE(NEW.root_session_id, NEW.id), NULL);
          END IF;
        WHEN 'captain_prompt_runs' THEN
          IF TG_OP <> 'INSERT' THEN
            PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
              OLD.id, OLD.session_id, OLD.root_session_id, OLD.id);
          END IF;
          IF TG_OP <> 'DELETE' THEN
            PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
              NEW.id, NEW.session_id, NEW.root_session_id, NEW.id);
          END IF;
        WHEN 'captain_turn_requests' THEN
          IF TG_OP <> 'INSERT' THEN
            PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
              OLD.id, OLD.session_id, NULL, OLD.prompt_run_id);
          END IF;
          IF TG_OP <> 'DELETE' THEN
            PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
              NEW.id, NEW.session_id, NULL, NEW.prompt_run_id);
          END IF;
        WHEN 'captain_prompt_run_iterations' THEN
          IF TG_OP <> 'INSERT' THEN
            PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
              OLD.id, NULL, NULL, OLD.prompt_run_id);
          END IF;
          IF TG_OP <> 'DELETE' THEN
            PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
              NEW.id, NULL, NULL, NEW.prompt_run_id);
          END IF;
      END CASE;
      RETURN NULL;
    END;
  SQL
}
