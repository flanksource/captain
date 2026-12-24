-- phase: post
-- dependsOn: 52_session_activity_triggers.sql

DROP TRIGGER IF EXISTS captain_sessions_change_notify_after ON public.captain_sessions;
CREATE TRIGGER captain_sessions_change_notify_after
AFTER UPDATE ON public.captain_sessions
FOR EACH ROW
WHEN (NEW.state_version IS DISTINCT FROM OLD.state_version OR NEW.metadata IS DISTINCT FROM OLD.metadata)
EXECUTE FUNCTION public.captain_notify_session_change();

DROP TRIGGER IF EXISTS captain_sessions_child_notify_after ON public.captain_sessions;
CREATE TRIGGER captain_sessions_child_notify_after
AFTER INSERT ON public.captain_sessions
FOR EACH ROW
WHEN (NEW.parent_session_id IS NOT NULL)
EXECUTE FUNCTION public.captain_notify_session_change();

DROP TRIGGER IF EXISTS captain_plans_change_notify_after ON public.captain_plans;
CREATE TRIGGER captain_plans_change_notify_after
AFTER INSERT OR UPDATE ON public.captain_plans
FOR EACH ROW EXECUTE FUNCTION public.captain_notify_plan_change();

DROP TRIGGER IF EXISTS captain_plan_revisions_change_notify_after ON public.captain_plan_revisions;
CREATE TRIGGER captain_plan_revisions_change_notify_after
AFTER INSERT ON public.captain_plan_revisions
FOR EACH ROW EXECUTE FUNCTION public.captain_notify_plan_revision_change();

-- Internal trigger functions are not PostgREST RPC endpoints.
REVOKE ALL ON FUNCTION public.captain_touch_session_activity() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_notify_session_change() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_notify_plan_change() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_notify_plan_revision_change() FROM PUBLIC;
