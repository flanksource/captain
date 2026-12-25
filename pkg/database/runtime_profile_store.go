// Storage for reusable runtime presets. Profiles, which compose presets, live in
// runtime_profile_store_profiles.go and share the sentinels and helpers here.
//
// Each record lives in a namespace, an opaque key a host keeps its records
// apart by (such as an organization); captain's own records are in the empty
// one. Every read and write is confined to the namespace it names. Names are
// unique case-insensitively within a namespace (enforced by the namespace,
// lower(name) index) because records are referenced by name from profiles,
// prompt frontmatter and CLI flags, where two spellings of one name would be
// indistinguishable.

package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

var (
	ErrRuntimePresetNotFound  = errors.New("captain runtime preset not found")
	ErrRuntimeProfileNotFound = errors.New("captain runtime profile not found")
	ErrRuntimeNameTaken       = errors.New("captain runtime name is already taken")
	ErrRuntimeInvalid         = errors.New("invalid captain runtime record")
)

type runtimePresetRecord struct {
	ID          uuid.UUID             `gorm:"column:id;type:uuid;primaryKey"`
	Namespace   string                `gorm:"column:namespace"`
	Name        string                `gorm:"column:name"`
	Description *string               `gorm:"column:description"`
	Scope       api.SpecLayerScope    `gorm:"column:scope"`
	Spec        api.RuntimePresetSpec `gorm:"column:spec;serializer:json;type:jsonb"`
	Presets     []string              `gorm:"column:presets;serializer:json;type:jsonb"`
	CreatedAt   time.Time             `gorm:"column:created_at"`
	UpdatedAt   time.Time             `gorm:"column:updated_at"`
	Order       int                   `gorm:"column:sort_order"`
}

func (runtimePresetRecord) TableName(namer schema.Namer) string {
	return tableName(namer, "captain_runtime_presets")
}

// RuntimePreset is a stored preset as listings and the catalog see it.
type RuntimePreset struct {
	ID          uuid.UUID             `json:"id"`
	Name        string                `json:"name"`
	Description string                `json:"description,omitempty"`
	Scope       api.SpecLayerScope    `json:"scope"`
	Spec        api.RuntimePresetSpec `json:"spec"`
	Presets     []string              `json:"presets"`
	CreatedAt   time.Time             `json:"createdAt"`
	UpdatedAt   time.Time             `json:"updatedAt"`
	Order       int                   `json:"order,omitempty" yaml:"order,omitempty"`
}

// RuntimePresetInput is everything a caller authors; ids and timestamps are
// assigned by the store.
type RuntimePresetInput struct {
	Name        string
	Description string
	Scope       api.SpecLayerScope
	Spec        api.RuntimePresetSpec
	Presets     []string
	Order       int
}

// ListRuntimePresets returns every preset in namespace ordered by name, always
// as a slice so an empty catalog marshals as [].
func (db *DB) ListRuntimePresets(ctx context.Context, namespace string) ([]RuntimePreset, error) {
	if err := db.requireGorm(); err != nil {
		return nil, err
	}
	var records []runtimePresetRecord
	if err := db.gorm.WithContext(ctx).Where("namespace = ?", namespace).Order("lower(name), id").Find(&records).Error; err != nil {
		return nil, fmt.Errorf("list captain runtime presets: %w", err)
	}
	presets := make([]RuntimePreset, 0, len(records))
	for _, record := range records {
		presets = append(presets, record.toPreset())
	}
	return presets, nil
}

func (db *DB) GetRuntimePreset(ctx context.Context, namespace string, id uuid.UUID) (*RuntimePreset, error) {
	return db.findRuntimePreset(ctx, namespace, "id = ?", id)
}

// FindRuntimePresetByName resolves a preset by its case-insensitive name.
func (db *DB) FindRuntimePresetByName(ctx context.Context, namespace, name string) (*RuntimePreset, error) {
	return db.findRuntimePreset(ctx, namespace, "lower(name) = lower(?)", strings.TrimSpace(name))
}

func (db *DB) findRuntimePreset(ctx context.Context, namespace, query string, arg any) (*RuntimePreset, error) {
	if err := db.requireGorm(); err != nil {
		return nil, err
	}
	var record runtimePresetRecord
	if err := db.gorm.WithContext(ctx).Where("namespace = ?", namespace).First(&record, query, arg).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: %v", ErrRuntimePresetNotFound, arg)
		}
		return nil, fmt.Errorf("get captain runtime preset: %w", err)
	}
	preset := record.toPreset()
	return &preset, nil
}

func (db *DB) CreateRuntimePreset(ctx context.Context, namespace string, input RuntimePresetInput) (*RuntimePreset, error) {
	if err := db.requireGorm(); err != nil {
		return nil, err
	}
	record, err := runtimePresetRecordFrom(uuid.New(), input)
	if err != nil {
		return nil, err
	}
	record.Namespace = namespace
	if err := db.gorm.WithContext(ctx).Create(&record).Error; err != nil {
		return nil, runtimeWriteError("create captain runtime preset", record.Name, err)
	}
	return db.GetRuntimePreset(ctx, namespace, record.ID)
}

// UpdateRuntimePreset replaces every authored field and bumps updated_at.
func (db *DB) UpdateRuntimePreset(ctx context.Context, namespace string, id uuid.UUID, input RuntimePresetInput) (*RuntimePreset, error) {
	if err := db.requireGorm(); err != nil {
		return nil, err
	}
	record, err := runtimePresetRecordFrom(id, input)
	if err != nil {
		return nil, err
	}
	spec, err := json.Marshal(record.Spec)
	if err != nil {
		return nil, fmt.Errorf("encode captain runtime preset spec: %w", err)
	}
	presets, err := json.Marshal(record.Presets)
	if err != nil {
		return nil, fmt.Errorf("encode captain runtime preset references: %w", err)
	}
	result := db.gorm.WithContext(ctx).Model(&runtimePresetRecord{}).Where("namespace = ? AND id = ?", namespace, id).Updates(map[string]any{
		"name": record.Name, "description": record.Description, "scope": record.Scope, "sort_order": record.Order,
		"spec": gorm.Expr("?::jsonb", string(spec)), "presets": gorm.Expr("?::jsonb", string(presets)),
		"updated_at": clause.Expr{SQL: "now()"},
	})
	if result.Error != nil {
		return nil, runtimeWriteError("update captain runtime preset", record.Name, result.Error)
	}
	if result.RowsAffected == 0 {
		return nil, fmt.Errorf("%w: %s", ErrRuntimePresetNotFound, id)
	}
	return db.GetRuntimePreset(ctx, namespace, id)
}

func (db *DB) DeleteRuntimePreset(ctx context.Context, namespace string, id uuid.UUID) error {
	if err := db.requireGorm(); err != nil {
		return err
	}
	result := db.gorm.WithContext(ctx).Delete(&runtimePresetRecord{}, "namespace = ? AND id = ?", namespace, id)
	if result.Error != nil {
		return fmt.Errorf("delete captain runtime preset: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return fmt.Errorf("%w: %s", ErrRuntimePresetNotFound, id)
	}
	return nil
}

// runtimePresetRecordFrom validates the input the way the catalog resolver
// will, so an unusable preset is refused at write time rather than at the first
// profile that references it.
func runtimePresetRecordFrom(id uuid.UUID, input RuntimePresetInput) (runtimePresetRecord, error) {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" {
		return runtimePresetRecord{}, fmt.Errorf("%w: preset name is required", ErrRuntimeInvalid)
	}
	for index := range input.Presets {
		input.Presets[index] = strings.TrimSpace(input.Presets[index])
	}
	if input.Presets == nil {
		input.Presets = []string{}
	}
	preset := api.RuntimePreset{ID: id.String(), Name: input.Name, Scope: input.Scope, Spec: input.Spec, Presets: input.Presets, Order: input.Order}
	if err := api.ValidateRuntimePreset(preset); err != nil {
		return runtimePresetRecord{}, fmt.Errorf("%w: %v", ErrRuntimeInvalid, err)
	}
	return runtimePresetRecord{
		ID: id, Name: input.Name, Description: nullableTrimmed(input.Description),
		Scope: input.Scope, Spec: input.Spec, Presets: input.Presets, Order: input.Order,
	}, nil
}

func runtimeWriteError(action, name string, err error) error {
	if isUniqueViolation(err) {
		return fmt.Errorf("%w: %q", ErrRuntimeNameTaken, name)
	}
	return fmt.Errorf("%s: %w", action, err)
}

func (r runtimePresetRecord) toPreset() RuntimePreset {
	return RuntimePreset{
		ID: r.ID, Name: r.Name, Description: optionalString(r.Description), Scope: r.Scope,
		Spec: r.Spec, Presets: r.Presets, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Order: r.Order,
	}
}
