package db

import (
	"runtime"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestDefaultMaxConns(t *testing.T) {
	for cpus, want := range map[int]int32{1: 8, 2: 8, 4: 8, 6: 12, 8: 16, 16: 32, 24: 32, 32: 32, 64: 64} {
		if got := defaultMaxConns(cpus); got != want {
			t.Errorf("%d CPUs: %d, want %d", cpus, got, want)
		}
	}
}

func TestPoolSizeOfAConnectionString(t *testing.T) {
	standard, second := defaultMaxConns(runtime.NumCPU()), int32(max(4, runtime.NumCPU()))
	for dsn, want := range map[string][2]int32{
		"postgres://u:p@h/d":                       {standard, second},
		"postgres://u:p@h/d?pool_min_conns=1":      {standard, second},
		"host=h user=u dbname=d":                   {standard, second},
		"postgres://u:p@h/d?pool_max_conns=3":      {3, 3},
		"postgres://u:p@h/d?pool_max_conns=150":    {150, 150},
		"host=h user=u dbname=d pool_max_conns=60": {60, 60},
	} {
		config, err := poolConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		if got := [2]int32{config.MaxConns, SecondPoolConns(config)}; got != want {
			t.Errorf("%s: pools of %v, want %v", dsn, got, want)
		}
		plain, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		if config.MinConns != plain.MinConns || config.MinIdleConns != 0 {
			t.Errorf("%s: keeps %d and %d idle connections open", dsn, config.MinConns, config.MinIdleConns)
		}
	}
}
