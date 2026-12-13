package cluster

import (
	"fmt"
	"math"
	"testing"
	"time"
)

func TestUsageObservabilityOverviewLedgerAmounts(t *testing.T) {
	t.Parallel()

	repo, db := newOverviewTestRepository(t)
	from := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	for i, input := range []struct {
		model   string
		charged bool
		amount  float64
	}{
		{"charged", true, 0.10},
		{"charged", true, 0.20},
		{"charged", true, 0.00000001},
		{"explicit-zero", true, 0},
		{"unbilled", false, 0},
	} {
		at := from.Add(time.Duration(i) * time.Minute)
		usage := UsageRecord{Timestamp: at, CreatedAt: at, Model: input.model, PayloadJSON: JSONB(`{}`)}
		if errCreate := db.Create(&usage).Error; errCreate != nil {
			t.Fatal(errCreate)
		}
		if input.charged {
			charge := BillingChargeRecord{
				ID: fmt.Sprintf("decimal-charge-%d", i), PayloadHash: fmt.Sprintf("decimal-hash-%d", i),
				UsageID: usage.ID, Amount: input.amount, PriceSnapshot: JSONB(`{}`), CreatedAt: at,
			}
			if errCreate := db.Create(&charge).Error; errCreate != nil {
				t.Fatal(errCreate)
			}
		}
	}

	overview, errOverview := repo.UsageObservabilityOverview(t.Context(), UsageObservabilityOverviewQuery{From: &from, To: &to, Interval: "hour"})
	if errOverview != nil {
		t.Fatal(errOverview)
	}
	if overview.Totals.RequestCount != 5 || len(overview.Trend) != 1 {
		t.Fatalf("got %d requests in %d buckets, want 5 requests in 1 bucket", overview.Totals.RequestCount, len(overview.Trend))
	}
	models := make(map[string]*float64)
	for _, item := range overview.Top.Models {
		models[item.ID] = item.TotalAmount
	}
	// The separate aggregates endpoint sums REAL values in SQL. Allow less
	// than half a ledger unit here, but keep the hand-calculated checks exact.
	aggregates, errGroups := repo.ListUsageObservabilityAggregates(t.Context(), UsageObservabilityAggregateQuery{
		From: &from, To: &to, GroupBy: "model", Limit: 10,
	})
	if errGroups != nil {
		t.Fatal(errGroups)
	}
	if len(aggregates.Items) != len(models) {
		t.Fatalf("got %d aggregate items, want %d", len(aggregates.Items), len(models))
	}
	for _, item := range aggregates.Items {
		got, ok := models[item.ID]
		if !ok || (got == nil) != (item.TotalAmount == nil) {
			t.Fatalf("amount presence differs for %q", item.ID)
		}
		if got != nil && math.Abs(*got-*item.TotalAmount) >= 0.5/billingAmountScale {
			t.Errorf("%s: overview %.17g, aggregate %.17g", item.ID, *got, *item.TotalAmount)
		}
	}
	unbilled, found := models["unbilled"]
	if len(models) != 3 || !found {
		t.Fatalf("model groups = %v, want charged, explicit-zero and unbilled", overview.Top.Models)
	}
	if unbilled != nil {
		t.Errorf("unbilled amount = %g, want nil", *unbilled)
	}

	const total = 0.30000001 // 10,000,000 + 20,000,000 + 1 ledger units.
	for _, check := range []struct {
		name string
		got  *float64
		want float64
	}{
		{"totals", overview.Totals.TotalAmount, total},
		{"trend", overview.Trend[0].TotalAmount, total},
		{"charged model", models["charged"], total},
		{"zero-charge model", models["explicit-zero"], 0},
	} {
		if check.got == nil {
			t.Errorf("%s amount = nil, want %.8f", check.name, check.want)
		} else if *check.got != check.want {
			t.Errorf("%s amount = %.17g, want %.8f", check.name, *check.got, check.want)
		}
	}
}
