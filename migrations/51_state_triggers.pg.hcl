function "captain_set_updated_at" {
  schema = schema.public
  lang   = PLpgSQL
  return = trigger
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    BEGIN
      NEW.updated_at := clock_timestamp();
      RETURN NEW;
    END;
  SQL
}

function "captain_set_session_state" {
  schema = schema.public
  lang   = PLpgSQL
  return = trigger
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      observed_at timestamptz := clock_timestamp();
    BEGIN
      IF TG_OP = 'UPDATE' THEN
        IF ROW(
          NEW.lifecycle_status,
          NEW.activity_state,
          NEW.health_state,
          NEW.state_reason
        ) IS DISTINCT FROM ROW(
          OLD.lifecycle_status,
          OLD.activity_state,
          OLD.health_state,
          OLD.state_reason
        ) THEN
          NEW.state_version := OLD.state_version + 1;
          NEW.state_observed_at := observed_at;
        ELSE
          NEW.state_version := OLD.state_version;
          NEW.state_observed_at := OLD.state_observed_at;
        END IF;
      END IF;

      IF NEW.lifecycle_status = 'running' THEN
        NEW.started_at := COALESCE(NEW.started_at, NEW.created_at, observed_at);
        NEW.ended_at := NULL;
      ELSIF NEW.lifecycle_status IN ('succeeded', 'partial', 'failed', 'cancelled', 'interrupted') THEN
        NEW.started_at := COALESCE(NEW.started_at, NEW.ended_at, NEW.created_at, observed_at);
        NEW.ended_at := COALESCE(NEW.ended_at, observed_at);
      END IF;

      RETURN NEW;
    END;
  SQL
}

function "captain_set_prompt_run_state" {
  schema = schema.public
  lang   = PLpgSQL
  return = trigger
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      observed_at timestamptz := clock_timestamp();
    BEGIN
      IF TG_OP = 'UPDATE' THEN
        IF ROW(
          NEW.phase,
          NEW.state,
          NEW.current_iteration,
          NEW.execution_session_id,
          NEW.rendered_spec,
          NEW.runtime,
          NEW.result_text,
          NEW.result_json,
          NEW.error
        ) IS DISTINCT FROM ROW(
          OLD.phase,
          OLD.state,
          OLD.current_iteration,
          OLD.execution_session_id,
          OLD.rendered_spec,
          OLD.runtime,
          OLD.result_text,
          OLD.result_json,
          OLD.error
        ) THEN
          NEW.version := OLD.version + 1;
        ELSE
          NEW.version := OLD.version;
        END IF;
      END IF;

      IF NEW.state IN ('running', 'waiting') THEN
        NEW.started_at := COALESCE(NEW.started_at, NEW.created_at, observed_at);
        NEW.finished_at := NULL;
      ELSIF NEW.state IN ('succeeded', 'failed', 'cancelled') THEN
        NEW.started_at := COALESCE(NEW.started_at, NEW.finished_at, NEW.created_at, observed_at);
        NEW.finished_at := COALESCE(NEW.finished_at, observed_at);
      END IF;

      RETURN NEW;
    END;
  SQL
}

function "captain_set_prompt_iteration_state" {
  schema = schema.public
  lang   = PLpgSQL
  return = trigger
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      observed_at timestamptz := clock_timestamp();
    BEGIN
      IF NEW.state = 'running' THEN
        NEW.started_at := COALESCE(NEW.started_at, NEW.created_at, observed_at);
        NEW.finished_at := NULL;
      ELSIF NEW.state IN ('succeeded', 'failed', 'cancelled') THEN
        NEW.started_at := COALESCE(NEW.started_at, NEW.finished_at, NEW.created_at, observed_at);
        NEW.finished_at := COALESCE(NEW.finished_at, observed_at);
      END IF;
      RETURN NEW;
    END;
  SQL
}

function "captain_set_turn_state" {
  schema = schema.public
  lang   = PLpgSQL
  return = trigger
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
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
  SQL
}

function "captain_set_model_call_state" {
  schema = schema.public
  lang   = PLpgSQL
  return = trigger
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      observed_at timestamptz := clock_timestamp();
    BEGIN
      IF NEW.status = 'running' THEN
        NEW.started_at := COALESCE(NEW.started_at, NEW.created_at, observed_at);
        NEW.ended_at := NULL;
      ELSIF NEW.status IN ('succeeded', 'failed', 'cancelled') THEN
        NEW.started_at := COALESCE(NEW.started_at, NEW.ended_at, NEW.created_at, observed_at);
        NEW.ended_at := COALESCE(NEW.ended_at, observed_at);
      END IF;
      RETURN NEW;
    END;
  SQL
}

function "captain_set_turn_request_state" {
  schema = schema.public
  lang   = PLpgSQL
  return = trigger
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    BEGIN
      IF TG_OP = 'UPDATE' THEN
        IF ROW(
          NEW.state,
          NEW.response,
          NEW.resolved_by,
          NEW.reason
        ) IS DISTINCT FROM ROW(
          OLD.state,
          OLD.response,
          OLD.resolved_by,
          OLD.reason
        ) THEN
          NEW.version := OLD.version + 1;
        ELSE
          NEW.version := OLD.version;
        END IF;
      END IF;

      IF NEW.state = 'pending' THEN
        NEW.resolved_at := NULL;
      ELSE
        NEW.resolved_at := COALESCE(NEW.resolved_at, clock_timestamp());
        IF NEW.resolved_at < NEW.created_at THEN
          NEW.created_at := NEW.resolved_at;
        END IF;
      END IF;
      RETURN NEW;
    END;
  SQL
}

function "captain_set_plan_state" {
  schema = schema.public
  lang   = PLpgSQL
  return = trigger
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    BEGIN
      IF TG_OP = 'INSERT' THEN
        IF NEW.approval_state IN ('approved', 'rejected') THEN
          NEW.approval_created_at := COALESCE(NEW.approval_created_at, clock_timestamp());
        ELSIF NEW.approval_state = 'revision_requested' THEN
          NEW.feedback_at := COALESCE(NEW.feedback_at, clock_timestamp());
        END IF;
      ELSIF NEW.approval_state IS DISTINCT FROM OLD.approval_state THEN
        IF NEW.approval_state IN ('approved', 'rejected') THEN
          NEW.approval_created_at := COALESCE(NEW.approval_created_at, clock_timestamp());
        ELSIF NEW.approval_state = 'revision_requested' THEN
          NEW.feedback_at := COALESCE(NEW.feedback_at, clock_timestamp());
        END IF;
      END IF;
      RETURN NEW;
    END;
  SQL
}

function "captain_sync_prompt_run_iteration" {
  schema   = schema.public
  lang     = PLpgSQL
  return   = trigger
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    BEGIN
      UPDATE public.captain_prompt_runs
         SET current_iteration = GREATEST(current_iteration, NEW.iteration)
       WHERE id = NEW.prompt_run_id
         AND current_iteration < NEW.iteration;
      RETURN NEW;
    END;
  SQL
}
