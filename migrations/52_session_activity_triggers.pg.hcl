# Live session followers LISTEN on captain_session_change instead of polling.
# The payload is only the session UUID: PostgreSQL folds identical
# channel+payload notifications within one transaction, so a 10,000-message
# ingest transaction wakes each follower once, not once per row. Nothing is
# delivered for a rolled-back transaction. The notify lives here rather than in
# a second per-row trigger on the ingest hot path.
#
# Measured with track_functions = 'pl' on embedded PostgreSQL 16: ingesting
# 10,000 messages with 8 KiB parts spent 285 ms in this function when it used
# to_jsonb(NEW), versus 115 ms with direct field access. captain_sessions had
# one tuple update in both runs because ingest projects the transcript maximum
# before writing child rows; the measured amplification was trigger CPU, not
# physical session-row updates.
function "captain_touch_session_activity" {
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
      agent_activity_at timestamptz;
    BEGIN
      -- Historical backfills validate and checksum the final rows themselves.
      -- Their archive-derived activity timestamps must remain deterministic.
      IF current_setting('captain.suppress_session_change', true) = 'on' THEN
        RETURN NEW;
      END IF;

      IF pg_trigger_depth() > 1 THEN
        RETURN NEW;
      END IF;

      -- Only timestamps that represent agent work can advance last_activity_at.
      -- Write-time fallbacks would make replayed historical sessions look active
      -- and the monotonic projection could never correct them.
      CASE TG_TABLE_NAME
        WHEN 'captain_prompt_run_iterations' THEN
          SELECT r.session_id
            INTO session_id_value
            FROM public.captain_prompt_runs r
           WHERE r.id = NEW.prompt_run_id;
          agent_activity_at := NEW.started_at;
        WHEN 'captain_model_calls' THEN
          SELECT t.session_id
            INTO session_id_value
            FROM public.captain_turns t
           WHERE t.id = NEW.turn_id;
          agent_activity_at := NEW.started_at;
        WHEN 'captain_messages' THEN
          session_id_value := NEW.session_id;
          agent_activity_at := NEW.occurred_at;
        WHEN 'captain_turns' THEN
          session_id_value := NEW.session_id;
          agent_activity_at := NEW.started_at;
        WHEN 'captain_turn_requests' THEN
          session_id_value := NEW.session_id;
          agent_activity_at := NEW.resolved_at;
        WHEN 'captain_events' THEN
          session_id_value := NEW.session_id;
          agent_activity_at := NEW.occurred_at;
        WHEN 'captain_prompt_runs' THEN
          session_id_value := NEW.session_id;
          agent_activity_at := NEW.started_at;
        WHEN 'captain_artifacts' THEN
          session_id_value := NEW.session_id;
          agent_activity_at := NEW.occurred_at;
      END CASE;

      -- Above the activity guard: a message enriched in place (tool output landing
      -- on an UPDATE with an unchanged occurred_at) changes what a follower shows
      -- without advancing last_activity_at.
      IF session_id_value IS NOT NULL THEN
        PERFORM pg_notify('captain_session_change', session_id_value::text);
      END IF;

      -- Keep this as an allowlist: host telemetry, ingest bookkeeping, and any new
      -- table without an explicit activity contract must not affect idle checks.
      IF agent_activity_at IS NOT NULL AND TG_OP <> 'DELETE' AND TG_TABLE_NAME IN (
        'captain_messages',
        'captain_turns',
        'captain_turn_requests',
        'captain_model_calls',
        'captain_events',
        'captain_prompt_runs',
        'captain_prompt_run_iterations',
        'captain_artifacts'
      ) THEN
        UPDATE public.captain_sessions
           SET last_activity_at = GREATEST(last_activity_at, agent_activity_at)
         WHERE id = session_id_value
           AND (last_activity_at IS NULL OR last_activity_at < agent_activity_at);
      END IF;

      RETURN NEW;
    END;
  SQL
}
