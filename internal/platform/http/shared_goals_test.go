package platformhttp

import (
	"reflect"
	"testing"

	"supermetry/internal/api"
)

func TestSharedGoalsKeepCachedRowsPrivate(t *testing.T) {
	cached := api.QueryResponse{
		Columns: []string{"goal", "conversions", "value"},
		Rows:    []map[string]any{{"goal": "42", "conversions": 3, "value": "/private", "goal_name": "Old"}},
	}
	named := sharedGoals(cached, map[int64]string{42: "Current"})
	plain := sharedGoals(cached, nil)
	if !reflect.DeepEqual(named.Rows, []map[string]any{{"goal": "42", "conversions": 3, "goal_name": "Current"}}) ||
		!reflect.DeepEqual(plain.Rows, []map[string]any{{"goal": "42", "conversions": 3}}) ||
		!reflect.DeepEqual(plain.Columns, []string{"goal", "conversions"}) ||
		cached.Rows[0]["goal_name"] != "Old" || cached.Columns[2] != "value" {
		t.Fatalf("named %v, plain %v, cache %v", named, plain, cached)
	}
}
