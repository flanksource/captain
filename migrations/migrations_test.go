package migrations

import (
	"context"
	"errors"
	"io/fs"
	"reflect"
	"strings"
	"testing"
)

func TestSchemaBundleContainsGavelIntegrationContract(t *testing.T) {
	t.Parallel()

	expectedFiles := []string{
		"tables/00_types.pg.hcl",
		"scripts/01_session_lifecycle_partial.sql",
		"tables/10_sessions.pg.hcl",
		"tables/20_prompt_runs_and_plans.pg.hcl",
		"tables/21_plans.pg.hcl",
		"tables/30_execution.pg.hcl",
		"tables/31_execution_events.pg.hcl",
		"tables/32_execution_approvals.pg.hcl",
		"tables/35_git_agent.pg.hcl",
		"tables/40_artifacts.pg.hcl",
		"tables/41_runtime_profiles.pg.hcl",
		"tables/42_budget_rules.pg.hcl",
		"definitions/triggers_state.sql",
		"definitions/triggers_row_hooks.sql",
		"definitions/triggers_overview_queue.sql",
		"scripts/52_session_activity_triggers.sql",
		"scripts/70_prompt_run_runtime.sql",
		"scripts/73_normalize_session_cwd.sql",
		"scripts/74_turn_request_approval_identity.sql",
		"scripts/76_model_call_cost_backfill.sql",
		"scripts/77_drop_session_files_view.sql",
		"tables/88_session_overview_rows.pg.hcl",
		"tables/89_prompt_run_overview_rows.pg.hcl",
		"tables/91_overview_queue.pg.hcl",
	}
	for _, name := range expectedFiles {
		if _, err := fs.Stat(schemaFS, name); err != nil {
			t.Errorf("embedded migration %s: %v", name, err)
		}
	}
	assertContainsAll(t, "tables/00_types.pg.hcl",
		`values = ["created", "running", "succeeded", "partial", "failed", "cancelled", "interrupted"]`,
		`enum "captain_git_agent_task_status"`,
		`enum "captain_git_agent_verdict_status"`,
		`enum "captain_spec_layer_scope"`,
		`values = ["global", "context", "surface", "user"]`,
	)
	assertContainsAll(t, "scripts/01_session_lifecycle_partial.sql",
		"-- phase: pre",
		"ADD VALUE IF NOT EXISTS 'partial' BEFORE 'failed'",
	)

	assertContainsAll(t, "tables/10_sessions.pg.hcl",
		`table "captain_sessions"`,
		`column "id"`,
		`column "lifecycle_status"`,
		`column "activity_state"`,
		`column "health_state"`,
		`column "state_version"`,
	)
	assertContainsAll(t, "tables/20_prompt_runs_and_plans.pg.hcl",
		`table "captain_prompt_runs"`,
		`column "session_id"`,
		`column "execution_session_id"`,
		`column "root_session_id"`,
		`column "phase"`,
		`column "state"`,
		`column "runtime"`,
		`column "workspace"`,
		`table "captain_prompt_run_iterations"`,
		`column "prompt_run_id"`,
	)
	assertContainsAll(t, "tables/21_plans.pg.hcl",
		`table "captain_plans"`,
		`column "approved_revision_id"`,
		`table "captain_plan_revisions"`,
		`column "plan_id"`,
	)
	assertContainsAll(t, "tables/30_execution.pg.hcl",
		`table "captain_turns"`,
		`column "session_id"`,
		`table "captain_model_calls"`,
		`column "turn_id"`,
		`column "prompt_run_id"`,
		`column "iteration_id"`,
	)
	assertContainsAll(t, "tables/31_execution_events.pg.hcl",
		`table "captain_messages"`,
		`table "captain_events"`,
	)
	assertContainsAll(t, "tables/32_execution_approvals.pg.hcl",
		`table "captain_session_mcp_credentials"`,
		`column "secret_hash"`,
		`column "policy"`,
		`table "captain_turn_requests"`,
		`column "credential_id"`,
		`column "state"`,
		`column "version"`,
	)
	assertContainsAll(t, "tables/35_git_agent.pg.hcl",
		`table "captain_git_agent_tasks"`,
		`column "mailbox"`,
		`column "prompt_run_id"`,
		`column "admission_key"`,
		`index "captain_git_agent_tasks_mailbox_task_key"`,
		`table "captain_git_agent_task_attempts"`,
		`column "tier"`,
		`index "captain_git_agent_task_attempts_task_attempt_tier_key"`,
	)
	// Presets and profiles are referenced by name from other profiles, prompt
	// frontmatter, and CLI flags, so the name index is case-insensitive; the
	// preset list is an ordered cross-source reference list, not a join table.
	assertContainsAll(t, "tables/41_runtime_profiles.pg.hcl",
		`table "captain_runtime_presets"`,
		`column "scope"`,
		`type = enum.captain_spec_layer_scope`,
		`index "captain_runtime_presets_namespace_name_key"`,
		`expr = "lower(name)"`,
		`check "captain_runtime_presets_spec"`,
		`table "captain_runtime_profiles"`,
		`column "presets"`,
		`default = sql("'[]'::jsonb")`,
		`index "captain_runtime_profiles_namespace_name_key"`,
		`check "captain_runtime_profiles_presets"`,
	)
	assertContainsAll(t, "tables/42_budget_rules.pg.hcl",
		`table "captain_budget_rules"`,
		`column "match"`,
		`column "group_by"`,
		`column "amount"`,
		`column "window"`,
		`table "captain_model_call_budgets"`,
		`column "budget_rule_id"`,
		`column "group_values"`,
	)
	assertContainsNone(t, "tables/41_runtime_profiles.pg.hcl", `table "captain_runtime_profile_presets"`)
	assertContainsAll(t, "tables/20_prompt_runs_and_plans.pg.hcl",
		`foreign_key "captain_prompt_runs_input_plan_id_fkey"`,
		"INITIALLY_DEFERRED",
	)
	assertContainsAll(t, "definitions/captain_set_session_state.sql",
		"CREATE OR REPLACE FUNCTION public.captain_set_session_state()",
	)
	assertContainsAll(t, "definitions/triggers_state.sql",
		"CREATE TRIGGER captain_sessions_state_before",
		"CREATE TRIGGER captain_sessions_updated_at_before",
	)
	assertContainsAll(t, "definitions/captain_sync_prompt_run_iteration.sql",
		"REVOKE ALL ON FUNCTION public.captain_sync_prompt_run_iteration() FROM PUBLIC;",
	)
	assertContainsAll(t, "scripts/52_session_activity_triggers.sql",
		"-- phase: post",
		"DROP TABLE IF EXISTS public.captain_outbox;",
		"DROP FUNCTION IF EXISTS public.captain_emit_session_change();",
		"DROP FUNCTION IF EXISTS public.captain_notify_outbox();",
	)
	assertContainsAll(t, "definitions/triggers_session_activity.sql", "CREATE TRIGGER captain_messages_activity_after")
	assertContainsAll(t, "definitions/captain_touch_session_activity.sql",
		"CREATE OR REPLACE FUNCTION public.captain_touch_session_activity()",
		"REVOKE ALL ON FUNCTION public.captain_touch_session_activity() FROM PUBLIC;",
		"PERFORM pg_notify('captain_session_change', session_id_value::text);",
		// last_activity_at is agent-work only, and the write is monotonic. An
		// allowlist keeps a table that lacks an activity column (whose activity_at
		// falls through to updated_at = now) from permanently poisoning it.
		"SET last_activity_at = GREATEST(last_activity_at, agent_activity_at)",
		"AND (last_activity_at IS NULL OR last_activity_at < agent_activity_at)",
		"IF agent_activity_at IS NOT NULL AND TG_OP <> 'DELETE' AND TG_TABLE_NAME IN (",
	)
	assertContainsNone(t, "tables/32_execution_approvals.pg.hcl", "fillfactor", "autovacuum_")
	assertContainsAll(t, "scripts/74_turn_request_approval_identity.sql",
		"-- phase: post",
		"ambiguous legacy tool approval identity",
		"AND request.credential_id IS NOT NULL",
	)
	assertContainsNone(t, "scripts/74_turn_request_approval_identity.sql", "ALTER TABLE")
	assertContainsAll(t, "tables/32_execution_approvals.pg.hcl", `check "captain_turn_requests_tool_approval_identity"`, "credential_id IS NULL")
	assertContainsAll(t, "tables/30_execution.pg.hcl", `check "captain_model_calls_costs_nonnegative"`, "provider_cost_usd >= 0")
	definitions, err := fs.Glob(schemaFS, "definitions/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range append(expectedFiles, definitions...) {
		assertContainsNone(t, name,
			`table "captain_outbox"`,
			"INSERT INTO public.captain_outbox",
			"CREATE OR REPLACE FUNCTION public.captain_notify_outbox()",
			"CREATE TRIGGER captain_outbox_notify_after",
			"pg_notify('captain_outbox'",
		)
	}
	for _, view := range []string{
		"captain_session_overview", "captain_session_overview_selections", "captain_session_overview_compute",
		"captain_session_transcript", "captain_session_turns", "captain_session_agents", "captain_session_plans",
		"captain_session_approvals", "captain_session_costs", "captain_session_events", "captain_prompt_run_overview",
	} {
		assertContainsAll(t, "definitions/"+view+".sql",
			"CREATE OR REPLACE VIEW public."+view,
			"COMMENT ON VIEW public."+view,
		)
	}
	assertContainsAll(t, "definitions/captain_set_prompt_run_state.sql", "NEW.runtime",
		"REVOKE ALL ON FUNCTION public.captain_set_prompt_run_state() FROM PUBLIC;",
	)
	assertContainsAll(t, "scripts/70_prompt_run_runtime.sql",
		"-- phase: post",
		"UPDATE public.captain_prompt_runs",
	)
}

// Hash-gated scripts keep steady-state applies free of DDL. The planner
// reconciles functions and views independently of script hashes.
func TestSchemaBundleHasNoAlwaysRunScripts(t *testing.T) {
	t.Parallel()

	entries, err := fs.Glob(schemaFS, "scripts/*.sql")
	if err != nil {
		t.Fatalf("glob embedded migrations: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("no embedded SQL migrations found")
	}
	for _, name := range entries {
		data, err := fs.ReadFile(schemaFS, name)
		if err != nil {
			t.Fatalf("read embedded migration %s: %v", name, err)
		}
		if strings.Contains(string(data), "-- runs: always") {
			t.Errorf("%s declares '-- runs: always'; scripts must be hash-gated run-once", name)
		}
	}
}

func TestApplyRejectsEmptyConnection(t *testing.T) {
	t.Parallel()
	if err := Apply(t.Context(), "  "); err == nil {
		t.Fatal("Apply unexpectedly accepted an empty connection string")
	}
}

func TestApplyHoldsMigrationLockAcrossMigration(t *testing.T) {
	t.Parallel()

	var events []string
	err := apply(t.Context(), ApplyRequest{Connection: "postgres://captain", Schema: DefaultSchema}, applyDependencies{
		acquireLock: func(context.Context, ApplyRequest) (MigrationLockHandle, error) {
			events = append(events, "lock")
			return &recordingMigrationLock{events: &events}, nil
		},
		migrate: func(context.Context, ApplyRequest) error {
			events = append(events, "migrate")
			return nil
		},
		verify: func(context.Context, ApplyRequest) error {
			events = append(events, "verify")
			return nil
		},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	assertEventsEqual(t, events, []string{"lock", "migrate", "verify", "unlock"})
}

func TestApplyReleasesMigrationLockOnVerificationFailure(t *testing.T) {
	t.Parallel()

	var events []string
	verificationErr := errors.New("constraint drifted")
	err := apply(t.Context(), ApplyRequest{Connection: "postgres://captain", Schema: DefaultSchema}, applyDependencies{
		acquireLock: func(context.Context, ApplyRequest) (MigrationLockHandle, error) {
			events = append(events, "lock")
			return &recordingMigrationLock{events: &events}, nil
		},
		migrate: func(context.Context, ApplyRequest) error {
			events = append(events, "migrate")
			return nil
		},
		verify: func(context.Context, ApplyRequest) error {
			events = append(events, "verify")
			return verificationErr
		},
	})
	if !errors.Is(err, verificationErr) {
		t.Fatalf("apply error = %v, want errors.Is(_, %v)", err, verificationErr)
	}
	assertEventsEqual(t, events, []string{"lock", "migrate", "verify", "unlock"})
}

func TestApplyReleasesMigrationLockOnMigrationFailure(t *testing.T) {
	t.Parallel()

	var events []string
	migrationErr := errors.New("atlas failed")
	err := apply(t.Context(), ApplyRequest{Connection: "postgres://captain", Schema: DefaultSchema}, applyDependencies{
		acquireLock: func(context.Context, ApplyRequest) (MigrationLockHandle, error) {
			events = append(events, "lock")
			return &recordingMigrationLock{events: &events}, nil
		},
		migrate: func(context.Context, ApplyRequest) error {
			events = append(events, "migrate")
			return migrationErr
		},
	})
	if !errors.Is(err, migrationErr) {
		t.Fatalf("apply error = %v, want errors.Is(_, %v)", err, migrationErr)
	}
	assertEventsEqual(t, events, []string{"lock", "migrate", "unlock"})
}

func TestApplyReportsLockAcquisitionAndReleaseErrors(t *testing.T) {
	t.Parallel()

	t.Run("acquire", func(t *testing.T) {
		t.Parallel()
		wantErr := errors.New("lock unavailable")
		err := apply(t.Context(), ApplyRequest{Connection: "postgres://captain", Schema: DefaultSchema}, applyDependencies{
			acquireLock: func(context.Context, ApplyRequest) (MigrationLockHandle, error) {
				return nil, wantErr
			},
		})
		if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "acquire Captain migration lock") {
			t.Fatalf("apply error = %v, want acquisition error", err)
		}
	})

	t.Run("release joined with migration error", func(t *testing.T) {
		t.Parallel()
		migrationErr := errors.New("migration failed")
		releaseErr := errors.New("unlock failed")
		err := apply(t.Context(), ApplyRequest{Connection: "postgres://captain", Schema: DefaultSchema}, applyDependencies{
			acquireLock: func(context.Context, ApplyRequest) (MigrationLockHandle, error) {
				return &recordingMigrationLock{err: releaseErr}, nil
			},
			migrate: func(context.Context, ApplyRequest) error { return migrationErr },
		})
		if !errors.Is(err, migrationErr) || !errors.Is(err, releaseErr) {
			t.Fatalf("apply error = %v, want joined migration and release errors", err)
		}
	})
}

func TestCaptainMigrationLockKeyIsStable(t *testing.T) {
	t.Parallel()
	if captainMigrationLockNamespace != 0x43415054 || captainMigrationLockKey != 0x4d494752 {
		t.Fatalf("Captain migration lock key changed: namespace=%#x key=%#x",
			captainMigrationLockNamespace, captainMigrationLockKey)
	}
}

type recordingMigrationLock struct {
	events *[]string
	err    error
}

func (lock *recordingMigrationLock) Close() error {
	if lock.events != nil {
		*lock.events = append(*lock.events, "unlock")
	}
	return lock.err
}

func assertEventsEqual(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func assertContainsAll(t *testing.T, name string, expected ...string) {
	t.Helper()
	data, err := fs.ReadFile(schemaFS, name)
	if err != nil {
		t.Fatalf("read embedded migration %s: %v", name, err)
	}
	content := string(data)
	for _, value := range expected {
		if !strings.Contains(content, value) {
			t.Errorf("%s does not contain %q", name, value)
		}
	}
}

func assertContainsNone(t *testing.T, name string, unexpected ...string) {
	t.Helper()
	data, err := fs.ReadFile(schemaFS, name)
	if err != nil {
		t.Fatalf("read embedded migration %s: %v", name, err)
	}
	content := string(data)
	for _, value := range unexpected {
		if strings.Contains(content, value) {
			t.Errorf("%s unexpectedly contains %q", name, value)
		}
	}
}
