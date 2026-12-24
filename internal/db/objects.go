package db

import (
	"regexp"
	"strings"
)

var createStatement = regexp.MustCompile(`(?im)^\s*create\s+(?:or\s+replace\s+)?(?:unlogged\s+)?(table|function)\s+(?:if\s+not\s+exists\s+)?([a-z0-9_]+)`)

// Objects are the tables and functions that the migrations create, with the
// version of the migration that creates each. Partitions made while Supermetry
// runs are not in it.
type Objects struct {
	Tables, Functions map[string]int
	Versions          map[int]bool // every embedded migration
}

// OwnObjects reads the embedded migrations, so that a new one needs no entry in a
// second list.
func OwnObjects() (Objects, error) {
	migrations, err := loadMigrations()
	if err != nil {
		return Objects{}, err
	}
	objects := Objects{Tables: map[string]int{}, Functions: map[string]int{}, Versions: map[int]bool{}}
	for _, migration := range migrations {
		objects.Versions[migration.version] = true
		for _, match := range createStatement.FindAllStringSubmatch(migration.sql, -1) {
			names := objects.Tables
			if strings.EqualFold(match[1], "function") {
				names = objects.Functions
			}
			if _, known := names[strings.ToLower(match[2])]; !known {
				names[strings.ToLower(match[2])] = migration.version
			}
		}
	}
	return objects, nil
}
