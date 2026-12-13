package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"
)

var overviewFixtureStart = time.Date(2024, 3, 9, 0, 0, 0, 0, time.UTC)

const overviewFixtureHours = 72

func overviewFixtureQuery() UsageObservabilityOverviewQuery {
	from, to := overviewFixtureStart, overviewFixtureStart.Add(overviewFixtureHours*time.Hour)
	return UsageObservabilityOverviewQuery{From: &from, To: &to, Timezone: "UTC", Interval: "hour"}
}

func overviewFixtureOpen(t *testing.T, path string) (*gorm.DB, func()) {
	t.Helper()
	db, errOpen := OpenSQLite(context.Background(), path, 0)
	if errOpen != nil {
		t.Fatal(errOpen)
	}
	pool, errPool := db.DB()
	if errPool != nil {
		t.Fatal(errPool)
	}
	return db, func() {
		if errClose := pool.Close(); errClose != nil {
			t.Errorf("close fixture: %v", errClose)
		}
	}
}

func overviewFixtureSeed(t *testing.T, db *gorm.DB, n, batchSize int) {
	t.Helper()
	if errMigrate := AutoMigrate(db); errMigrate != nil {
		t.Fatal(errMigrate)
	}
	at := overviewFixtureStart
	providers := []string{"openai", "Anthropic", "gemini", "vertex", "custom"}
	endpoints := []string{"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/embeddings"}
	authTypes := []string{"oauth", "OAUTH", "api-key", "provider_api_key", "file-auth", "vertex", "", "custom"}
	users := make([]UserRecord, 24)
	keys := make([]APIKeyRecord, 48)
	auths := make([]AuthRecord, 32)
	for i := range users {
		users[i] = UserRecord{ID: uint(i + 1), Username: fmt.Sprintf("fixture-user-%02d", i), CreatedAt: at, UpdatedAt: at}
	}
	for i := range keys {
		label := fmt.Sprintf("fixture-client-%02d", i)
		keys[i] = APIKeyRecord{ID: uint(i + 1), APIKey: fmt.Sprintf("fixture-key-%02d", i), DisplayName: &label, CreatedAt: at, UpdatedAt: at}
		if i%7 != 0 {
			keys[i].UserID = &users[i%len(users)].ID
		}
	}
	for i := range auths {
		auths[i] = AuthRecord{
			UUID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i), ID: fmt.Sprintf("fixture-auth-id-%02d", i), Index: fmt.Sprintf("fixture-auth-index-%02d", i),
			Label: fmt.Sprintf("fixture-credential-%02d", i), Provider: providers[i%len(providers)], AuthJSON: JSONB(`{}`), Status: "active", CreatedAt: at, UpdatedAt: at,
		}
		if i%13 == 0 {
			auths[i].DeletedAt = gorm.DeletedAt{Time: at, Valid: true}
		}
	}
	for _, records := range []any{&users, &keys, &auths} {
		if errCreate := db.CreateInBatches(records, 40).Error; errCreate != nil {
			t.Fatal(errCreate)
		}
	}

	rng := rand.New(rand.NewSource(20240309))
	usage := make([]UsageRecord, 0, batchSize)
	charges := make([]BillingChargeRecord, 0, batchSize)
	for i := 0; i < n; i++ {
		// Keep deliberate gaps and mix hot models/clients with a steady long tail.
		hour := rng.Intn(overviewFixtureHours)
		if hour%12 >= 9 {
			hour -= 3
		}
		timestamp := at.Add(time.Duration(hour)*time.Hour + time.Duration(rng.Intn(3600))*time.Second)
		provider, model, key := rng.Intn(len(providers)), rng.Intn(27), rng.Intn(len(keys))
		if i%5 < 3 {
			provider, model, key = i%2, i%4, i%9
		}
		auth := auths[rng.Intn(len(auths))]
		record := UsageRecord{
			ID: uint(i + 1), Timestamp: timestamp, CreatedAt: timestamp,
			Provider: providers[provider], Model: fmt.Sprintf("fixture-model-%02d", model), Endpoint: endpoints[rng.Intn(len(endpoints))],
			AuthType: authTypes[rng.Intn(len(authTypes))], HomeIP: fmt.Sprintf("192.0.2.%d", 1+rng.Intn(5)), APIKey: keys[key].APIKey,
			AuthIndex: []string{auth.UUID, auth.Index, auth.ID, "fixture-unresolved", ""}[i%5],
			RequestID: fmt.Sprintf("fixture-request-%09d", i), EventType: "usage", PayloadJSON: JSONB(`{"fixture":true}`),
			LatencyMS: int64(40 + rng.Intn(8000)), TTFTMS: int64(10 + rng.Intn(250)),
			InputTokens: int64(10 + rng.Intn(8192)), OutputTokens: int64(rng.Intn(2048)), ReasoningTokens: int64(rng.Intn(64)), CachedTokens: int64(rng.Intn(1024)), CacheCreationTokens: int64(rng.Intn(16)),
		}
		record.TotalTokens = record.InputTokens + record.OutputTokens
		if i%3 != 0 {
			record.CacheReadTokens, record.CacheReadTokensPresent = record.CachedTokens, true
		}
		if i%3 == 1 {
			record.TokenAccountingVersion, record.TokenAccountingQuality = UsageTokenAccountingSchemaVersion, UsageTokenAccountingQualityComplete
			record.AccountingTotalTokens, record.AccountingInputTokens, record.AccountingOutputTokens = record.TotalTokens, record.InputTokens, record.OutputTokens
			record.AccountingCacheReadTokens = min(record.CacheReadTokens, record.InputTokens-record.CacheCreationTokens)
			record.AccountingCacheWriteTokens = min(record.CacheCreationTokens, record.InputTokens)
			record.AccountingCacheReadTokens = max(0, record.AccountingCacheReadTokens)
			record.UncachedInputTokens = record.InputTokens - record.AccountingCacheReadTokens - record.AccountingCacheWriteTokens
			record.AccountingReasoningTokens = min(record.ReasoningTokens, record.OutputTokens)
			record.NonReasoningOutputTokens = record.OutputTokens - record.AccountingReasoningTokens
		}
		if i%9 == 0 {
			record.Failed = true
			record.FailStatusCode = []int{0, 401, 429, 500, 503}[i%5]
			record.UpstreamStatusCode = record.FailStatusCode
			record.FailBody = "fixture upstream failure"
		}
		if i%11 == 0 {
			record.LatencyMS, record.TTFTMS, record.APIKey = 0, 0, "fixture-missing-key"
		}
		usage = append(usage, record)
		if !record.Failed && i%5 != 0 {
			// Binary fractions keep exact comparisons independent of SQL scan order.
			amount := float64(i%37+1) / 1024
			if i%23 == 0 {
				amount = 0
			}
			charge := BillingChargeRecord{
				ID: fmt.Sprintf("fixture-charge-%09d", i), UsageID: record.ID, PayloadHash: record.RequestID, RequestID: record.RequestID,
				Provider: record.Provider, Model: record.Model, Endpoint: record.Endpoint, AuthIndex: record.AuthIndex,
				Amount: amount, BaseAmount: amount, BillingMultiplier: 1, PriceSnapshot: JSONB(`{}`), CreatedAt: timestamp,
			}
			if i%4 != 0 && record.APIKey == keys[key].APIKey {
				charge.UserID, charge.APIKeyID, charge.APIKeyLabel = keys[key].UserID, &keys[key].ID, *keys[key].DisplayName
			}
			if i%7 != 0 {
				breakdown := BillingCostBreakdown{Total: amount, BaseTotal: amount, BillingMultiplier: 1, Request: amount / 4,
					Items: map[string]BillingCostItem{"input": {Tokens: record.InputTokens, Cost: amount * 3 / 4}}}
				encoded, errJSON := json.Marshal(breakdown)
				if errJSON != nil {
					t.Fatal(errJSON)
				}
				charge.CostBreakdown = JSONB(encoded)
			}
			charges = append(charges, charge)
		}
		if len(usage) == batchSize || i == n-1 {
			errBatch := db.Transaction(func(tx *gorm.DB) error {
				if errCreate := tx.CreateInBatches(&usage, 100).Error; errCreate != nil {
					return errCreate
				}
				if len(charges) > 0 {
					return tx.CreateInBatches(&charges, 100).Error
				}
				return nil
			})
			if errBatch != nil {
				t.Fatal(errBatch)
			}
			usage, charges = usage[:0], charges[:0]
		}
	}
	if errNulls := db.Exec(`UPDATE usage SET provider = NULL, model = NULL, endpoint = NULL, auth_type = NULL, api_key = NULL, auth_index = NULL WHERE id % 37 = 0`).Error; errNulls != nil {
		t.Fatal(errNulls)
	}
}

func TestOverviewBenchEquivalence(t *testing.T) {
	db, closeDB := overviewFixtureOpen(t, filepath.Join(t.TempDir(), "overview.sqlite"))
	defer closeDB()
	overviewFixtureSeed(t, db, 240, 100)
	boundary := overviewFixtureStart.Add(-2 * time.Hour)
	end := boundary.Add(time.Hour)
	for i, at := range []time.Time{boundary.Add(-time.Second), boundary, end.Add(-time.Second), end} {
		record := UsageRecord{Timestamp: at, CreatedAt: at, Provider: "boundary", RequestID: fmt.Sprintf("edge-%d", i), PayloadJSON: JSONB(`{}`), LatencyMS: int64(100 * (i + 1))}
		if errCreate := db.Create(&record).Error; errCreate != nil {
			t.Fatal(errCreate)
		}
	}
	repo := NewRepository(db)
	base := overviewFixtureQuery()
	cases := []struct {
		name string
		set  func(*UsageObservabilityOverviewQuery)
		want int64
	}{
		{"all", func(*UsageObservabilityOverviewQuery) {}, 240},
		{"half-open", func(q *UsageObservabilityOverviewQuery) { q.From, q.To = &boundary, &end }, 2},
		{"provider", func(q *UsageObservabilityOverviewQuery) { q.Provider = "  ANTHROPIC " }, -1},
		{"model-like", func(q *UsageObservabilityOverviewQuery) { q.Model = "MODEL-0_" }, -1},
		{"endpoint-like", func(q *UsageObservabilityOverviewQuery) { q.Endpoint = "respon%" }, -1},
		{"home-IP", func(q *UsageObservabilityOverviewQuery) { q.HomeIP = " 192.0.2.2 " }, -1},
		{"credential-alias", func(q *UsageObservabilityOverviewQuery) { q.CredentialType = "api-key" }, -1},
		{"credential-unknown", func(q *UsageObservabilityOverviewQuery) { q.CredentialType = "unknown" }, -1},
		{"combined", func(q *UsageObservabilityOverviewQuery) {
			q.Provider, q.Model, q.CredentialType = "openai", "model-0", "oauth"
		}, -1},
		{"empty", func(q *UsageObservabilityOverviewQuery) { q.Provider = "no-such-provider" }, 0},
		{"open-range", func(q *UsageObservabilityOverviewQuery) { q.From, q.To, q.Interval = nil, nil, "" }, 244},
		{"day-DST", func(q *UsageObservabilityOverviewQuery) { q.Timezone, q.Interval = "America/New_York", "day" }, 240},
		{"hour-DST", func(q *UsageObservabilityOverviewQuery) { q.Timezone = "America/New_York" }, 240},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			query := base
			tc.set(&query)
			want, errA := repo.UsageObservabilityOverview(context.Background(), query)
			if errA != nil {
				t.Fatal(errA)
			}
			count := want.Totals.RequestCount
			if (tc.want >= 0 && count != tc.want) || (tc.want < 0 && (count == 0 || count >= 240)) {
				t.Fatalf("baseline fixture returned %d rows for %s (want %d, -1 means a nonempty subset)", count, tc.name, tc.want)
			}
			got, errCandidate := repo.overviewGoBench(t.Context(), query)
			if errCandidate != nil {
				t.Fatal(errCandidate)
			}
			assertOverviewJSONEqual(t, tc.name, got, want)
		})
	}
}
