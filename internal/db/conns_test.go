package db

import (
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestDefaultMaxConns(t *testing.T) {
	for cpus, want := range map[int]int32{1: 8, 2: 8, 4: 8, 6: 12, 8: 16, 16: 32, 24: 32, 32: 32, 64: 64} {
		if got := defaultMaxConns(cpus); got != want {
			t.Errorf("%d CPUs: %d, want %d", cpus, got, want)
		}
	}
}

func TestLimitedMaxConns(t *testing.T) {
	for _, c := range []struct {
		cpus, usable int
		want         int32
	}{
		{4, 97, 8}, {8, 97, 16}, {16, 97, 32}, {64, 97, 64}, // PostgreSQL's default
		{4, 17, 8}, {6, 17, 8}, {8, 17, 8}, // max_connections = 20
		{4, 22, 8}, {6, 22, 12}, {8, 22, 11}, {16, 22, 16}, // max_connections = 25
		{4, 10, 4}, {4, 1, 4}, {8, 0, 8}, {8, -3, 8},
	} {
		if got := limitedMaxConns(c.cpus, c.usable); got != c.want {
			t.Errorf("%d CPUs, %d usable: %d, want %d", c.cpus, c.usable, got, c.want)
		}
	}
}

func TestPoolSizeOfAConnectionString(t *testing.T) {
	small := smallMaxConns(runtime.NumCPU())
	for dsn, want := range map[string][2]int32{
		"postgres://u:p@h/d":                       {small, small},
		"postgres://u:p@h/d?pool_min_conns=1":      {small, small},
		"host=h user=u dbname=d":                   {small, small},
		"postgres://u:p@h/d?pool_max_conns=3":      {3, 3},
		"postgres://u:p@h/d?pool_max_conns=150":    {150, 150},
		"host=h user=u dbname=d pool_max_conns=60": {60, 60},
	} {
		config, err := poolConfig(dsn, runtime.NumCPU())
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

// Without a limit, a connection that has gone silent holds up whoever asks the pool for one.
func TestIdleConnectionsHaveToAnswer(t *testing.T) {
	config, err := poolConfig("postgres://u:p@127.0.0.1/db", 4)
	if err != nil {
		t.Fatal(err)
	}
	if config.PingTimeout <= 0 || config.PingTimeout > 5*time.Second {
		t.Errorf("ping timeout %s", config.PingTimeout)
	}
}
