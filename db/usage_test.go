// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package db

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestCountByStatus(t *testing.T) {
	store := startPostgres(t)
	ctx := context.Background()

	got, err := store.CountByStatus(ctx)
	if err != nil {
		t.Fatalf("CountByStatus on an empty table: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("empty table counts = %v, want none", got)
	}

	for i := 0; i < 3; i++ {
		if err := store.EnqueueIfAbsent(ctx, uid(t, "p"+string(rune('a'+i))), 1, "o", "files"); err != nil {
			t.Fatalf("EnqueueIfAbsent: %v", err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := store.InsertReady(ctx, uid(t, "r"+string(rune('a'+i))), 1, "o", "files", "pid"); err != nil {
			t.Fatalf("InsertReady: %v", err)
		}
	}
	gen := uid(t, "gen")
	if err := store.EnqueueIfAbsent(ctx, gen, 1, "o", "files"); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.Claim(ctx, gen, 1, "inst"); err != nil || !ok {
		t.Fatalf("Claim: %v %v", ok, err)
	}
	uns := uid(t, "uns")
	if err := store.EnqueueIfAbsent(ctx, uns, 1, "o", "files"); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.Claim(ctx, uns, 1, "inst"); err != nil || !ok {
		t.Fatalf("Claim: %v %v", ok, err)
	}
	if err := store.MarkUnsupported(ctx, uns, 1, "inst"); err != nil {
		t.Fatal(err)
	}

	got, err = store.CountByStatus(ctx)
	if err != nil {
		t.Fatalf("CountByStatus: %v", err)
	}
	want := map[string]int64{StatusPending: 3, StatusReady: 2, StatusGenerating: 1, StatusUnsupported: 1}
	if len(got) != len(want) {
		t.Fatalf("counts = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("count[%s] = %d, want %d", k, got[k], v)
		}
	}
	if _, ok := got[StatusFailed]; ok {
		t.Errorf("a status without rows must be absent, got %v", got)
	}
}

func TestCountReadyAccessedSince(t *testing.T) {
	store := startPostgres(t)
	ctx := context.Background()

	recent, old, pending := uid(t, "recent"), uid(t, "old"), uid(t, "pending")
	for _, id := range []string{recent, old} {
		if err := store.InsertReady(ctx, id, 1, "o", "files", "pid"); err != nil {
			t.Fatalf("InsertReady: %v", err)
		}
	}
	if err := store.EnqueueIfAbsent(ctx, pending, 1, "o", "files"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE video_preview SET last_accessed_at = now() - interval '10 days' WHERE file_id = $1`, old); err != nil {
		t.Fatal(err)
	}

	n, err := store.CountReadyAccessedSince(ctx, time.Now().Add(-7*24*time.Hour))
	if err != nil {
		t.Fatalf("CountReadyAccessedSince: %v", err)
	}
	if n != 1 {
		t.Errorf("last 7 days = %d, want 1 (the old READY and the PENDING row do not count)", n)
	}
	n, err = store.CountReadyAccessedSince(ctx, time.Now().Add(-30*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("last 30 days = %d, want 2", n)
	}
}

func TestUsageTransactionIsReadOnlyWithStatementTimeout(t *testing.T) {
	store := startPostgres(t)
	ctx := context.Background()
	err := store.readOnlyTx(ctx, func(tx pgx.Tx) error {
		var timeout, ro string
		if err := tx.QueryRow(ctx, `SHOW statement_timeout`).Scan(&timeout); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SHOW transaction_read_only`).Scan(&ro); err != nil {
			return err
		}
		if timeout != "2min" || ro != "on" {
			t.Errorf("statement_timeout=%q transaction_read_only=%q, want 2min and on", timeout, ro)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("readOnlyTx: %v", err)
	}
	err = store.readOnlyTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM video_preview`)
		return err
	})
	if err == nil {
		t.Error("a write inside the usage transaction must fail")
	}
	if store.PoolStat() == nil {
		t.Error("PoolStat returned nil")
	}
}
