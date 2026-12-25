package cli

import (
	"testing"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/commons-db/dbtest"
	"github.com/stretchr/testify/require"
)

func TestDatabaseSchemaEnv(t *testing.T) {
	handle := dbtest.ForT(t, dbtest.Options{Name: "captain_cli_schema"})
	resetCaptainContextsForTest()
	databaseURLs = []string{handle.DSN()}
	t.Cleanup(func() { databaseURLs = nil; resetCaptainContextsForTest() })
	t.Setenv(databaseSchemaEnv, "captain_cli")

	db, err := captainServeDB(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.Equal(t, "captain_cli", db.Schema())
	_, err = db.CreateOrGetSession(t.Context(), database.CreateSessionInput{ProviderSessionID: "s", Source: "codex", HostID: "h"})
	require.NoError(t, err)

	var sessions, inPublic int
	require.NoError(t, handle.SQL().QueryRowContext(t.Context(),
		`SELECT (SELECT count(*) FROM captain_cli.captain_sessions), (SELECT count(*) FROM pg_class WHERE relnamespace = 'public'::regnamespace)`).
		Scan(&sessions, &inPublic))
	require.Equal(t, 1, sessions)
	require.Zero(t, inPublic)
}
