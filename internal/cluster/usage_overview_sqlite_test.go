package cluster

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func sqliteModelRankingsFixture(t testing.TB, n int) (*Repository, UsageObservabilityOverviewQuery) {
	t.Helper()
	ctx := context.Background()
	db, errOpen := OpenSQLite(ctx, filepath.Join(t.TempDir(), "home.db"))
	if errOpen != nil {
		t.Fatal(errOpen)
	}
	sqlDB, errDB := db.DB()
	if errDB != nil {
		t.Fatal(errDB)
	}
	t.Cleanup(func() {
		if errClose := sqlDB.Close(); errClose != nil {
			t.Error(errClose)
		}
	})
	if errMigrate := AutoMigrate(db); errMigrate != nil {
		t.Fatal(errMigrate)
	}
	start := time.Date(2025, 5, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	// Twenty common cheap models; twenty rare expensive models. Vary latency
	// independently, and include fully invalid latencies and tied ranking keys.
	if errSeed := db.Exec(`WITH RECURSIVE seq(n) AS (SELECT 0 WHERE ? > 0 UNION ALL SELECT n+1 FROM seq WHERE n+1 < ?)
		INSERT INTO usage(timestamp, created_at, payload, model, provider, auth_index, auth_type, endpoint, home_ip, failed, fail_status_code, latency_ms, total_tokens, input_tokens)
		SELECT ?, ?, '{}', CASE WHEN n%100 = 0 THEN '' WHEN n%100 = 1 THEN ' ' WHEN n%100 < 80 THEN printf('cheap-%02d', n%20) ELSE printf('expensive-%02d', n%20) END,
			printf('provider-%d', n%3), printf('auth-%d', n%11), 'oauth', printf('/endpoint-%d', n%4), '192.0.2.1',
			n%13=0, CASE WHEN n%13=0 THEN 429 ELSE 0 END,
			CASE WHEN n%20=3 OR n%13=0 THEN -1 ELSE n%31 END, CASE WHEN n%100 < 80 THEN 10 ELSE 500+n%20 END, 5
		FROM seq`, n, n, start, start).Error; errSeed != nil {
		t.Fatal(errSeed)
	}
	return NewRepository(db), UsageObservabilityOverviewQuery{From: &start, To: &end, Interval: "hour", Timezone: "UTC"}
}

func TestSQLiteOverviewPropagatesCancellation(t *testing.T) {
	repo, query := sqliteModelRankingsFixture(t, 1)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := repo.UsageObservabilityOverview(ctx, query); !errors.Is(err, context.Canceled) {
		t.Fatalf("overview error = %v, want context cancellation", err)
	}
}

func TestSQLiteOverviewModelRankings(t *testing.T) {
	repo, query := sqliteModelRankingsFixture(t, 1_000)
	filtered := query
	filtered.Provider = "provider-1"
	filtered.Endpoint = "/endpoint-0"
	filtered.HomeIP = "192.0.2.1"
	filtered.CredentialType = "oauth"
	missing := query
	missing.Model = "not-a-model"
	halfOpen := query
	halfOpen.To = halfOpen.From
	for name, q := range map[string]UsageObservabilityOverviewQuery{
		"full": query, "filtered": filtered, "empty": missing, "half-open": halfOpen, "implicit-bounds": {Interval: "hour", Timezone: "UTC"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			aggregateQuery := UsageObservabilityAggregateQuery{
				From: q.From, To: q.To, Provider: q.Provider, Model: q.Model,
				HomeIP: q.HomeIP, Endpoint: q.Endpoint, CredentialType: q.CredentialType,
				GroupBy: "model", Metric: "request_count", Direction: "desc", Limit: 10,
			}
			wantModels, errModels := repo.ListUsageObservabilityAggregates(ctx, aggregateQuery)
			aggregateQuery.Metric = "total_tokens"
			wantEfficiency, errEfficiency := repo.ListUsageObservabilityAggregates(ctx, aggregateQuery)
			overview, errRank := repo.UsageObservabilityOverview(ctx, q)
			if errModels != nil || errEfficiency != nil || errRank != nil {
				t.Fatalf("ranking errors: %v, %v, %v", errModels, errEfficiency, errRank)
			}
			assertOverviewJSONEqual(t, "top models", overview.Top.Models, wantModels.Items)
			assertOverviewJSONEqual(t, "model efficiency", overview.ModelEfficiency, wantEfficiency.Items)
			if name == "full" && (len(wantModels.Items) != 10 || len(wantEfficiency.Items) != 10 || reflect.DeepEqual(wantModels.Items, wantEfficiency.Items)) {
				t.Fatal("fixture must exercise distinct top-10 lists")
			}
		})
	}
}
