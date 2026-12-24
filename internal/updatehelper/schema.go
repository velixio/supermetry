package updatehelper

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Schema says which migrations a database has.
type Schema struct {
	Version int64 // the highest one, 0 when there is none
	// Migrations are all of them, in ascending order. It is nil when only the
	// highest one is known: a job that an older helper began has no list.
	Migrations []int64
}

// NewSchema checks the numbers in the table schema_migrations.
func NewSchema(migrations []int64) (Schema, error) {
	sorted := append([]int64{}, migrations...) // not nil: an empty table is known
	slices.Sort(sorted)
	if len(sorted) == 0 {
		return Schema{Migrations: sorted}, nil
	}
	if sorted[0] < 1 || len(slices.Compact(slices.Clone(sorted))) != len(sorted) {
		return Schema{}, errors.New("the list of migrations is invalid")
	}
	return Schema{Version: sorted[len(sorted)-1], Migrations: sorted}, nil
}

// ParseSchema reads one number per line, as psql prints them.
func ParseSchema(output string) (Schema, error) {
	var migrations []int64
	for _, field := range strings.Fields(output) {
		version, err := strconv.ParseInt(field, 10, 64)
		if err != nil {
			return Schema{}, errors.New("the list of migrations is invalid")
		}
		migrations = append(migrations, version)
	}
	return NewSchema(migrations)
}

// EncodeMigrations writes the list for a file next to the state of a job. It is not
// in the state itself, because an older helper refuses a state with a field that it
// does not know.
func (s Schema) EncodeMigrations() ([]byte, error) {
	data, err := json.Marshal(s.Migrations)
	return append(data, '\n'), err
}

// WithMigrations adds the list of EncodeMigrations to a schema of which only the
// version is known.
func (s Schema) WithMigrations(data []byte) (Schema, error) {
	var migrations []int64
	if err := json.Unmarshal(data, &migrations); err != nil {
		return Schema{}, fmt.Errorf("decode the list of migrations: %w", err)
	}
	if migrations == nil {
		return Schema{}, errors.New("the list of migrations is missing")
	}
	listed, err := NewSchema(migrations)
	s.Migrations = listed.Migrations
	return s, err
}

// Same reports whether now has the same migrations as s, the schema before.
func (s Schema) Same(now Schema) bool {
	return s.Version == now.Version && (s.Migrations == nil || slices.Equal(s.Migrations, now.Migrations))
}

// KeptIn reports whether now still has every migration of s, the schema before.
func (s Schema) KeptIn(now Schema) bool {
	for _, version := range s.Migrations {
		if _, found := slices.BinarySearch(now.Migrations, version); !found {
			return false
		}
	}
	return s.Version <= now.Version
}

// Change describes for the log what is different in now.
func (s Schema) Change(now Schema) string {
	if s.Version != now.Version || s.Migrations == nil {
		return fmt.Sprintf("the schema changed from %d to %d", s.Version, now.Version)
	}
	return fmt.Sprintf("the migrations changed: %d before, %d now, the highest is %d", len(s.Migrations), len(now.Migrations), now.Version)
}
