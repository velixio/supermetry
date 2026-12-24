package updatehelper

import "testing"

func TestSchemaComparesEveryMigration(t *testing.T) {
	t.Parallel()
	before, err := ParseSchema("5\n1\n2\n")
	if err != nil || before.Version != 5 {
		t.Fatalf("schema %+v, %v", before, err)
	}
	data, err := before.EncodeMigrations()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := Schema{Version: 5}.WithMigrations(data)
	if err != nil {
		t.Fatal(err)
	}
	onlyVersion := Schema{Version: 5} // of an older helper
	for _, tt := range []struct {
		name                       string
		now                        string
		same, kept, oldSame, oldIn bool
	}{
		{"nothing changed", "1 2 5", true, true, true, true},
		{"a lower number was added", "1 2 3 5", false, true, true, true},
		{"a higher number was added", "1 2 5 6", false, true, false, true},
		{"one is missing", "1 5", false, false, true, true},
		{"the highest is missing", "1 2", false, false, false, false},
		{"none", "", false, false, false, false},
	} {
		now, err := ParseSchema(tt.now)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Same(now) != tt.same || stored.KeptIn(now) != tt.kept {
			t.Errorf("%s: same %t, kept %t", tt.name, stored.Same(now), stored.KeptIn(now))
		}
		if onlyVersion.Same(now) != tt.oldSame || onlyVersion.KeptIn(now) != tt.oldIn {
			t.Errorf("%s, only the version known: same %t, kept %t", tt.name, onlyVersion.Same(now), onlyVersion.KeptIn(now))
		}
	}
	for _, output := range []string{"x", "0", "-1", "3 3"} {
		if schema, err := ParseSchema(output); err == nil {
			t.Errorf("%q: %+v", output, schema)
		}
	}
	for _, data := range []string{"", "null", "{}", "[1,1]", "[0]"} {
		if schema, err := onlyVersion.WithMigrations([]byte(data)); err == nil {
			t.Errorf("list %q: %+v", data, schema)
		}
	}
	empty, err := NewSchema(nil)
	if err != nil || empty.Migrations == nil || empty.Same(before) || !empty.KeptIn(before) {
		t.Errorf("empty database: %+v, %v", empty, err)
	}
}
