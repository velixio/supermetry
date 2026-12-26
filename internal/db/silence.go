package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// SilenceSettings are expressions for a select. They make PostgreSQL end a transaction whose
// client has vanished behind a dead network path. Without them it keeps its locks, and the
// outcome of its commit stays open, for as long as TCP takes to notice: hours. They count for
// this transaction only, and none of them ends a statement that takes long or waits for a lock:
//
//   - idle_in_transaction_session_timeout: the next statement, or the commit, never arrives.
//     10 seconds are below the stop limits, so a stop can still learn the outcome.
//   - tcp_keepalives: the client is gone while a statement reads from it, as COPY does, or
//     runs; 25 seconds.
//   - tcp_user_timeout: an answer is on its way when the path breaks. Keepalives wait for its
//     repeats to end, about 15 minutes. Only Linux has it.
const SilenceSettings = `set_config('idle_in_transaction_session_timeout', '10000', true),
set_config('tcp_keepalives_idle', '10', true), set_config('tcp_keepalives_interval', '5', true), set_config('tcp_keepalives_count', '3', true),
case when version() like '%linux%' then set_config('tcp_user_timeout', '25000', true) end`

// QuietTx begins a transaction with the settings, without a round trip of their own.
var QuietTx = pgx.TxOptions{BeginQuery: "begin; select " + SilenceSettings}

// LimitSilence applies the settings to a transaction. It is the first statement of one that
// keeps rows, keys or a lock that others wait for.
func LimitSilence(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select `+SilenceSettings); err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	return nil
}
