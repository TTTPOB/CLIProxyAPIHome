package cluster

import (
	"context"
	"testing"
	"time"
)

func TestObservabilityQueriesWhilePrimaryIsBusy(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo, closeRepo := newBillingTestRepository(t, ctx)
	defer closeRepo()
	readers, errOpen := repo.OpenObservabilityPool(ctx)
	if errOpen != nil || readers == nil {
		t.Fatalf("open observability pool for file SQLite: %v", errOpen)
	}
	defer func() {
		if errClose := readers.Close(); errClose != nil {
			t.Errorf("close observability pool: %v", errClose)
		}
	}()

	// Writes after pool setup must still commit on the primary and be visible to readers.
	payload := `{"timestamp":"2026-06-10T01:15:00Z","provider":"openai","model":"test-model","request_id":"req-pool","tokens":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`
	if _, errUsage := repo.AppendUsage(ctx, payload, "192.0.2.10"); errUsage != nil {
		t.Fatal(errUsage)
	}
	if _, errLog := repo.AppendAppLog(ctx, "192.0.2.1", "192.0.2.10", `{"line":"test log"}`); errLog != nil {
		t.Fatal(errLog)
	}

	db, errDB := repo.database()
	if errDB != nil {
		t.Fatal(errDB)
	}
	primary, errSQL := db.DB()
	if errSQL != nil {
		t.Fatal(errSQL)
	}
	primary.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Reserve the only primary connection. A query routed there will hit the deadline.
	conn, errConn := primary.Conn(ctx)
	if errConn != nil {
		t.Fatal(errConn)
	}
	defer func() {
		if errClose := conn.Close(); errClose != nil {
			t.Errorf("release primary connection: %v", errClose)
		}
	}()

	overview, errOverview := repo.UsageObservabilityOverview(ctx, UsageObservabilityOverviewQuery{Interval: "hour", Timezone: "UTC"})
	if errOverview != nil || overview.Totals.RequestCount != 1 {
		t.Fatalf("usage overview: count = %d, err = %v", overview.Totals.RequestCount, errOverview)
	}
	records, errRecords := repo.ListUsageObservabilityRecords(ctx, UsageObservabilityRecordQuery{RequestID: "req-pool"})
	if errRecords != nil || len(records.Records) != 1 {
		t.Fatalf("usage records: count = %d, err = %v", len(records.Records), errRecords)
	}
	options, errOptions := repo.UsageObservabilityFilterOptions(ctx, UsageObservabilityRecordQuery{})
	if errOptions != nil || len(options.Models) != 1 || options.Models[0] != "test-model" {
		t.Fatalf("usage filters: models = %v, err = %v", options.Models, errOptions)
	}
	ranking, errRanking := repo.ListUsageObservabilityAggregates(ctx, UsageObservabilityAggregateQuery{GroupBy: "model", Metric: "request_count"})
	if errRanking != nil || len(ranking.Items) != 1 {
		t.Fatalf("model ranking: count = %d, err = %v", len(ranking.Items), errRanking)
	}
	billing, errBilling := repo.BillingOverview(ctx, BillingOverviewQuery{Timezone: "UTC"})
	if errBilling != nil || billing.RequestCount != 1 {
		t.Fatalf("billing overview: count = %d, err = %v", billing.RequestCount, errBilling)
	}
	charges, errCharges := repo.ListBillingCharges(ctx, BillingChargeQuery{})
	if errCharges != nil || len(charges.Records) != 1 {
		t.Fatalf("billing charges: count = %d, err = %v", len(charges.Records), errCharges)
	}
	logs, errLogs := repo.ListAppLogs(ctx, AppLogQuery{Limit: 10})
	if errLogs != nil || len(logs.Records) != 1 {
		t.Fatalf("app logs: count = %d, err = %v", len(logs.Records), errLogs)
	}
}
