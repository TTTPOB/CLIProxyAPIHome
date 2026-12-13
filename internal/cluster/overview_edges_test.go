package cluster

import (
	"context"
	"fmt"

	"testing"
	"time"

	"gorm.io/gorm"
)

func TestOverviewGoBenchLegacyNullTokenIdentity(t *testing.T) {
	ctx := context.Background()
	repo, db := newOverviewEdgesRepository(t, ctx)
	rows := []UsageRecord{
		{Provider: "anthropic", Model: "anthropic", InputTokens: 11, OutputTokens: 5, ReasoningTokens: 2, CacheReadTokens: 3, CacheCreationTokens: 7},
		{ExecutorType: "gemini", Model: "gemini", InputTokens: 11, OutputTokens: 5, ReasoningTokens: 2},
	}
	insertOverviewEdgeUsage(t, db, rows)
	if errUpdate := db.Exec(`UPDATE usage SET executor_type = NULL WHERE id = ?`, rows[0].ID).Error; errUpdate != nil {
		t.Fatal(errUpdate)
	}
	if errUpdate := db.Exec(`UPDATE usage SET provider = NULL WHERE id = ?`, rows[1].ID).Error; errUpdate != nil {
		t.Fatal(errUpdate)
	}
	for _, impl := range overviewEdgeImplementations(repo) {
		for _, test := range []struct {
			model string
			want  int64
		}{
			{"anthropic", 28}, // 11 input + 5 output + 2 reasoning + 3 read + 7 write.
			{"gemini", 18},    // 11 input + 5 output + 2 separate reasoning.
		} {
			t.Run(impl.name+"/"+test.model, func(t *testing.T) {
				overview, errOverview := impl.run(ctx, UsageObservabilityOverviewQuery{Model: test.model})
				if errOverview != nil {
					t.Fatal(errOverview)
				}
				if got := overview.Totals.TokenBreakdown.TotalTokens; got != test.want {
					t.Errorf("overview accounting total = %d, want %d", got, test.want)
				}
				if models := overview.Top.Models; len(models) != 1 || models[0].TokenBreakdown.TotalTokens != test.want {
					t.Errorf("model accounting total should be %d, got %v", test.want, models)
				}
				if trend := overview.Trend; len(trend) != 1 || trend[0].TokenBreakdown.TotalTokens != test.want {
					t.Errorf("trend accounting total should be %d, got %v", test.want, trend)
				}
			})
		}
	}
}

func TestOverviewGoBenchCredentialRankingTie(t *testing.T) {
	ctx := context.Background()
	repo, db := newOverviewEdgesRepository(t, ctx)
	var auths []AuthRecord
	var rows []UsageRecord
	for i := 11; i >= 0; i-- {
		id := fmt.Sprintf("credential-%02d", i)
		label := fmt.Sprintf("Label %02d", 11-i)
		auths = append(auths, AuthRecord{UUID: id, Label: label, AuthJSON: JSONB(`{}`)})
		rows = append(rows, UsageRecord{AuthIndex: id})
	}
	if errCreate := db.Create(&auths).Error; errCreate != nil {
		t.Fatal(errCreate)
	}
	insertOverviewEdgeUsage(t, db, rows)
	for _, impl := range overviewEdgeImplementations(repo) {
		t.Run(impl.name, func(t *testing.T) {
			overview, errOverview := impl.run(ctx, UsageObservabilityOverviewQuery{})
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
		})
	}
}

func TestOverviewGoBenchCredentialAliasesAndErrors(t *testing.T) {
	ctx := context.Background()
	repo, db := newOverviewEdgesRepository(t, ctx)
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
		{AuthIndex: "main", AuthType: "oauth", Model: "unknown", UpstreamStatusCode: 429},
		{AuthIndex: "main-index", AuthType: "API-KEY", Failed: true, FailStatusCode: 429, UpstreamStatusCode: 502},
		{AuthIndex: "shared", AuthType: "apiKey", Failed: true, UpstreamStatusCode: 503},
		{AuthIndex: "unknown", AuthType: "custom", Model: "unknown", Failed: true, FailStatusCode: 429},
		{AuthIndex: "other-index", AuthType: "provider-api-key"},
		{},
	}
	insertOverviewEdgeUsage(t, db, rows)
	if errUpdate := db.Exec(`UPDATE usage SET provider = NULL, model = NULL, endpoint = NULL, auth_index = NULL, auth_type = NULL, api_key = NULL WHERE id = ?`, rows[5].ID).Error; errUpdate != nil {
		t.Fatal(errUpdate)
	}
	for _, impl := range overviewEdgeImplementations(repo) {
		t.Run(impl.name, func(t *testing.T) {
			overview, errOverview := impl.run(ctx, UsageObservabilityOverviewQuery{})
			if errOverview != nil {
				t.Fatal(errOverview)
			}
			totals := overview.Totals
			if totals.RequestCount != 6 || totals.FailedCount != 3 || totals.ActiveCredentialCount != 3 || totals.ActiveModelCount != 1 || totals.ActiveUserCount != 0 || totals.ActiveClientKeyCount != 0 {
				t.Errorf("want 6 requests, 3 failures, 3 credentials, 1 model, no users or keys; got %d requests, %d failures, %d credentials, %d models, %d users, %d keys", totals.RequestCount, totals.FailedCount, totals.ActiveCredentialCount, totals.ActiveModelCount, totals.ActiveUserCount, totals.ActiveClientKeyCount)
			}
			// UUID beats index, index beats ID, and ties prefer the smallest active UUID.
			credentials := overview.Top.Credentials
			if len(credentials) != 3 || credentials[0].ID != "main" || credentials[0].RequestCount != 3 || credentials[1].ID != "unknown" || credentials[1].RequestCount != 2 || credentials[2].ID != "other" || credentials[2].RequestCount != 1 {
				t.Fatalf("credential groups = %v, want main:3, unknown:2, other:1", credentials)
			}
			if main := credentials[0].Metadata; main["source"] != "db" || main["auth_index"] != "main-index" || main["provider"] != "codex" || main["credential_type"] != "oauth" {
				t.Errorf("main metadata = %v", main)
			}
			if unknown := credentials[1].Metadata; unknown["source"] != "usage" || unknown["auth_index"] != "unknown" {
				t.Errorf("literal unknown mixed with absent credential: metadata = %v", unknown)
			}
			if other := credentials[2].Metadata; other["status"] != "disabled" || other["credential_type"] != "provider_api_key" {
				t.Errorf("other metadata = %v", other)
			}
			errors := overview.Top.Errors
			if len(errors) != 2 || errors[0].ID != "429" || errors[0].RequestCount != 2 || errors[1].ID != "0" || errors[1].RequestCount != 1 {
				t.Errorf("error groups = %v, want 429:2 and 0:1 (no successful or upstream status)", errors)
			}
			for _, filter := range []struct {
				name string
				want int64
			}{{"api-key", 3}, {"unknown", 2}} {
				filtered, errFiltered := impl.run(ctx, UsageObservabilityOverviewQuery{CredentialType: filter.name})
				if errFiltered != nil {
					t.Fatal(errFiltered)
				}
				if got := filtered.Totals.RequestCount; got != filter.want {
					t.Errorf("%s filter: got %d requests, want %d", filter.name, got, filter.want)
				}
			}
		})
	}
}

func newOverviewEdgesRepository(t *testing.T, ctx context.Context) (*Repository, *gorm.DB) {
	t.Helper()
	repo, closeRepo := newBillingTestRepository(t, ctx)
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

type overviewEdgeImplementation struct {
	name string
	run  func(context.Context, UsageObservabilityOverviewQuery) (UsageObservabilityOverview, error)
}

func overviewEdgeImplementations(repo *Repository) []overviewEdgeImplementation {
	return []overviewEdgeImplementation{
		{"SQLite", repo.UsageObservabilityOverview},
		{"Go", repo.overviewGoBench},
	}
}
