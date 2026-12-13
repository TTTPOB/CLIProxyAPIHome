package cluster

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestOverviewGoBenchDecimalAmounts(t *testing.T) {
	ctx := context.Background()
	repo, closeRepo := newBillingTestRepository(t, ctx)
	defer closeRepo()
	db, errDB := repo.database()
	if errDB != nil {
		t.Fatal(errDB)
	}
	auths := []AuthRecord{
		{UUID: "secondary", Index: "secondary-index", ID: "shared-id", AuthJSON: JSONB(`{}`)},
		{UUID: "primary", Index: "primary-index", ID: "shared-id", AuthJSON: JSONB(`{}`)},
	}
	if errCreate := db.Create(&auths).Error; errCreate != nil {
		t.Fatal(errCreate)
	}

	start := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	for i, alias := range []string{"primary", "shared-id", "primary-index", "secondary", "zero-charge"} {
		at := start.Add(time.Duration(i) * time.Minute)
		usage := UsageRecord{Timestamp: at, CreatedAt: at, AuthIndex: alias, Provider: "provider", Model: "model", Endpoint: "/endpoint", PayloadJSON: JSONB(`{}`)}
		if errCreate := db.Create(&usage).Error; errCreate != nil {
			t.Fatal(errCreate)
		}
		if i == 3 {
			continue
		}
		charge := BillingChargeRecord{
			ID: fmt.Sprintf("decimal-charge-%d", i), PayloadHash: fmt.Sprintf("decimal-hash-%d", i),
			UsageID: usage.ID, Amount: []float64{0.1, 0.2, 0.00000001, 0, 0}[i],
			PriceSnapshot: JSONB(`{}`), CreatedAt: at,
		}
		if errCreate := db.Create(&charge).Error; errCreate != nil {
			t.Fatal(errCreate)
		}
	}

	got, errGot := repo.overviewGoBench(ctx, UsageObservabilityOverviewQuery{From: &start, To: &end, Interval: "hour"})
	if errGot != nil {
		t.Fatal(errGot)
	}
	assertAmount := func(label string, got *float64, want float64) {
		t.Helper()
		if got == nil {
			t.Errorf("%s: nil amount, want %.17g", label, want)
		} else if *got != want {
			t.Errorf("%s: amount %.17g, want %.17g", label, *got, want)
		}
	}
	// A shared ID resolves to the lexicographically first credential, so
	// the only usage of the secondary credential remains unbilled.
	const total = 0.30000001 // 0.10 + 0.20 + 0.00000001 in ledger units.
	if got.Totals.RequestCount != 5 || len(got.Trend) != 1 {
		t.Fatalf("got %d requests in %d buckets, want 5 in 1", got.Totals.RequestCount, len(got.Trend))
	}
	assertAmount("totals", got.Totals.TotalAmount, total)
	assertAmount("trend", got.Trend[0].TotalAmount, total)
	for _, ranking := range []struct {
		name  string
		items []UsageObservabilityAggregateItem
	}{
		{"models", got.Top.Models}, {"providers", got.Top.Providers}, {"endpoints", got.Top.Endpoints},
		{"users", got.Top.Users}, {"client keys", got.Top.ClientKeys}, {"model efficiency", got.ModelEfficiency},
	} {
		if len(ranking.items) != 1 || ranking.items[0].RequestCount != 5 {
			t.Errorf("%s: want one group of 5 requests, got %+v", ranking.name, ranking.items)
			continue
		}
		assertAmount(ranking.name, ranking.items[0].TotalAmount, total)
	}
	byID := make(map[string]UsageObservabilityAggregateItem)
	for _, credential := range got.Top.Credentials {
		byID[credential.ID] = credential
	}
	for id, wantCount := range map[string]int64{"primary": 3, "secondary": 1, "zero-charge": 1} {
		if byID[id].RequestCount != wantCount {
			t.Errorf("%s: got %d requests, want %d", id, byID[id].RequestCount, wantCount)
		}
	}
	assertAmount("primary", byID["primary"].TotalAmount, total)
	assertAmount("zero-charge", byID["zero-charge"].TotalAmount, 0)
	if byID["secondary"].TotalAmount != nil {
		t.Error("unbilled credential must have a nil amount")
	}
}
