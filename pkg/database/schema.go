package database

import (
	"fmt"
	"reflect"
	"sync"

	"github.com/flanksource/captain/migrations"
	commonsmigrate "github.com/flanksource/commons-db/migrate"
	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// Captain names the schema of every object it queries and never changes a
// connection's search_path: the pool can belong to a host whose own queries
// depend on it. Models get their schema from captainNamer, raw SQL from
// relation.

type captainNamer struct {
	schema.NamingStrategy
	schema string
}

// tableName is a model's table. A host that queries a Captain model through its
// own GORM handle gets the bare name, resolved on its search_path.
func tableName(namer schema.Namer, name string) string {
	if captain, ok := namer.(captainNamer); ok {
		return captain.schema + "." + name
	}
	return name
}

// relation is the schema-qualified SQL name of a Captain table, view or
// function, for use in raw SQL on tx.
func relation(tx *gorm.DB, name string) string {
	if captain, ok := tx.NamingStrategy.(captainNamer); ok {
		return qualify(captain.schema, name)
	}
	return name
}

func qualify(schemaName, name string) string {
	return pgx.Identifier{schemaName}.Sanitize() + "." + name
}

// Relation is the schema-qualified SQL name of a Captain table, view or
// function, for raw SQL run through Gorm.
func (db *DB) Relation(name string) string { return qualify(db.schema, name) }

// schemaModels holds one unconnected GORM handle per schema. GORM caches a
// model's table name with the model, so handles for different schemas cannot
// share that cache, while every handle for one schema should.
var schemaModels sync.Map

// scopeGorm returns a handle on host's pool, or on its transaction, whose
// models live in schemaName. It keeps host's settings and callbacks, so tracing
// and other plugins still see Captain's statements, and leaves host unchanged.
func scopeGorm(host *gorm.DB, schemaName string) (*gorm.DB, error) {
	if host.Config == nil || host.Statement == nil {
		return host, nil // A placeholder without a connection: nothing to scope.
	}
	models, ok := schemaModels.Load(schemaName)
	if !ok {
		opened, err := gorm.Open(nil, &gorm.Config{DisableAutomaticPing: true})
		if err != nil {
			return nil, fmt.Errorf("prepare Captain models for schema %q: %w", schemaName, err)
		}
		models, _ = schemaModels.LoadOrStore(schemaName, opened)
	}

	config := *models.(*gorm.DB).Config
	from, to := reflect.ValueOf(host.Config).Elem(), reflect.ValueOf(&config).Elem()
	for i := range from.NumField() {
		if from.Type().Field(i).IsExported() {
			to.Field(i).Set(from.Field(i))
		}
	}
	config.NamingStrategy = captainNamer{
		NamingStrategy: schema.NamingStrategy{IdentifierMaxLength: 63}, schema: schemaName,
	}
	// Opening with these would connect and register everything a second time.
	config.Dialector, config.Plugins = nil, nil
	config.PrepareStmt, config.DisableAutomaticPing = false, true
	scoped, err := gorm.Open(nil, &config)
	if err != nil {
		return nil, fmt.Errorf("scope Captain models to schema %q: %w", schemaName, err)
	}
	scoped.Dialector, scoped.Plugins = host.Dialector, host.Plugins
	*scoped.Callback() = *host.Callback()
	scoped.Statement.ConnPool = host.Statement.ConnPool
	scoped.Statement.Context = host.Statement.Context
	return scoped, nil
}

// newDB wraps a GORM pool whose Captain objects are in schemaName.
func newDB(host *gorm.DB, schemaName string) (*DB, error) {
	if err := commonsmigrate.ValidateSchemaName(schemaName); err != nil {
		return nil, fmt.Errorf("captain database schema: %w", err)
	}
	scoped, err := scopeGorm(host, schemaName)
	if err != nil {
		return nil, err
	}
	return &DB{gorm: scoped, host: host, schema: schemaName}, nil
}

// scopedOptions reads options for a caller that supplies its own pool.
func scopedOptions(optionFns []Option) (openOptions, error) {
	options := openOptions{schema: migrations.DefaultSchema}
	for _, option := range optionFns {
		if option != nil {
			option(&options)
		}
	}
	if options.dsn != "" || options.gormSet || options.migrate || options.maxOpenConns != 0 {
		return options, fmt.Errorf("captain database: only WithSchema applies to a host-owned GORM pool")
	}
	return options, nil
}
