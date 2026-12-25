CREATE TRIGGER captain_sessions_change_notify_after
AFTER UPDATE ON captain_sessions
FOR EACH ROW
WHEN (NEW.state_version IS DISTINCT FROM OLD.state_version OR NEW.metadata IS DISTINCT FROM OLD.metadata)
EXECUTE FUNCTION captain_notify_session_change();

CREATE TRIGGER captain_sessions_child_notify_after
AFTER INSERT ON captain_sessions
FOR EACH ROW
WHEN (NEW.parent_session_id IS NOT NULL)
EXECUTE FUNCTION captain_notify_session_change();

CREATE TRIGGER captain_plans_change_notify_after
AFTER INSERT OR UPDATE ON captain_plans
FOR EACH ROW EXECUTE FUNCTION captain_notify_plan_change();

CREATE TRIGGER captain_plan_revisions_change_notify_after
AFTER INSERT ON captain_plan_revisions
FOR EACH ROW EXECUTE FUNCTION captain_notify_plan_revision_change();
