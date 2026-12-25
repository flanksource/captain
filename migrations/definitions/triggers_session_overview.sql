CREATE TRIGGER captain_session_overview_rows_search_insert
BEFORE INSERT ON public.captain_session_overview_rows
FOR EACH ROW EXECUTE FUNCTION public.captain_session_overview_rows_search_text();

CREATE TRIGGER captain_session_overview_rows_search_update
BEFORE UPDATE ON public.captain_session_overview_rows
FOR EACH ROW
WHEN ((OLD.provider_session_id, OLD.source, OLD.provider, OLD.project, OLD.cwd, OLD.title,
       OLD.initial_prompt, OLD.slug, OLD.cli_version, OLD.git ->> 'branch', OLD.model,
       OLD.model_provider, OLD.model_mode, OLD.effort, OLD.pid, OLD.process_status,
       OLD.process_cwd, OLD.command)
  IS DISTINCT FROM
      (NEW.provider_session_id, NEW.source, NEW.provider, NEW.project, NEW.cwd, NEW.title,
       NEW.initial_prompt, NEW.slug, NEW.cli_version, NEW.git ->> 'branch', NEW.model,
       NEW.model_provider, NEW.model_mode, NEW.effort, NEW.pid, NEW.process_status,
       NEW.process_cwd, NEW.command))
EXECUTE FUNCTION public.captain_session_overview_rows_search_text();

-- The rebuild inserts an id-only placeholder (created_at is NULL only there)
-- and fills it with an UPDATE in the same transaction; listeners and hooks hear
-- about the filled row, from the update, not about the placeholder.
CREATE TRIGGER captain_session_overview_rows_notify_insert
AFTER INSERT ON public.captain_session_overview_rows
FOR EACH ROW
WHEN (NEW.created_at IS NOT NULL)
EXECUTE FUNCTION public.captain_notify_session_overview_change();

CREATE TRIGGER captain_session_overview_rows_notify_update
AFTER UPDATE ON public.captain_session_overview_rows
FOR EACH ROW
WHEN ((OLD.provider_session_id, OLD.source, OLD.provider, OLD.host_id, OLD.parent_session_id,
       OLD.root_session_id, OLD.path, OLD.history_file, OLD.source_kind, OLD.parser_version,
       OLD.project, OLD.cwd, OLD.title, OLD.initial_prompt, OLD.slug, OLD.agent_type,
       OLD.description, OLD.cli_version, OLD.lifecycle_status, OLD.activity_state,
       OLD.health_state, OLD.state_reason, OLD.state_version, OLD.git, OLD.metadata,
       OLD.started_at, OLD.ended_at, OLD.last_activity_at, OLD.process_id, OLD.pid,
       OLD.process_status, OLD.command, OLD.process_cwd, OLD.surface, OLD.process_started_at,
       OLD.lease_owner, OLD.process_ended_at, OLD.process_active, OLD.message_count,
       OLD.tool_call_count, OLD.event_count, OLD.turn_count, OLD.model_call_count, OLD.agent_count,
       OLD.prompt_run_count, OLD.plan_count, OLD.pending_request_count, OLD.approved_request_count,
       OLD.denied_request_count, OLD.file_read_count, OLD.file_written_count, OLD.model,
       OLD.model_provider, OLD.model_mode, OLD.effort, OLD.context_tokens,
       OLD.context_window_tokens, OLD.context_free_percent, OLD.total_tokens, OLD.cost_usd,
       OLD.process_source, OLD.execution_mode, OLD.provider_cost_usd, OLD.claude_cli_cost_usd,
       OLD.parent_relation, OLD.source_path_present, OLD.execution_run_count)
  IS DISTINCT FROM
      (NEW.provider_session_id, NEW.source, NEW.provider, NEW.host_id, NEW.parent_session_id,
       NEW.root_session_id, NEW.path, NEW.history_file, NEW.source_kind, NEW.parser_version,
       NEW.project, NEW.cwd, NEW.title, NEW.initial_prompt, NEW.slug, NEW.agent_type,
       NEW.description, NEW.cli_version, NEW.lifecycle_status, NEW.activity_state,
       NEW.health_state, NEW.state_reason, NEW.state_version, NEW.git, NEW.metadata,
       NEW.started_at, NEW.ended_at, NEW.last_activity_at, NEW.process_id, NEW.pid,
       NEW.process_status, NEW.command, NEW.process_cwd, NEW.surface, NEW.process_started_at,
       NEW.lease_owner, NEW.process_ended_at, NEW.process_active, NEW.message_count,
       NEW.tool_call_count, NEW.event_count, NEW.turn_count, NEW.model_call_count, NEW.agent_count,
       NEW.prompt_run_count, NEW.plan_count, NEW.pending_request_count, NEW.approved_request_count,
       NEW.denied_request_count, NEW.file_read_count, NEW.file_written_count, NEW.model,
       NEW.model_provider, NEW.model_mode, NEW.effort, NEW.context_tokens,
       NEW.context_window_tokens, NEW.context_free_percent, NEW.total_tokens, NEW.cost_usd,
       NEW.process_source, NEW.execution_mode, NEW.provider_cost_usd, NEW.claude_cli_cost_usd,
       NEW.parent_relation, NEW.source_path_present, NEW.execution_run_count))
EXECUTE FUNCTION public.captain_notify_session_overview_change();
