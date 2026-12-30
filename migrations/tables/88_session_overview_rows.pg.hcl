table "captain_session_overview_rows" {
  schema   = schema.public
  unlogged = true
  comment  = "Trigger-maintained captain_session_overview_compute rows. UNLOGGED: captain_session_overview_ensure() refills it after crash recovery."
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
