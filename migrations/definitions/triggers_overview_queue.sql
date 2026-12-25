-- The session and prompt-run overview rows are recomputed at commit,
-- not inside the statement that changed their sources. Maintaining them in the
-- writing statement held a run's or session's overview row lock until commit
-- for every transaction that wrote to it, so writers that never waited on each
-- other before queued behind each other, and an approval paused mid-transaction
-- deadlocked a run update that had to finish first.
--
-- Instead every source table queues the sessions and runs a statement touched,
-- keyed on the transaction, and one deferred constraint trigger flushes the
-- queue at commit through the overview functions. The queueing
-- triggers take no lock on any base-table or overview row, so a writer never
-- waits on another writer's overview maintenance; the overview row locks are
-- taken only at commit, in id order, for as long as the recompute runs.
--
-- Inside an open transaction the overview reflects what had committed when it
-- began; it is exact once the transaction commits. SET CONSTRAINTS ALL
-- IMMEDIATE flushes after each statement instead, and a later write in the
-- same transaction queues and flushes again.

CREATE CONSTRAINT TRIGGER captain_overview_pending_flush
AFTER INSERT ON public.captain_overview_pending
DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW EXECUTE FUNCTION public.captain_overview_flush();

-- PostgreSQL requires one event per trigger when referencing transition
-- tables. Each statement queues the IDs from all its old and new rows,
-- even when a backfill suppresses change notifications.
CREATE TRIGGER captain_artifacts_overview_queue_insert_after
AFTER INSERT ON public.captain_artifacts
REFERENCING NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_artifacts_overview_queue_delete_after
AFTER DELETE ON public.captain_artifacts
REFERENCING OLD TABLE AS old_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_artifacts_overview_queue_update_after
AFTER UPDATE ON public.captain_artifacts
REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_events_overview_queue_insert_after
AFTER INSERT ON public.captain_events
REFERENCING NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_events_overview_queue_delete_after
AFTER DELETE ON public.captain_events
REFERENCING OLD TABLE AS old_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_events_overview_queue_update_after
AFTER UPDATE ON public.captain_events
REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_messages_overview_queue_insert_after
AFTER INSERT ON public.captain_messages
REFERENCING NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_messages_overview_queue_delete_after
AFTER DELETE ON public.captain_messages
REFERENCING OLD TABLE AS old_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_messages_overview_queue_update_after
AFTER UPDATE ON public.captain_messages
REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_model_calls_overview_queue_insert_after
AFTER INSERT ON public.captain_model_calls
REFERENCING NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', '(SELECT t.session_id FROM public.captain_turns t WHERE t.id = c.turn_id)', 'prompt_run', 'c.prompt_run_id');

CREATE TRIGGER captain_model_calls_overview_queue_delete_after
AFTER DELETE ON public.captain_model_calls
REFERENCING OLD TABLE AS old_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', '(SELECT t.session_id FROM public.captain_turns t WHERE t.id = c.turn_id)', 'prompt_run', 'c.prompt_run_id');

CREATE TRIGGER captain_model_calls_overview_queue_update_after
AFTER UPDATE ON public.captain_model_calls
REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', '(SELECT t.session_id FROM public.captain_turns t WHERE t.id = c.turn_id)', 'prompt_run', 'c.prompt_run_id');

CREATE TRIGGER captain_plan_revisions_overview_queue_insert_after
AFTER INSERT ON public.captain_plan_revisions
REFERENCING NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('prompt_run', '(SELECT p.source_prompt_run_id FROM public.captain_plans p WHERE p.id = c.plan_id)');

CREATE TRIGGER captain_plan_revisions_overview_queue_delete_after
AFTER DELETE ON public.captain_plan_revisions
REFERENCING OLD TABLE AS old_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('prompt_run', '(SELECT p.source_prompt_run_id FROM public.captain_plans p WHERE p.id = c.plan_id)');

CREATE TRIGGER captain_plan_revisions_overview_queue_update_after
AFTER UPDATE ON public.captain_plan_revisions
REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('prompt_run', '(SELECT p.source_prompt_run_id FROM public.captain_plans p WHERE p.id = c.plan_id)');

CREATE TRIGGER captain_plans_overview_queue_insert_after
AFTER INSERT ON public.captain_plans
REFERENCING NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.source_session_id', 'prompt_run', 'c.source_prompt_run_id');

CREATE TRIGGER captain_plans_overview_queue_delete_after
AFTER DELETE ON public.captain_plans
REFERENCING OLD TABLE AS old_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.source_session_id', 'prompt_run', 'c.source_prompt_run_id');

CREATE TRIGGER captain_plans_overview_queue_update_after
AFTER UPDATE ON public.captain_plans
REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.source_session_id', 'prompt_run', 'c.source_prompt_run_id');

CREATE TRIGGER captain_prompt_run_iterations_overview_queue_insert_after
AFTER INSERT ON public.captain_prompt_run_iterations
REFERENCING NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('prompt_run', 'c.prompt_run_id');

CREATE TRIGGER captain_prompt_run_iterations_overview_queue_delete_after
AFTER DELETE ON public.captain_prompt_run_iterations
REFERENCING OLD TABLE AS old_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('prompt_run', 'c.prompt_run_id');

CREATE TRIGGER captain_prompt_run_iterations_overview_queue_update_after
AFTER UPDATE ON public.captain_prompt_run_iterations
REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('prompt_run', 'c.prompt_run_id');

CREATE TRIGGER captain_prompt_runs_overview_queue_insert_after
AFTER INSERT ON public.captain_prompt_runs
REFERENCING NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id', 'session', 'c.execution_session_id', 'prompt_run', 'c.id');

CREATE TRIGGER captain_prompt_runs_overview_queue_delete_after
AFTER DELETE ON public.captain_prompt_runs
REFERENCING OLD TABLE AS old_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id', 'session', 'c.execution_session_id', 'prompt_run', 'c.id');

CREATE TRIGGER captain_prompt_runs_overview_queue_update_after
AFTER UPDATE ON public.captain_prompt_runs
REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id', 'session', 'c.execution_session_id', 'prompt_run', 'c.id');

CREATE TRIGGER captain_session_processes_overview_queue_insert_after
AFTER INSERT ON public.captain_session_processes
REFERENCING NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_session_processes_overview_queue_delete_after
AFTER DELETE ON public.captain_session_processes
REFERENCING OLD TABLE AS old_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_session_processes_overview_queue_update_after
AFTER UPDATE ON public.captain_session_processes
REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_session_sources_overview_queue_insert_after
AFTER INSERT ON public.captain_session_sources
REFERENCING NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_session_sources_overview_queue_delete_after
AFTER DELETE ON public.captain_session_sources
REFERENCING OLD TABLE AS old_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_session_sources_overview_queue_update_after
AFTER UPDATE ON public.captain_session_sources
REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_sessions_overview_queue_insert_after
AFTER INSERT ON public.captain_sessions
REFERENCING NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue_sessions();

CREATE TRIGGER captain_sessions_overview_queue_delete_after
AFTER DELETE ON public.captain_sessions
REFERENCING OLD TABLE AS old_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue_sessions();

CREATE TRIGGER captain_sessions_overview_queue_update_after
AFTER UPDATE ON public.captain_sessions
REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue_sessions();

CREATE TRIGGER captain_turn_requests_overview_queue_insert_after
AFTER INSERT ON public.captain_turn_requests
REFERENCING NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id', 'prompt_run', 'CASE WHEN c.state = ''pending'' THEN c.prompt_run_id END');

CREATE TRIGGER captain_turn_requests_overview_queue_delete_after
AFTER DELETE ON public.captain_turn_requests
REFERENCING OLD TABLE AS old_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id', 'prompt_run', 'CASE WHEN c.state = ''pending'' THEN c.prompt_run_id END');

CREATE TRIGGER captain_turn_requests_overview_queue_update_after
AFTER UPDATE ON public.captain_turn_requests
REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id', 'prompt_run', 'CASE WHEN c.state = ''pending'' THEN c.prompt_run_id END');

CREATE TRIGGER captain_turns_overview_queue_insert_after
AFTER INSERT ON public.captain_turns
REFERENCING NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_turns_overview_queue_delete_after
AFTER DELETE ON public.captain_turns
REFERENCING OLD TABLE AS old_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');

CREATE TRIGGER captain_turns_overview_queue_update_after
AFTER UPDATE ON public.captain_turns
REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
FOR EACH STATEMENT
EXECUTE FUNCTION public.captain_overview_queue('session', 'c.session_id');
