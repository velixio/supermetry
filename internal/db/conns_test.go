package db

import (
	"net"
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

// A place in the pool must not be taken for long by a connection that gets no answer.
func TestConnectionsOfTheServerHaveToBeMadeInTime(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0") // it accepts, and never answers
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	for setting, want := range map[string]time.Duration{"": connectTimeout, "&connect_timeout=2": 2 * time.Second} {
		t.Run(want.String(), func(t *testing.T) {
			t.Parallel()
			began := time.Now()
			_, err := openForServer(t.Context(), "postgres://u:p@"+listener.Addr().String()+"/db?sslmode=disable&pool_max_conns=1"+setting, 4)
			if took := time.Since(began); err == nil || took < want-time.Second || took > want+3*time.Second {
				t.Errorf("%v after %s, want %s", err, took, want)
			}
		})
	}
}

// 0 means no limit, as in libpq. The pool would take it as its default of two minutes.
func TestAConnectTimeoutOfZeroIsNoLimit(t *testing.T) {
	for dsn, want := range map[string]time.Duration{
		"postgres://u:p@h/db":                                   connectTimeout,
		"host=h user=u dbname=db":                               connectTimeout,
		"postgres://u:p@h/db?connect_timeout=3":                 3 * time.Second,
		"postgres://u:p@h/db?connect_timeout=0":                 noConnectTimeout,
		"postgres://u:p@h/db?sslmode=disable&connect_timeout=0": noConnectTimeout,
		"host=h user=u dbname=db connect_timeout = 0":           noConnectTimeout,
		"connect_timeout=0 host=h user=u":                       noConnectTimeout,
	} {
		config, err := serverConfig(dsn, 4)
		if err != nil {
			t.Fatal(err)
		}
		if got := config.ConnConfig.ConnectTimeout; got != want {
			t.Errorf("%s: %s, want %s", dsn, got, want)
		}
	}
	t.Setenv("PGCONNECT_TIMEOUT", "0")
	if config, err := serverConfig("postgres://u:p@h/db", 4); err != nil || config.ConnConfig.ConnectTimeout != noConnectTimeout {
		t.Errorf("PGCONNECT_TIMEOUT=0: %v, %v", config.ConnConfig.ConnectTimeout, err)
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
