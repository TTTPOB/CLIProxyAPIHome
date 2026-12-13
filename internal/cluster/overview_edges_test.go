package cluster

import (
	"fmt"
	"math"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestUsageObservabilityOverviewTokenOverflow(t *testing.T) {
	t.Parallel()

	repo, db := newOverviewTestRepository(t)
	insertOverviewEdgeUsage(t, db, []UsageRecord{{InputTokens: math.MaxInt64}})
	query := UsageObservabilityOverviewQuery{}
	overview, errOverview := repo.UsageObservabilityOverview(t.Context(), query)
	if errOverview != nil {
		t.Fatal(errOverview)
	}
	if overview.Totals.InputTokens != math.MaxInt64 {
		t.Fatalf("input tokens = %d, want %d", overview.Totals.InputTokens, int64(math.MaxInt64))
	}

	insertOverviewEdgeUsage(t, db, []UsageRecord{{InputTokens: 1}})
	if got, errOverflow := repo.UsageObservabilityOverview(t.Context(), query); errOverflow == nil {
		t.Fatalf("expected overflow error, got %d input tokens", got.Totals.InputTokens)
	}
}

func TestUsageObservabilityOverviewGroupOverflow(t *testing.T) {
	repo, db := newOverviewTestRepository(t)
	insertOverviewEdgeUsage(t, db, []UsageRecord{
		{Model: "b", InputTokens: -1}, {Model: "a", InputTokens: math.MaxInt64}, {Model: "a", InputTokens: 1},
	})
	if _, err := repo.UsageObservabilityOverview(t.Context(), UsageObservabilityOverviewQuery{}); err == nil {
		t.Fatal("model total overflowed even though the overall sum fits")
	}
}

func TestUsageObservabilityOverviewCredentialRankingTie(t *testing.T) {
	t.Parallel()

	repo, db := newOverviewTestRepository(t)
	var auths []AuthRecord
	var rows []UsageRecord
	for i := range 12 {
		id := fmt.Sprintf("credential-%02d", i)
		label := fmt.Sprintf("Label %02d", 11-i)
		auths = append(auths, AuthRecord{UUID: id, Label: label, AuthJSON: JSONB(`{}`)})
		rows = append(rows, UsageRecord{AuthIndex: id})
	}
	if errCreate := db.Create(&auths).Error; errCreate != nil {
		t.Fatal(errCreate)
	}
	insertOverviewEdgeUsage(t, db, rows)

	overview, errOverview := repo.UsageObservabilityOverview(t.Context(), UsageObservabilityOverviewQuery{})
	if errOverview != nil {
		t.Fatal(errOverview)
	}
	credentials := overview.Top.Credentials
	if len(credentials) != 10 {
		t.Fatalf("got %d credentials, want 10", len(credentials))
	}
	for i, item := range credentials {
		want := fmt.Sprintf("credential-%02d", 11-i)
		if item.ID != want {
			t.Errorf("credential at rank %d = %q, want %q (ties in count and time sort by label)", i+1, item.ID, want)
		}
	}
}

func TestUsageObservabilityOverviewCredentialAliasesAndErrors(t *testing.T) {
	t.Parallel()

	repo, db := newOverviewTestRepository(t)
	auths := []AuthRecord{
		{UUID: "main", ID: "shared", Index: "main-index", Label: "Main", Provider: "codex", AuthJSON: JSONB(`{}`)},
		{UUID: "other", ID: "shared", Index: "other-index", Label: "Other", Provider: "gemini", AuthJSON: JSONB(`{}`), Disabled: true},
		{UUID: "shadow", ID: "main-index", Index: "main", AuthJSON: JSONB(`{}`)},
		{UUID: "shadow-index", Index: "main-index", AuthJSON: JSONB(`{}`)},
		{UUID: "deleted", ID: "shared", AuthJSON: JSONB(`{}`), DeletedAt: gorm.DeletedAt{Time: time.Unix(1, 0).UTC(), Valid: true}},
	}
	if errCreate := db.Create(&auths).Error; errCreate != nil {
		t.Fatal(errCreate)
	}
	rows := []UsageRecord{
		{AuthIndex: "main", AuthType: "oauth", UpstreamStatusCode: 429},
		{AuthIndex: "main-index", AuthType: "API-KEY", Failed: true, FailStatusCode: 429, UpstreamStatusCode: 502},
		{AuthIndex: "shared", AuthType: "apiKey", Failed: true, UpstreamStatusCode: 503},
		{AuthIndex: "unknown", AuthType: "custom", Failed: true, FailStatusCode: 429},
		{AuthIndex: "other-index", AuthType: "provider-api-key"},
		{},
	}
	insertOverviewEdgeUsage(t, db, rows)
	if errUpdate := db.Exec(`UPDATE usage SET auth_index = NULL, auth_type = NULL WHERE id = ?`, rows[5].ID).Error; errUpdate != nil {
		t.Fatal(errUpdate)
	}

	overview, errOverview := repo.UsageObservabilityOverview(t.Context(), UsageObservabilityOverviewQuery{})
	if errOverview != nil {
		t.Fatal(errOverview)
	}
	if got := overview.Totals.ActiveCredentialCount; got != 3 {
		t.Errorf("active credential count = %d, want 3 (including the literal unknown identifier)", got)
	}
	// UUID beats index, index beats ID, and ties prefer the smallest UUID among non-deleted records.
	credentials := overview.Top.Credentials
	if len(credentials) != 3 || credentials[0].ID != "main" || credentials[0].RequestCount != 3 || credentials[1].ID != "unknown" || credentials[1].RequestCount != 2 || credentials[2].ID != "other" || credentials[2].RequestCount != 1 {
		t.Fatalf("credential groups = %v, want main:3, unknown:2, other:1", credentials)
	}
	if main := credentials[0].Metadata; main["source"] != "db" || main["auth_index"] != "main-index" || main["provider"] != "codex" || main["credential_type"] != "oauth" {
		t.Errorf("main credential metadata = %v", main)
	}
	if unknown := credentials[1].Metadata; unknown["source"] != "usage" || unknown["auth_index"] != "unknown" {
		t.Errorf("literal unknown mixed with absent credential: metadata = %v", unknown)
	}
	if other := credentials[2].Metadata; other["status"] != "disabled" || other["credential_type"] != "provider_api_key" {
		t.Errorf("disabled credential metadata = %v", other)
	}
	errors := overview.Top.Errors
	if len(errors) != 2 || errors[0].ID != "429" || errors[0].RequestCount != 2 || errors[1].ID != "0" || errors[1].RequestCount != 1 {
		t.Errorf("error groups = %v, want 429:2 and 0:1 (no successful or upstream status)", errors)
	}
	for _, filter := range []struct {
		name string
		want int64
	}{{"api-key", 3}, {"unknown", 2}} {
		filtered, errFiltered := repo.UsageObservabilityOverview(t.Context(), UsageObservabilityOverviewQuery{CredentialType: filter.name})
		if errFiltered != nil {
			t.Fatal(errFiltered)
		}
		if got := filtered.Totals.RequestCount; got != filter.want {
			t.Errorf("%s filter: got %d requests, want %d", filter.name, got, filter.want)
		}
	}
}

func newOverviewTestRepository(t *testing.T) (*Repository, *gorm.DB) {
	t.Helper()
	repo, closeRepo := newBillingTestRepository(t, t.Context())
	t.Cleanup(closeRepo)
	db, errDB := repo.database()
	if errDB != nil {
		t.Fatal(errDB)
	}
	return repo, db
}

func insertOverviewEdgeUsage(t *testing.T, db *gorm.DB, rows []UsageRecord) {
	t.Helper()
	at := time.Date(2025, 1, 10, 12, 0, 0, 0, time.UTC)
	for i := range rows {
		rows[i].Timestamp, rows[i].CreatedAt = at, at
		rows[i].PayloadJSON = JSONB(`{}`)
	}
	if errCreate := db.Create(&rows).Error; errCreate != nil {
		t.Fatal(errCreate)
	}
}
