package db

import (
	"regexp"
	"strings"
	"testing"
)

// Each migration that changes the list of drop reasons replaces all of it. One that is
// numbered or merged in the wrong order would take reasons out again.
func TestDropReasonsAreNeverTakenOut(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	list := regexp.MustCompile(`(?is)site_drop_daily_reason_check\s+CHECK\s*\(reason IN \((.*?)\)\)`)
	word := regexp.MustCompile(`'([a-z_]+)'`)
	var before []string
	var from string
	lists := 0
	for _, m := range migrations {
		found := list.FindStringSubmatch(m.sql)
		if found == nil {
			continue
		}
		lists++
		for _, reason := range before {
			if !strings.Contains(found[1], reason) {
				t.Errorf("%s lacks %s, which %s has", m.name, reason, from)
			}
		}
		before, from = word.FindAllString(found[1], -1), m.name
	}
	if lists < 5 {
		t.Errorf("%d lists found", lists)
	}
}
