CREATE TRIGGER captain_prompt_runs_session_lifecycle_after
AFTER INSERT OR UPDATE OF state, session_id, execution_session_id ON captain_prompt_runs
FOR EACH ROW EXECUTE FUNCTION captain_project_prompt_run_lifecycle();
