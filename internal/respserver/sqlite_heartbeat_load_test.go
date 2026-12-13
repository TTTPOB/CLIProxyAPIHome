//go:build sqliteprobe

package respserver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	coreauth "github.com/router-for-me/CLIProxyAPIHome/internal/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPIHome/internal/cluster"
	"github.com/router-for-me/CLIProxyAPIHome/internal/config"
	"github.com/router-for-me/CLIProxyAPIHome/internal/home"
	"github.com/router-for-me/CLIProxyAPIHome/internal/registry"
)

// GOMAXPROCS=2 go test -tags sqliteprobe -run '^TestSQLiteHeartbeatLoad$' -count=1 -v ./internal/respserver
// The held cursor is a positive control, not a claim about overview query duration.
// The SQL arms use one continuous overview client and a 10 Hz dispatch/usage client.
func TestSQLiteHeartbeatLoad(t *testing.T) {
	if runtime.GOMAXPROCS(0) != 2 {
		t.Fatal("run with GOMAXPROCS=2")
	}
	for _, workload := range []string{"cursor", "overview"} {
		for _, mode := range []string{"shared", "isolated"} {
			t.Run(workload+"/"+mode, func(t *testing.T) {
				runSQLiteHeartbeatLoad(t, workload == "cursor", mode == "isolated")
			})
		}
	}
}

func runSQLiteHeartbeatLoad(t *testing.T, hold, isolated bool) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	db, err := cluster.OpenSQLite(ctx, filepath.Join(t.TempDir(), "home.db"))
	must(err)
	writer, err := db.DB()
	must(err)
	t.Cleanup(func() { must(writer.Close()) })
	must(cluster.AutoMigrate(db))
	repo := cluster.NewRepository(db)
	reader := writer
	if isolated {
		reader, err = repo.OpenObservabilityPool(ctx)
		must(err)
		if reader == nil || reader == writer {
			t.Fatal("missing separate reader pool")
		}
		t.Cleanup(func() { must(reader.Close()) })
	}
	if writer.Stats().MaxOpenConnections != 1 {
		t.Fatal("expected a single writer connection")
	}
	const seedRows = 40000
	if !hold {
		must(db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ?)
			INSERT INTO usage (timestamp, created_at, provider, model, latency_ms, total_tokens, payload)
			SELECT datetime('now', '-' || i || ' seconds'), CURRENT_TIMESTAMP, 'openai', 'probe-' || (i%8), i%2000, 100, '{}' FROM n`, seedRows).Error)
	}
	client := newHeartbeatLoadRuntime(t, repo)
	coord := cluster.NewCoordinator(repo, cluster.NodeIdentity{IP: "127.0.0.1", Port: 8317}, cluster.CoordinatorOptions{})
	must(coord.Initialize(ctx))
	handler := cluster.NewRESPHandler(coord, nil, repo)
	lifetime, err := handler.SubscribeMembership(ctx, "probe", "probe", 0, 0, false, "")
	must(err)
	if lifetime.HeartbeatTimeout != 3*time.Second {
		t.Fatalf("unexpected heartbeat timeout %s", lifetime.HeartbeatTimeout)
	}
	reg := NewFingerprintRegistry()
	server := Server{cluster: handler, fingerprints: reg}
	live, err := reg.watchSubscriptionLiveness(lifetime)
	must(err)
	defer func() { must(reg.Fence(context.Background(), lifetime, 0)) }()
	reg.mu.Lock()
	fenced := reg.entryLocked(lifetimeKey(lifetime)).fencedSignal
	reg.mu.Unlock()
	must(server.refreshSubscriptionLiveness(ctx, lifetime, live))

	before := writer.Stats()
	duration := 105*time.Second + 500*time.Millisecond
	var cursor *sql.Rows
	if hold {
		duration = 4500 * time.Millisecond
		cursor, err = reader.QueryContext(ctx, "SELECT * FROM home_process_incarnation")
		must(err)
		if !cursor.Next() {
			t.Fatalf("no open cursor: %v", cursor.Err())
		}
	}
	load, stop := context.WithTimeout(ctx, duration)
	defer stop()
	var workers sync.WaitGroup
	var reads, dispatches, writes int
	workers.Go(func() {
		if hold {
			<-time.After(3500 * time.Millisecond)
			if errClose := cursor.Close(); errClose != nil {
				t.Error(errClose)
			}
			return
		}
		for load.Err() == nil {
			overview, errRead := repo.UsageObservabilityOverview(ctx, cluster.UsageObservabilityOverviewQuery{})
			if errRead != nil || overview.Totals.RequestCount < seedRows {
				t.Errorf("overview count=%d err=%v", overview.Totals.RequestCount, errRead)
				return
			}
			reads++
		}
	})
	workers.Go(func() {
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-load.Done():
				return
			case <-tick.C:
			}
			result, errDispatch := client.DispatchForAPIKey(ctx, "probe-model", http.Header{"X-Session-ID": {"probe-session"}}, "")
			if errDispatch != nil || result == nil {
				t.Errorf("dispatch failed: %v", errDispatch)
				return
			}
			dispatches++
			now := time.Now().UTC()
			payload := fmt.Sprintf(`{"timestamp":%q,"execution_id":"probe-%d","auth_index":%q,"provider":"openai","model":"probe-model","latency_ms":50}`, now.Format(time.RFC3339Nano), dispatches, result.AuthID)
			persisted, inserted, errWrite := client.PersistClusterUsagePayload(ctx, payload, now)
			if errWrite != nil || !persisted || !inserted {
				t.Errorf("usage persisted=%t inserted=%t err=%v", persisted, inserted, errWrite)
				return
			}
			writes++
		}
	})

	var latencies []time.Duration
	var timeouts int
	ticker := time.NewTicker(subscriptionHeartbeatInterval)
	defer ticker.Stop()
heartbeat:
	for {
		select {
		case <-load.Done():
			break heartbeat
		case <-fenced:
			break heartbeat
		case <-ticker.C:
		}
		start := time.Now()
		errRefresh := server.refreshSubscriptionLiveness(ctx, lifetime, live)
		latencies = append(latencies, time.Since(start))
		if cluster.IsLifecycleTimeout(errRefresh) || errors.Is(errRefresh, errSubscriptionHeartbeatExpired) {
			timeouts++
			break
		}
		if errRefresh != nil {
			t.Error(errRefresh)
			break
		}
	}
	// A deadline error and the watchdog's signal can arrive in either order.
	// Do not count a fence caused by stopping heartbeats while draining a long overview.
	wasFenced := false
	if timeouts > 0 {
		select {
		case <-fenced:
			wasFenced = true
		case <-time.After(time.Second):
		}
	} else {
		select {
		case <-fenced:
			wasFenced = true
		default:
		}
	}
	// Keep the offered load window fixed even after a fence and drain in-flight operations.
	workers.Wait()
	after := writer.Stats()
	n := len(latencies)
	if n == 0 || writes == 0 || (!hold && reads == 0) {
		t.Fatalf("incomplete load: heartbeats=%d writes=%d overviews=%d", n, writes, reads)
	}
	slices.Sort(latencies)
	// Nearest rank, including timeouts. With fewer than 100 attempts p99 is just the maximum.
	t.Logf("window=%s heartbeats=%d timeouts=%d p95=%s p99=%s max=%s fenced=%t dispatches=%d writes=%d overviews=%d writer_waits=%d writer_wait=%s",
		duration, n, timeouts, latencies[(95*n-1)/100], latencies[(99*n-1)/100], latencies[n-1], wasFenced, dispatches, writes, reads, after.WaitCount-before.WaitCount, after.WaitDuration-before.WaitDuration)
	if isolated && (wasFenced || timeouts > 0) {
		t.Error("isolated reader disrupted subscription liveness")
	}
	if hold && !isolated && (!wasFenced || timeouts == 0) {
		t.Error("shared cursor did not reproduce timeout and fence")
	}
}

func newHeartbeatLoadRuntime(t *testing.T, repo *cluster.Repository) *home.Runtime {
	t.Helper()
	const id = "11111111-1111-4111-8111-111111111111"
	auth := &coreauth.Auth{ID: id, Index: id, Provider: "openai", Status: coreauth.StatusActive,
		Attributes: map[string]string{"api_key": "<TEST_API_KEY>"},
		Metadata:   map[string]any{"home_config_models": []map[string]any{{"id": "probe-model", "name": "probe-model", "user_defined": true}}},
	}
	if _, errUpsert := repo.UpsertAuth(t.Context(), auth, "upsert"); errUpsert != nil {
		t.Fatal(errUpsert)
	}
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(id) })
	client, err := home.NewRuntime(&config.Config{Routing: config.RoutingConfig{SessionAffinity: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Stop)
	client.SetClusterAdapter(cluster.NewRuntimeAdapter(repo, "127.0.0.1"))
	if errLoad := client.ReloadAuths(t.Context()); errLoad != nil {
		t.Fatal(errLoad)
	}
	return client
}
