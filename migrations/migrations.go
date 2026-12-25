// Package migrations embeds and applies Captain's authoritative PostgreSQL
// schema. Consumers that share a database with Captain should call Apply before
// creating cross-schema references to Captain-owned tables.
package migrations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	commonsdb "github.com/flanksource/commons-db/db"
	commonsmigrate "github.com/flanksource/commons-db/migrate"
	"github.com/flanksource/commons/logger"
	"github.com/flanksource/sqlglot-go/database/migrate"
	"github.com/jackc/pgx/v5/pgconn"
)

const Scope = "captain"
const DefaultSchema = "public"
const definitionsDir = "definitions"

const (
	// captainMigrationLockNamespace and captainMigrationLockKey are stable,
	// Captain-specific PostgreSQL advisory-lock identifiers ("CAPT", "MIGR").
	// Gavel uses a different outer lifecycle key, so a host can safely hold its
	// own lock while Captain serializes this independently owned migration scope.
	captainMigrationLockNamespace int32 = 0x43415054
	captainMigrationLockKey       int32 = 0x4d494752

	migrationUnlockTimeout = 5 * time.Second
	postgresStartupTimeout = 20 * time.Minute
)

// Top-level SQL files are migration scripts. SQL under definitions is desired state.
//
//go:embed *.hcl *.sql definitions
var schemaFS embed.FS

// MigrationLockHandle releases the session advisory lock on Close.
type MigrationLockHandle interface {
	Close() error
}

type applyDependencies struct {
	acquireLock func(context.Context, ApplyRequest) (MigrationLockHandle, error)
	migrate     func(context.Context, ApplyRequest) error
	verify      func(context.Context, ApplyRequest) error
}

// ApplyRequest identifies the target of a standalone or host migration.
type ApplyRequest struct {
	Connection string
	Schema     string
}

type options struct {
	schema string
}

// Option configures Captain's migration bundle.
type Option func(*options)

// WithSchema selects the schema that owns Captain's migration bundle.
func WithSchema(name string) Option {
	return func(options *options) { options.schema = name }
}

var defaultApplyDependencies = applyDependencies{
	acquireLock: AcquireMigrationLock,
	migrate: func(ctx context.Context, request ApplyRequest) error {
		bundle, err := Bundle(request.Schema)
		if err != nil {
			return err
		}
		connection, err := ScopedConnection(ctx, request)
		if err != nil {
			return err
		}
		return commonsmigrate.Apply(ctx, connection, bundle.FS,
			commonsmigrate.WithName(Scope),
			commonsmigrate.WithSchema(request.Schema),
			migrate.WithDefinitions(definitionsDir),
			commonsmigrate.WithExclude(append(bundle.Exclude, standaloneExclusions()...)...),
		)
	},
	verify: VerifyToolApprovalIdentity,
}

// Apply reconciles HCL and SQL definitions between the pre and post scripts.
// A Captain-specific session advisory lock serializes the complete
// migration bundle across processes. It is safe to call repeatedly and uses a
// stable scope so Captain can share a database with other independently
// migrated applications.
func Apply(ctx context.Context, connection string, optionFns ...Option) error {
	config := options{schema: DefaultSchema}
	for _, option := range optionFns {
		if option != nil {
			option(&config)
		}
	}
	return apply(ctx, ApplyRequest{Connection: connection, Schema: config.schema}, defaultApplyDependencies)
}

func apply(ctx context.Context, request ApplyRequest, deps applyDependencies) (resultErr error) {
	if strings.TrimSpace(request.Connection) == "" {
		return errors.New("captain migration connection string is empty")
	}
	if err := commonsmigrate.ValidateSchemaName(request.Schema); err != nil {
		return fmt.Errorf("captain migration schema: %w", err)
	}

	lock, err := deps.acquireLock(ctx, request)
	if err != nil {
		return fmt.Errorf("acquire Captain migration lock: %w", err)
	}
	defer func() {
		if err := lock.Close(); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("release Captain migration lock: %w", err))
		}
	}()

	if err := deps.migrate(ctx, request); err != nil {
		return fmt.Errorf("migrate Captain database: %w", err)
	}
	if err := deps.verify(ctx, request); err != nil {
		return fmt.Errorf("verify Captain database: %w", err)
	}
	return nil
}

// ScopedConnection returns request.Connection such that unqualified names resolve
// in request.Schema and nowhere else, as Captain's migrations need. A connection
// that already does so is returned unchanged, so poolers that reject a
// search_path startup parameter keep working with the default schema.
func ScopedConnection(ctx context.Context, request ApplyRequest) (_ string, resultErr error) {
	if err := commonsmigrate.ValidateSchemaName(request.Schema); err != nil {
		return "", fmt.Errorf("captain migration schema: %w", err)
	}
	if request.Schema != DefaultSchema {
		return commonsmigrate.ConnectionForSchema(request.Connection, request.Schema)
	}
	db, err := commonsdb.NewDB(request.Connection)
	if err != nil {
		return "", fmt.Errorf("open search path database: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, db.Close()) }()
	var scoped bool
	if err := db.QueryRowContext(ctx, `SELECT current_schemas(false) = ARRAY[$1::name]`, request.Schema).Scan(&scoped); err != nil {
		return "", fmt.Errorf("read migration search path: %w", err)
	}
	if scoped {
		return request.Connection, nil
	}
	if !strings.Contains(request.Connection, "://") {
		return request.Connection + " search_path=" + request.Schema, nil
	}
	return commonsmigrate.ConnectionForSchema(request.Connection, request.Schema)
}

// VerifyToolApprovalIdentity checks the live approval constraint after migration.
func VerifyToolApprovalIdentity(ctx context.Context, request ApplyRequest) (resultErr error) {
	connection := request.Connection
	if request.Schema != DefaultSchema {
		var err error
		connection, err = commonsmigrate.ConnectionForSchema(request.Connection, request.Schema)
		if err != nil {
			return fmt.Errorf("scope schema verification database: %w", err)
		}
	}
	db, err := commonsdb.NewDB(connection)
	if err != nil {
		return fmt.Errorf("open schema verification database: %w", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("close schema verification database: %w", err))
		}
	}()

	var validated bool
	var definition string
	err = db.QueryRowContext(ctx, `
		SELECT c.convalidated, pg_get_constraintdef(c.oid)
		FROM pg_constraint c
		JOIN pg_class relation ON relation.oid = c.conrelid
		JOIN pg_namespace namespace ON namespace.oid = relation.relnamespace
		WHERE namespace.nspname = $1
		  AND relation.relname = 'captain_turn_requests'
		  AND c.conname = 'captain_turn_requests_tool_approval_identity'
		  AND c.contype = 'c'
	`, request.Schema).Scan(&validated, &definition)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("captain_turn_requests_tool_approval_identity constraint is missing")
	}
	if err != nil {
		return fmt.Errorf("read captain_turn_requests_tool_approval_identity: %w", err)
	}
	normalized := flattenConstraintDefinition(definition)
	if !validated || strings.Contains(normalized, "credential_id is not null") {
		return fmt.Errorf("captain_turn_requests_tool_approval_identity is invalid: %s", definition)
	}
	for _, required := range approvalIdentityFragments {
		if !strings.Contains(normalized, required) {
			return fmt.Errorf("captain_turn_requests_tool_approval_identity omits %q: %s", required, definition)
		}
	}
	return nil
}

// approvalIdentityFragments are what the tool-approval identity constraint must
// say, as declared in 32_execution_approvals.pg.hcl.
//
// The third fragment is the whole point of that migration and the one this
// check exists to defend: identity is conditional on the credential, so a
// credential-less provider approval — `captain prompt run`, or an external host
// driving a streaming provider, neither of which ever opens a turn or a model
// call — is identified by its prompt run and tool call alone. A definition that
// demands turn_id and model_call_id unconditionally is 74's retired shape, and
// finding it here means the database drifted back to a constraint that rejects
// every provider approval the broker writes.
var approvalIdentityFragments = []string{
	"prompt_run_id is not null",
	"tool_call_id is not null",
	"credential_id is null or turn_id is not null and model_call_id is not null",
}

// flattenConstraintDefinition renders pg_get_constraintdef's output as one
// lower-case line with its parenthesis nesting dropped, so a fragment can be
// matched without reproducing exactly how PostgreSQL chose to bracket the
// expression it deparsed.
func flattenConstraintDefinition(definition string) string {
	unbracketed := strings.NewReplacer("(", " ", ")", " ").Replace(definition)
	return strings.ToLower(strings.Join(strings.Fields(unbracketed), " "))
}

type migrationLock struct {
	db   *sql.DB
	conn *sql.Conn
	key  int32

	once sync.Once
	err  error
}

func reserveMigrationConn(ctx context.Context, connect func(context.Context) (*sql.Conn, error)) (*sql.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, postgresStartupTimeout)
	defer cancel()

	for delay := time.Second; ; delay = min(2*delay, 10*time.Second) {
		conn, err := connect(ctx)
		if !postgresStarting(err) {
			return conn, err
		}
		if delay == time.Second {
			logger.Warnf("PostgreSQL is not ready (57P03), waiting up to %s before Captain migrations", postgresStartupTimeout)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for PostgreSQL: %w: %w", ctx.Err(), err)
		case <-time.After(delay):
		}
	}
}

// pgx joins failures across addresses. A permanent error on any address
// must not be hidden by a startup error on another.
func postgresStarting(err error) bool {
	for err != nil {
		switch e := err.(type) {
		case *pgconn.PgError:
			return e.Code == "57P03"
		case interface{ Unwrap() []error }:
			causes := e.Unwrap()
			for _, cause := range causes {
				if !postgresStarting(cause) {
					return false
				}
			}
			return len(causes) > 0
		}
		err = errors.Unwrap(err)
	}
	return false
}

// AcquireMigrationLock serializes a host apply with Captain through verification.
// The caller must close the returned handle.
func AcquireMigrationLock(ctx context.Context, request ApplyRequest) (MigrationLockHandle, error) {
	db, err := commonsdb.NewDB(request.Connection)
	if err != nil {
		return nil, fmt.Errorf("open advisory-lock database: %w", err)
	}
	conn, err := reserveMigrationConn(ctx, db.Conn)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("reserve advisory-lock connection: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1, $2)`,
		captainMigrationLockNamespace, migrationLockKey(request.Schema)); err != nil {
		_ = conn.Close()
		_ = db.Close()
		return nil, fmt.Errorf("lock Captain migration scope: %w", err)
	}
	return &migrationLock{db: db, conn: conn, key: migrationLockKey(request.Schema)}, nil
}

func (lock *migrationLock) Close() error {
	if lock == nil {
		return nil
	}
	lock.once.Do(func() {
		var cleanupErrors []error
		if lock.conn != nil {
			ctx, cancel := context.WithTimeout(context.Background(), migrationUnlockTimeout)
			var unlocked bool
			if err := lock.conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock($1, $2)`,
				captainMigrationLockNamespace, lock.key).Scan(&unlocked); err != nil {
				cleanupErrors = append(cleanupErrors, fmt.Errorf("unlock Captain migration scope: %w", err))
			} else if !unlocked {
				cleanupErrors = append(cleanupErrors, errors.New("captain migration advisory lock was not held"))
			}
			cancel()
			if err := lock.conn.Close(); err != nil {
				cleanupErrors = append(cleanupErrors, fmt.Errorf("close Captain migration lock connection: %w", err))
			}
		}
		if lock.db != nil {
			if err := lock.db.Close(); err != nil {
				cleanupErrors = append(cleanupErrors, fmt.Errorf("close Captain migration lock database: %w", err))
			}
		}
		lock.err = errors.Join(cleanupErrors...)
	})
	return lock.err
}

func migrationLockKey(schemaName string) int32 {
	if schemaName == DefaultSchema {
		return captainMigrationLockKey
	}
	digest := sha256.Sum256([]byte(schemaName))
	return int32(binary.BigEndian.Uint32(digest[:4]))
}
