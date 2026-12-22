package dict_test

import (
	"context"
	"fmt"
	"testing"

	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/testpg"
)

// Load compares before it rebuilds. It must still pick up every kind of change
// another process can make, and must not rebuild when there is none.
func TestReloadSeesChangesAndSkipsRebuild(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	values := make([]string, 5000)
	for i := range values {
		values[i] = fmt.Sprintf("/page/%d", i)
	}
	d := dict.New(pool)
	ids, err := d.IDsForSite(ctx, 1, dict.Path, values)
	if err != nil {
		t.Fatal(err)
	}
	reload := func() {
		t.Helper()
		if err := d.Load(ctx); err != nil {
			t.Fatal(err)
		}
	}
	reload()
	full := testing.AllocsPerRun(3, func() {
		if err := dict.New(pool).Load(ctx); err != nil {
			t.Fatal(err)
		}
	})
	if unchanged := testing.AllocsPerRun(3, reload); unchanged > full/2 {
		t.Errorf("an unchanged reload made %.0f allocations, a full one %.0f", unchanged, full)
	}

	other := dict.New(pool)
	added, err := other.IDsForSite(ctx, 2, dict.Path, []string{"/added"})
	if err != nil {
		t.Fatal(err)
	}
	reload()
	if got, ok := d.Value(dict.Path, added[0]); !ok || got != "/added" {
		t.Fatalf("an entry added elsewhere = %q, %v", got, ok)
	}
	if _, err := pool.Exec(ctx, `update dict set value = '/renamed' where kind = $1 and id = $2`, dict.Path, ids[7]); err != nil {
		t.Fatal(err)
	}
	reload()
	if got, _ := d.Value(dict.Path, ids[7]); got != "/renamed" {
		t.Fatalf("an entry renamed elsewhere = %q", got)
	}
	if _, err := pool.Exec(ctx, `delete from dict where kind = $1 and id = $2`, dict.Path, ids[8]); err != nil {
		t.Fatal(err)
	}
	reload()
	if got, ok := d.Value(dict.Path, ids[8]); ok {
		t.Fatalf("an entry deleted elsewhere is still cached as %q", got)
	}
}
