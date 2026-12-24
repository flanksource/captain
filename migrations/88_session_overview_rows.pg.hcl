table "captain_session_overview_rows" {
  schema  = schema.public
  comment = "Trigger-maintained captain_session_overview_compute rows. UNLOGGED: captain_session_overview_ensure() refills it after crash recovery."
  column "id" {
    null = false
    type = uuid
  }
  column "provider_session_id" {
    null = true
    type = text
  }
  column "source" {
    null = true
    type = text
  }
  column "provider" {
    null = true
    type = text
  }
  column "host_id" {
    null = true
    type = text
  }
  column "parent_session_id" {
    null = true
    type = uuid
  }
  column "root_session_id" {
    null = true
    type = uuid
  }
  column "thread_id" {
    null = true
    type = uuid
  }
  column "path" {
    null = true
    type = text
  }
  column "history_file" {
    null = true
    type = text
  }
  column "source_kind" {
    null = true
    type = text
  }
  column "parser_version" {
    null = true
    type = integer
  }
  column "project" {
    null = true
    type = text
  }
  column "cwd" {
    null = true
    type = text
  }
  column "title" {
    null = true
    type = text
  }
  column "initial_prompt" {
    null = true
    type = text
  }
  column "slug" {
    null = true
    type = text
  }
  column "agent_type" {
    null = true
    type = text
  }
  column "description" {
    null = true
    type = text
  }
  column "cli_version" {
    null = true
    type = text
  }
  column "lifecycle_status" {
    null = true
    type = enum.captain_session_lifecycle_status
  }
  column "activity_state" {
    null = true
    type = enum.captain_session_activity_state
  }
  column "health_state" {
    null = true
    type = enum.captain_session_health_state
  }
  column "state_reason" {
    null = true
    type = text
  }
  column "state_version" {
    null = true
    type = bigint
  }
  column "state_observed_at" {
    null = true
    type = timestamptz
  }
  column "git" {
    null = true
    type = jsonb
  }
  column "metadata" {
    null = true
    type = jsonb
  }
  column "started_at" {
    null = true
    type = timestamptz
  }
  column "ended_at" {
    null = true
    type = timestamptz
  }
  column "last_activity_at" {
    null = true
    type = timestamptz
  }
  column "created_at" {
    null = true
    type = timestamptz
  }
  column "updated_at" {
    null = true
    type = timestamptz
  }
  column "process_id" {
    null = true
    type = uuid
  }
  column "pid" {
    null = true
    type = bigint
  }
  column "process_status" {
    null = true
    type = text
  }
  column "command" {
    null = true
    type = text
  }
  column "process_cwd" {
    null = true
    type = text
  }
  column "surface" {
    null = true
    type = jsonb
  }
  column "process_started_at" {
    null = true
    type = timestamptz
  }
  column "last_heartbeat_at" {
    null = true
    type = timestamptz
  }
  column "lease_owner" {
    null = true
    type = text
  }
  column "lease_expires_at" {
    null = true
    type = timestamptz
  }
  column "process_ended_at" {
    null = true
    type = timestamptz
  }
  column "process_active" {
    null = true
    type = boolean
  }
  column "message_count" {
    null = true
    type = bigint
  }
  column "tool_call_count" {
    null = true
    type = bigint
  }
  column "event_count" {
    null = true
    type = bigint
  }
  column "turn_count" {
    null = true
    type = bigint
  }
  column "model_call_count" {
    null = true
    type = bigint
  }
  column "agent_count" {
    null = true
    type = bigint
  }
  column "prompt_run_count" {
    null = true
    type = bigint
  }
  column "plan_count" {
    null = true
    type = bigint
  }
  column "pending_request_count" {
    null = true
    type = bigint
  }
  column "approved_request_count" {
    null = true
    type = bigint
  }
  column "denied_request_count" {
    null = true
    type = bigint
  }
  column "file_read_count" {
    null = true
    type = bigint
  }
  column "file_written_count" {
    null = true
    type = bigint
  }
  column "model" {
    null = true
    type = text
  }
  column "model_provider" {
    null = true
    type = text
  }
  column "model_mode" {
    null = true
    type = text
  }
  column "effort" {
    null = true
    type = text
  }
  column "context_tokens" {
    null = true
    type = bigint
  }
  column "context_window_tokens" {
    null = true
    type = bigint
  }
  column "context_free_percent" {
    null = true
    type = integer
  }
  column "input_tokens" {
    null = true
    type = bigint
  }
  column "output_tokens" {
    null = true
    type = bigint
  }
  column "reasoning_tokens" {
    null = true
    type = bigint
  }
  column "cache_read_tokens" {
    null = true
    type = bigint
  }
  column "cache_write_tokens" {
    null = true
    type = bigint
  }
  column "total_tokens" {
    null = true
    type = bigint
  }
  column "cost_usd" {
    null = true
    type = numeric
  }
  column "process_source" {
    null = true
    type = text
  }
  column "cpu_percent" {
    null = true
    type = numeric(6, 2)
  }
  column "memory_percent" {
    null = true
    type = numeric(6, 2)
  }
  column "memory_rss_bytes" {
    null = true
    type = bigint
  }
  column "process_sampled_at" {
    null = true
    type = timestamptz
  }
  column "execution_mode" {
    null = true
    type = text
  }
  column "provider_cost_usd" {
    null = true
    type = numeric
  }
  column "input_cost" {
    null = true
    type = numeric
  }
  column "output_cost" {
    null = true
    type = numeric
  }
  column "reasoning_cost" {
    null = true
    type = numeric
  }
  column "cache_read_cost" {
    null = true
    type = numeric
  }
  column "cache_write_cost" {
    null = true
    type = numeric
  }
  column "claude_cli_cost_usd" {
    null = true
    type = numeric(20, 8)
  }
  column "claude_cli_cost_observed_at" {
    null = true
    type = timestamptz
  }
  column "parent_relation" {
    null = true
    type = text
  }
  column "source_path_present" {
    null = true
    type = boolean
  }
  column "execution_run_count" {
    null = true
    type = bigint
  }
  column "activity_at" {
    null = true
    type = timestamptz
    as {
      expr = "COALESCE(last_activity_at, started_at, created_at)"
      type = STORED
    }
  }
  column "search_text" {
    null = true
    type = text
  }

  primary_key {
    columns = [column.id]
  }

  foreign_key "captain_session_overview_rows_id_fkey" {
    columns     = [column.id]
    ref_columns = [table.captain_sessions.column.id]
    on_update   = NO_ACTION
    on_delete   = CASCADE
  }

  index "captain_session_overview_rows_activity_idx" {
    on {
      column = column.activity_at
      desc   = true
    }
    on {
      column = column.id
      desc   = true
    }
  }

  index "captain_session_overview_rows_source_activity_idx" {
    on {
      column = column.source
    }
    on {
      column = column.activity_at
      desc   = true
    }
  }

  index "captain_session_overview_rows_project_activity_idx" {
    on {
      column = column.project
    }
    on {
      column = column.activity_at
      desc   = true
    }
  }

  index "captain_session_overview_rows_cwd_idx" {
    on {
      column = column.cwd
      ops    = "text_pattern_ops"
    }
  }

  index "captain_session_overview_rows_live_idx" {
    on {
      column = column.activity_at
      desc   = true
    }
    on {
      column = column.id
      desc   = true
    }
    where = "process_active"
  }

  # Identity and thread lookups read the overview rows, not captain_sessions, so
  # they need the same provider-id and parent indexes the base table carries.
  index "captain_session_overview_rows_provider_session_id_idx" {
    on {
      column = column.provider_session_id
      ops    = "text_pattern_ops"
    }
    where = "provider_session_id IS NOT NULL"
  }

  index "captain_session_overview_rows_parent_session_id_idx" {
    on {
      column = column.parent_session_id
    }
    on {
      column = column.parent_relation
    }
    where = "parent_session_id IS NOT NULL"
  }
}

# One predicate for "this message part is a tool call", shared by the compute
# view and the message triggers.
function "captain_message_tool_call_count" {
  schema = schema.public
  lang   = SQL
  arg "parts" {
    type = jsonb
  }
  return     = bigint
  volatility = IMMUTABLE
  parallel   = SAFE
  config_params {
    search_path = "pg_catalog"
  }
  body = <<-SQL
    SELECT count(*)
    FROM jsonb_array_elements(CASE WHEN jsonb_typeof(parts) = 'array' THEN parts ELSE '[]'::jsonb END) part
    WHERE (part ->> 'type' = 'dynamic-tool' OR part ->> 'type' LIKE 'tool-%')
      AND COALESCE(part ->> 'toolName', '') <> ''
  SQL
}

# Columns chosen by "latest"/"current" rules rather than sums, joined into
# captain_session_overview_compute below.
view "captain_session_overview_selections" {
  schema  = schema.public
  comment = "Selection columns of captain_session_overview_compute; recomputed per session by the overview triggers."
  body    = <<-SQL
    SELECT
      s.id,
      COALESCE(source.path, s.path) AS history_file,
      source.source_kind,
      source.parser_version,
      process.id AS process_id,
      process.pid,
      process.status AS process_status,
      process.command,
      process.cwd AS process_cwd,
      process.surface,
      process.process_started_at,
      process.last_heartbeat_at,
      process.lease_owner,
      process.lease_expires_at,
      process.ended_at AS process_ended_at,
      process.id IS NOT NULL AND process.ended_at IS NULL AS process_active,
      process.source AS process_source,
      process.cpu_percent,
      process.memory_percent,
      process.memory_rss_bytes,
      process.sampled_at AS process_sampled_at,
      COALESCE(agent_stats.agent_count, 1) AS agent_count,
      latest_call.model,
      latest_call.provider AS model_provider,
      latest_call.mode AS model_mode,
      latest_call.effort,
      CASE WHEN latest_call.context_free_percent IS NOT NULL THEN latest_call.context_tokens END AS context_tokens,
      CASE WHEN latest_call.context_free_percent IS NOT NULL THEN latest_call.context_window_tokens END AS context_window_tokens,
      latest_call.context_free_percent,
      latest_run.execution_mode,
      -- The session list hides inactive empty sessions; a registered transcript
      -- with a path is content.
      EXISTS (
        SELECT 1 FROM public.captain_session_sources src
        WHERE src.session_id = s.id AND NULLIF(btrim(src.path), '') IS NOT NULL
      ) AS source_path_present
    FROM public.captain_sessions s
    LEFT JOIN LATERAL (
      SELECT p.*
      FROM public.captain_session_processes p
      WHERE p.session_id = s.id
        AND p.ended_at IS NULL
      ORDER BY COALESCE(p.last_heartbeat_at, p.process_started_at) DESC, p.id DESC
      LIMIT 1
    ) process ON true
    LEFT JOIN LATERAL (
      SELECT src.path, src.source_kind, src.parser_version
      FROM public.captain_session_sources src
      WHERE src.session_id = s.id
      ORDER BY src.updated_at DESC, src.id DESC
      LIMIT 1
    ) source ON true
    LEFT JOIN LATERAL (
      SELECT c.model, c.provider, c.mode, c.effort, c.context_tokens, c.context_window_tokens, c.context_free_percent
      FROM public.captain_turns t
      JOIN public.captain_model_calls c ON c.turn_id = t.id
      WHERE t.session_id = s.id
      -- c.id breaks the tie the old view left to scan order, so the incremental
      -- and rebuilt rows always pick the same call.
      ORDER BY COALESCE(c.ended_at, c.started_at, c.created_at) DESC, c.call_index DESC, c.id DESC
      LIMIT 1
    ) latest_call ON true
    LEFT JOIN LATERAL (
      WITH RECURSIVE agents AS (
        SELECT child.id
        FROM public.captain_sessions child
        WHERE child.root_session_id = s.id
          AND (
            (child.parent_session_id = s.id AND child.parent_relation = 'agent')
            OR (child.parent_session_id IS NULL AND child.parent_relation IS NULL)
          )
        UNION ALL
        SELECT child.id
        FROM public.captain_sessions child
        JOIN agents parent ON child.parent_session_id = parent.id
        WHERE child.parent_relation = 'agent'
      )
      SELECT count(*)::bigint + 1 AS agent_count
      FROM agents
    ) agent_stats ON true
    LEFT JOIN LATERAL (
      SELECT NULLIF(r.runtime ->> 'mode', '') AS execution_mode
      FROM public.captain_prompt_runs r
      WHERE r.session_id = s.id
      ORDER BY COALESCE(r.finished_at, r.started_at, r.created_at) DESC, r.id DESC
      LIMIT 1
    ) latest_run ON true
  SQL
}

# The full overview row, minus the clock-dependent duration_seconds. Its column
# order is captain_session_overview_rows' leading columns.
view "captain_session_overview_compute" {
  schema  = schema.public
  comment = "Authoritative aggregate definition of captain_session_overview_rows; read only by rebuilds and tests."
  body    = <<-SQL
    SELECT
      s.id,
      s.provider_session_id,
      s.source,
      s.provider,
      s.host_id,
      s.parent_session_id,
      s.root_session_id,
      COALESCE(s.root_session_id, s.id) AS thread_id,
      s.path,
      sel.history_file,
      sel.source_kind,
      sel.parser_version,
      s.project,
      s.cwd,
      s.title,
      s.initial_prompt,
      s.slug,
      s.agent_type,
      s.description,
      s.cli_version,
      s.lifecycle_status,
      s.activity_state,
      s.health_state,
      s.state_reason,
      s.state_version,
      s.state_observed_at,
      s.git,
      s.metadata,
      s.started_at,
      s.ended_at,
      s.last_activity_at,
      s.created_at,
      s.updated_at,
      sel.process_id,
      sel.pid,
      sel.process_status,
      sel.command,
      sel.process_cwd,
      sel.surface,
      sel.process_started_at,
      sel.last_heartbeat_at,
      sel.lease_owner,
      sel.lease_expires_at,
      sel.process_ended_at,
      sel.process_active,
      COALESCE(message_stats.message_count, 0) AS message_count,
      COALESCE(message_stats.tool_call_count, 0) AS tool_call_count,
      COALESCE(event_stats.event_count, 0) AS event_count,
      COALESCE(call_stats.turn_count, 0) AS turn_count,
      COALESCE(call_stats.model_call_count, 0) AS model_call_count,
      sel.agent_count,
      COALESCE(prompt_stats.prompt_run_count, 0) AS prompt_run_count,
      COALESCE(plan_stats.plan_count, 0) AS plan_count,
      COALESCE(request_stats.pending_request_count, 0) AS pending_request_count,
      COALESCE(request_stats.approved_request_count, 0) AS approved_request_count,
      COALESCE(request_stats.denied_request_count, 0) AS denied_request_count,
      COALESCE(file_stats.file_read_count, 0) AS file_read_count,
      COALESCE(file_stats.file_written_count, 0) AS file_written_count,
      sel.model,
      sel.model_provider,
      sel.model_mode,
      sel.effort,
      sel.context_tokens,
      sel.context_window_tokens,
      sel.context_free_percent,
      COALESCE(call_stats.input_tokens, 0) AS input_tokens,
      COALESCE(call_stats.output_tokens, 0) AS output_tokens,
      COALESCE(call_stats.reasoning_tokens, 0) AS reasoning_tokens,
      COALESCE(call_stats.cache_read_tokens, 0) AS cache_read_tokens,
      COALESCE(call_stats.cache_write_tokens, 0) AS cache_write_tokens,
      COALESCE(call_stats.input_tokens, 0)
        + COALESCE(call_stats.output_tokens, 0)
        + COALESCE(call_stats.reasoning_tokens, 0)
        + COALESCE(call_stats.cache_read_tokens, 0)
        + COALESCE(call_stats.cache_write_tokens, 0) AS total_tokens,
      COALESCE(call_stats.cost_usd, 0::numeric) AS cost_usd,
      sel.process_source,
      sel.cpu_percent,
      sel.memory_percent,
      sel.memory_rss_bytes,
      sel.process_sampled_at,
      sel.execution_mode,
      COALESCE(call_stats.provider_cost_usd, 0::numeric) AS provider_cost_usd,
      COALESCE(call_stats.input_cost, 0::numeric) AS input_cost,
      COALESCE(call_stats.output_cost, 0::numeric) AS output_cost,
      COALESCE(call_stats.reasoning_cost, 0::numeric) AS reasoning_cost,
      COALESCE(call_stats.cache_read_cost, 0::numeric) AS cache_read_cost,
      COALESCE(call_stats.cache_write_cost, 0::numeric) AS cache_write_cost,
      s.claude_cli_cost_usd,
      s.claude_cli_cost_observed_at,
      s.parent_relation,
      -- Not part of the view: the session list's inactive-empty filter.
      sel.source_path_present,
      COALESCE(execution_stats.execution_run_count, 0) AS execution_run_count
    FROM public.captain_sessions s
    JOIN public.captain_session_overview_selections sel ON sel.id = s.id
    LEFT JOIN LATERAL (
      SELECT
        count(*)::bigint AS message_count,
        COALESCE(sum(public.captain_message_tool_call_count(m.parts)), 0)::bigint AS tool_call_count
      FROM public.captain_messages m
      WHERE m.session_id = s.id
    ) message_stats ON true
    LEFT JOIN LATERAL (
      SELECT count(*)::bigint AS event_count
      FROM public.captain_events e
      WHERE e.session_id = s.id
    ) event_stats ON true
    LEFT JOIN LATERAL (
      SELECT
        count(DISTINCT t.id)::bigint AS turn_count,
        count(c.id)::bigint AS model_call_count,
        COALESCE(sum(c.input_tokens), 0)::bigint AS input_tokens,
        COALESCE(sum(c.output_tokens), 0)::bigint AS output_tokens,
        COALESCE(sum(c.reasoning_tokens), 0)::bigint AS reasoning_tokens,
        COALESCE(sum(c.cache_read_tokens), 0)::bigint AS cache_read_tokens,
        COALESCE(sum(c.cache_write_tokens), 0)::bigint AS cache_write_tokens,
        COALESCE(sum(
          CASE
            WHEN c.provider_cost_usd > 0 THEN c.provider_cost_usd
            ELSE c.input_cost + c.output_cost + c.reasoning_cost + c.cache_read_cost + c.cache_write_cost
          END
        ) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS cost_usd,
        COALESCE(sum(c.provider_cost_usd) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS provider_cost_usd,
        COALESCE(sum(c.input_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS input_cost,
        COALESCE(sum(c.output_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS output_cost,
        COALESCE(sum(c.reasoning_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS reasoning_cost,
        COALESCE(sum(c.cache_read_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS cache_read_cost,
        COALESCE(sum(c.cache_write_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS cache_write_cost
      FROM public.captain_turns t
      LEFT JOIN public.captain_model_calls c ON c.turn_id = t.id
      WHERE t.session_id = s.id
    ) call_stats ON true
    LEFT JOIN LATERAL (
      SELECT count(*)::bigint AS prompt_run_count
      FROM public.captain_prompt_runs r
      WHERE r.session_id = s.id
    ) prompt_stats ON true
    LEFT JOIN LATERAL (
      SELECT count(*)::bigint AS execution_run_count
      FROM public.captain_prompt_runs r
      WHERE r.execution_session_id = s.id
    ) execution_stats ON true
    LEFT JOIN LATERAL (
      SELECT count(*)::bigint AS plan_count
      FROM public.captain_plans p
      WHERE p.source_session_id = s.id
    ) plan_stats ON true
    LEFT JOIN LATERAL (
      SELECT
        count(*) FILTER (WHERE r.state = 'pending')::bigint AS pending_request_count,
        count(*) FILTER (WHERE r.state IN ('approved', 'answered'))::bigint AS approved_request_count,
        count(*) FILTER (WHERE r.state = 'denied')::bigint AS denied_request_count
      FROM public.captain_turn_requests r
      WHERE r.session_id = s.id AND r.kind <> 'prompt'
    ) request_stats ON true
    LEFT JOIN LATERAL (
      SELECT
        count(*) FILTER (WHERE a.kind = 'file.read')::bigint AS file_read_count,
        count(*) FILTER (WHERE a.kind IN ('file.write', 'file.edit', 'file.delete'))::bigint AS file_written_count
      FROM public.captain_artifacts a
      WHERE a.session_id = s.id
        AND a.kind LIKE 'file.%'
    ) file_stats ON true
  SQL
}

# The session list's free-text search matches against these columns.
function "captain_session_overview_rows_search_text" {
  schema = schema.public
  lang   = PLpgSQL
  return = trigger
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    BEGIN
      NEW.search_text := concat_ws(' ', NEW.id::text, NEW.provider_session_id, NEW.source, NEW.provider,
        NEW.project, NEW.cwd, NEW.title, NEW.initial_prompt, NEW.slug, NEW.cli_version,
        NEW.git ->> 'branch', NEW.model, NEW.model_provider, NEW.model_mode, NEW.effort, NEW.pid::text,
        NEW.process_status, NEW.process_cwd, NEW.command);
      RETURN NEW;
    END;
  SQL
}

# Recomputes the listed sessions (every session when ids is NULL) from
# captain_session_overview_compute and returns how many rows it wrote.
#
# Rows are first ensured to exist, then locked in id order, and only then
# computed: under READ COMMITTED the compute statement's snapshot is taken
# after any concurrent rebuild holding a row lock has committed, so the last
# rebuild to commit saw every committed write. A session deleted meanwhile has
# no row to fill and is skipped.
function "captain_session_overview_rebuild" {
  schema = schema.public
  lang   = PLpgSQL
  arg "ids" {
    type    = sql("uuid[]")
    default = sql("NULL::uuid[]")
  }
  return   = bigint
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      target uuid[];
      rebuilt bigint;
    BEGIN
      IF ids IS NULL THEN
        target := ARRAY(SELECT s.id FROM public.captain_sessions s ORDER BY s.id);
      ELSE
        target := ARRAY(SELECT DISTINCT i FROM unnest(ids) i WHERE i IS NOT NULL ORDER BY i);
      END IF;

      INSERT INTO public.captain_session_overview_rows (id)
      SELECT s.id FROM public.captain_sessions s WHERE s.id = ANY (target) ORDER BY s.id
      ON CONFLICT (id) DO NOTHING;

      PERFORM 1 FROM public.captain_session_overview_rows o
      WHERE o.id = ANY (target) ORDER BY o.id FOR UPDATE;

      UPDATE public.captain_session_overview_rows o
         SET (id, provider_session_id, source, provider, host_id, parent_session_id, root_session_id,
              thread_id, path, history_file, source_kind, parser_version, project, cwd, title,
              initial_prompt, slug, agent_type, description, cli_version, lifecycle_status,
              activity_state, health_state, state_reason, state_version, state_observed_at, git,
              metadata, started_at, ended_at, last_activity_at, created_at, updated_at, process_id,
              pid, process_status, command, process_cwd, surface, process_started_at,
              last_heartbeat_at, lease_owner, lease_expires_at, process_ended_at, process_active,
              message_count, tool_call_count, event_count, turn_count, model_call_count, agent_count,
              prompt_run_count, plan_count, pending_request_count, approved_request_count,
              denied_request_count, file_read_count, file_written_count, model, model_provider,
              model_mode, effort, context_tokens, context_window_tokens, context_free_percent,
              input_tokens, output_tokens, reasoning_tokens, cache_read_tokens, cache_write_tokens,
              total_tokens, cost_usd, process_source, cpu_percent, memory_percent, memory_rss_bytes,
              process_sampled_at, execution_mode, provider_cost_usd, input_cost, output_cost,
              reasoning_cost, cache_read_cost, cache_write_cost, claude_cli_cost_usd,
              claude_cli_cost_observed_at, parent_relation, source_path_present, execution_run_count)
           = ROW(x.*)
        FROM public.captain_session_overview_compute x
       WHERE x.id = o.id
         AND o.id = ANY (target)
         -- Filtering the view side too pushes the ids into the view's
         -- captain_sessions scan; with only the overview side filtered the planner
         -- aggregated every session (measured: >11 min for a 500-id batch on 24k
         -- sessions, against 5.7 s with this predicate).
         AND x.id = ANY (target);
      GET DIAGNOSTICS rebuilt = ROW_COUNT;
      RETURN rebuilt;
    END;
  SQL
}

# The rows a statement changed: its new rows, its old rows, or both for an
# UPDATE (a row moved between sessions names both). PostgreSQL forbids
# transition tables on a multi-event trigger, so each table has one trigger
# per event, all naming them new_rows/old_rows; the queueing trigger (91)
# interpolates this into EXECUTE, which sees them.
function "captain_session_overview_changed" {
  schema = schema.public
  lang   = PLpgSQL
  arg "op" {
    type = text
  }
  return     = text
  volatility = IMMUTABLE
  config_params {
    search_path = "pg_catalog"
  }
  body = <<-SQL
    BEGIN
      CASE op
        WHEN 'INSERT' THEN
          RETURN '(SELECT n.* FROM new_rows n)';
        WHEN 'DELETE' THEN
          RETURN '(SELECT o.* FROM old_rows o)';
        WHEN 'UPDATE' THEN
          RETURN '(SELECT n.* FROM new_rows n UNION ALL SELECT o.* FROM old_rows o)';
        ELSE
          RAISE EXCEPTION 'captain overview cannot queue a % statement', op;
      END CASE;
    END;
  SQL
}

# agent_count follows parent links below a root, so a session that is
# inserted, deleted or reparented changes the count of every root above it.
# Returns the seeds, all their ancestors, and those sessions' roots.
function "captain_session_overview_lineage" {
  schema = schema.public
  lang   = SQL
  arg "seeds" {
    type = sql("uuid[]")
  }
  return     = sql("uuid[]")
  volatility = STABLE
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    WITH RECURSIVE up AS (
      SELECT s.id, s.parent_session_id, s.root_session_id
      FROM public.captain_sessions s
      WHERE s.id = ANY (seeds)
      UNION
      SELECT p.id, p.parent_session_id, p.root_session_id
      FROM public.captain_sessions p
      JOIN up ON p.id = up.parent_session_id
    )
    SELECT ARRAY(SELECT up.id FROM up UNION SELECT up.root_session_id FROM up WHERE up.root_session_id IS NOT NULL)
  SQL
}

# Readers of the list and detail surfaces LISTEN on
# captain_session_overview_change; the payload is the session UUID, folded per
# transaction. Liveness telemetry (heartbeats, leases, CPU/memory samples) and
# updated_at change constantly without changing what a reader shows, so they
# do not notify. Backfills that suppress captain_session_change also silence
# this channel.
#
# The same change calls the row hooks registered on
# captain_session_overview_rows (90): a host projecting from the overview is
# told once the commit-time flush (91) has settled the row, which a hook on
# captain_sessions itself (a row trigger, so it fires first) is not.
# Hooks are not suppressed during backfills; a host's projection must still be
# exact.
function "captain_notify_session_overview_change" {
  schema   = schema.public
  lang     = PLpgSQL
  return   = trigger
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    BEGIN
      PERFORM public.captain_call_row_hooks(TG_TABLE_NAME, TG_OP,
        ARRAY[NEW.id, NEW.id, COALESCE(NEW.root_session_id, NEW.id), NULL]);
      IF current_setting('captain.suppress_session_change', true) = 'on' THEN
        RETURN NULL;
      END IF;
      PERFORM pg_notify('captain_session_overview_change', NEW.id::text);
      RETURN NULL;
    END;
  SQL
}

# Crash recovery truncates UNLOGGED tables, and a commit only recomputes the
# sessions it touched. Rebuilds up to batch_limit sessions (all when NULL) that
# have no overview row, most recently active first, and reports whether it
# rebuilt any. Callers repeat until it returns false so no single transaction
# holds row locks for the whole backfill.
function "captain_session_overview_ensure" {
  schema = schema.public
  lang   = PLpgSQL
  arg "batch_limit" {
    type    = integer
    default = sql("NULL::integer")
  }
  return   = boolean
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      missing uuid[];
    BEGIN
      IF batch_limit IS NOT NULL AND batch_limit < 1 THEN
        RAISE EXCEPTION 'captain_session_overview_ensure batch_limit must be positive, got %', batch_limit;
      END IF;
      missing := ARRAY(
        SELECT s.id
        FROM public.captain_sessions s
        WHERE NOT EXISTS (SELECT 1 FROM public.captain_session_overview_rows o WHERE o.id = s.id)
        ORDER BY COALESCE(s.last_activity_at, s.started_at, s.created_at) DESC, s.id DESC
        LIMIT batch_limit
      );
      IF cardinality(missing) = 0 THEN
        RETURN false;
      END IF;
      PERFORM public.captain_session_overview_rebuild(missing);
      RETURN true;
    END;
  SQL
}

# Same columns, names, types and order as before, so existing readers are
# unchanged; only duration_seconds is computed at read time.
view "captain_session_overview" {
  schema  = schema.public
  comment = "One row per session for PostgREST list, metadata, health, live-process, usage and cost surfaces."
  security {
    barrier = true
  }
  body = <<-SQL
    SELECT
      o.id, o.provider_session_id, o.source, o.provider, o.host_id, o.parent_session_id,
      o.root_session_id, o.thread_id, o.path, o.history_file, o.source_kind, o.parser_version,
      o.project, o.cwd, o.title, o.initial_prompt, o.slug, o.agent_type, o.description,
      o.cli_version, o.lifecycle_status, o.activity_state, o.health_state, o.state_reason,
      o.state_version, o.state_observed_at, o.git, o.metadata, o.started_at, o.ended_at,
      o.last_activity_at, o.created_at, o.updated_at,
      CASE
        WHEN o.started_at IS NULL THEN NULL
        ELSE EXTRACT(EPOCH FROM COALESCE(o.ended_at, clock_timestamp()) - o.started_at)
      END AS duration_seconds,
      o.process_id, o.pid, o.process_status, o.command, o.process_cwd, o.surface,
      o.process_started_at, o.last_heartbeat_at, o.lease_owner, o.lease_expires_at,
      o.process_ended_at, o.process_active, o.message_count, o.tool_call_count, o.event_count,
      o.turn_count, o.model_call_count, o.agent_count, o.prompt_run_count, o.plan_count,
      o.pending_request_count, o.approved_request_count, o.denied_request_count, o.file_read_count,
      o.file_written_count, o.model, o.model_provider, o.model_mode, o.effort, o.context_tokens,
      o.context_window_tokens, o.context_free_percent, o.input_tokens, o.output_tokens,
      o.reasoning_tokens, o.cache_read_tokens, o.cache_write_tokens, o.total_tokens, o.cost_usd,
      o.process_source, o.cpu_percent, o.memory_percent, o.memory_rss_bytes, o.process_sampled_at,
      o.execution_mode, o.provider_cost_usd, o.input_cost, o.output_cost, o.reasoning_cost,
      o.cache_read_cost, o.cache_write_cost, o.claude_cli_cost_usd, o.claude_cli_cost_observed_at,
      o.parent_relation
    FROM public.captain_session_overview_rows o
  SQL
}
