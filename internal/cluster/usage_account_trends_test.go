package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestUsageAccountTrendsSQLite(t *testing.T) {
	repo, closeRepo := newBillingTestRepository(t, t.Context())
	defer closeRepo()
	assertUsageAccountTrends(t, repo)
}

func TestUsageAccountTrendsPostgres(t *testing.T) {
	assertUsageAccountTrends(t, newPostgresQuiescenceRepository(t))
}

func assertUsageAccountTrends(t *testing.T, repo *Repository) {
	t.Helper()
	db, errDB := repo.database()
	if errDB != nil {
		t.Fatal(errDB)
	}
	create := func(record any) {
		t.Helper()
		if errCreate := db.Create(record).Error; errCreate != nil {
			t.Fatal(errCreate)
		}
	}
	from := time.Date(2026, time.June, 9, 15, 30, 0, 0, time.UTC)
	to := time.Date(2026, time.June, 11, 16, 0, 0, 0, time.UTC)
	oldOwner := UserRecord{Username: "previous-owner"}
	newOwner := UserRecord{Username: "current-owner"}
	create(&oldOwner)
	create(&newOwner)
	lastKeyName, currentKeyName, pastedKey := "Archived key", "Workstation", "example-private-client-value"
	currentKey := APIKeyRecord{APIKey: "example-client-value", UserID: &newOwner.ID, DisplayName: &currentKeyName}
	oldKey := APIKeyRecord{APIKey: "example-archived-client-value", UserID: &oldOwner.ID, DisplayName: &lastKeyName}
	unsafeKey := APIKeyRecord{APIKey: pastedKey, UserID: &newOwner.ID, DisplayName: &pastedKey}
	create(&currentKey)
	create(&oldKey)
	create(&unsafeKey)
	const codexOne = "0d74f52c-8192-4e62-8822-e4e728ba1f20"
	const codexTwo = "d8d8eccf-e6e4-4ab9-b392-1f557f9c02d2"
	const codexThree = "f10fe948-ac71-42b6-b943-e72952241961"
	const deletedCodex = "fc6cba3a-9225-4af4-ba55-51a46492ac21"
	const privateMail = "example-user@example.test"
	create(&AuthRecord{UUID: codexOne, ID: "legacy-id", Index: "legacy-index", Provider: "codex", Label: "gpt-pro-1011", AuthJSON: JSONB(`{"attributes":{"plan_type":"pro"}}`)})
	create(&AuthRecord{UUID: codexTwo, ID: "alternate-id", Index: "alternate-index", Provider: "codex", Label: "gpt-pro-lilab", AuthJSON: JSONB(`{}`)})
	create(&AuthRecord{UUID: codexThree, ID: "third-id", Index: "third-index", Provider: "codex", Label: privateMail, AuthJSON: JSONB(`{"attributes":{"plan_type":"plus"}}`)})
	create(&AuthRecord{UUID: privateMail, ID: privateMail, Index: privateMail, Provider: "codex", Label: privateMail, AuthJSON: JSONB(`{}`)})
	deletedAt := gorm.DeletedAt{Time: to, Valid: true}
	create(&AuthRecord{UUID: deletedCodex, ID: "deleted-id", Index: "deleted-index", Provider: "codex", Label: "archived Codex", AuthJSON: JSONB(`{}`), DeletedAt: deletedAt})
	create(&AuthRecord{UUID: "deleted-noncanonical", Provider: "codex", Label: "unconfirmed archived account", AuthJSON: JSONB(`{}`), DeletedAt: deletedAt})
	insertUsage := func(at time.Time, auth, apiKey, model string, tokens int64) *UsageRecord {
		t.Helper()
		row := UsageRecord{Timestamp: at, AuthIndex: auth, APIKey: apiKey, Model: model,
			TotalTokens: tokens, PayloadJSON: JSONB(`{}`)}
		switch apiKey {
		case currentKey.APIKey:
			if auth == codexOne {
				row.TokenAccountingVersion = UsageTokenAccountingSchemaVersion
				row.AccountingTotalTokens = tokens + 10
				row.UnclassifiedTokens = tokens + 10
			} else if auth == "legacy-id" {
				row.TotalTokens = 0
				row.InputTokens = tokens - 5
				row.OutputTokens = 5
			}
		}
		create(&row)
		return &row
	}
	first := insertUsage(from, codexOne, currentKey.APIKey, "gpt-test", 7)
	second := insertUsage(from.Add(time.Minute), "legacy-index", currentKey.APIKey, "gpt-test", 13)
	legacy := insertUsage(from.Add(2*time.Minute), "legacy-id", currentKey.APIKey, "gpt-test", 20)
	insertUsage(from.Add(30*time.Minute), "alternate-index", currentKey.APIKey, "gpt-test", 30)
	insertUsage(from.Add(31*time.Minute), codexThree, unsafeKey.APIKey, "gpt-test", 40)
	unpriced := insertUsage(from.Add(32*time.Minute), privateMail, "missing-key", "gpt-test", 50)
	pricingError := insertUsage(from.Add(33*time.Minute), "unregistered-auth-index", "missing-key", "gpt-test", 60)
	insertUsage(from.Add(34*time.Minute), "", "", "", 0)
	insertUsage(from.Add(35*time.Minute), deletedCodex, "", "gpt-test", 8)
	insertUsage(from.Add(36*time.Minute), "deleted-index", "", "gpt-test", 4)
	insertUsage(from.Add(37*time.Minute), "deleted-id", "", "gpt-test", 5)
	insertUsage(from.Add(38*time.Minute), "deleted-noncanonical", "", "gpt-test", 6)
	insertUsage(from.Add(-time.Second), codexOne, currentKey.APIKey, "too-early", 999)
	insertUsage(to, codexOne, currentKey.APIKey, "too-late", 999)
	create(&BillingChargeRecord{ID: "trend-first", PayloadHash: "trend-first", UsageID: first.ID,
		UserID: &oldOwner.ID, APIKeyID: &oldKey.ID, APIKeyLabel: "Name at charge", Amount: 1.25, PriceSnapshot: JSONB(`{}`)})
	create(&BillingChargeRecord{ID: "trend-second", PayloadHash: "trend-second", UsageID: second.ID,
		UserID: &newOwner.ID, APIKeyID: &currentKey.ID, APIKeyLabel: "Name at charge", Amount: 0,
		CostDiagnostic: BillingCostDiagnosticZeroPrice, PriceSnapshot: JSONB(`{}`)})
	create(&BillingChargeRecord{ID: "trend-legacy", PayloadHash: "trend-legacy", UsageID: legacy.ID,
		UserID: &newOwner.ID, APIKeyID: &currentKey.ID, MatchedPriceRule: "default:zero", PriceSnapshot: JSONB(`{}`)})
	create(&BillingChargeRecord{ID: "trend-unpriced", PayloadHash: "trend-unpriced", UsageID: unpriced.ID,
		CostDiagnostic: BillingCostDiagnosticUnpricedModel, PriceSnapshot: JSONB(`{}`)})
	create(&BillingChargeRecord{ID: "trend-price-error", PayloadHash: "trend-price-error", UsageID: pricingError.ID,
		CostDiagnostic: BillingCostDiagnosticPricingExprError, PriceSnapshot: JSONB(`{}`)})

	result, errTrends := repo.UsageObservabilityAccountTrends(t.Context(), UsageAccountTrendsQuery{
		From: from, To: to, Interval: "auto", Timezone: "Asia/Shanghai",
	})
	if errTrends != nil {
		t.Fatal(errTrends)
	}
	wantBuckets := []time.Time{from.Add(-23*time.Hour - 30*time.Minute), from.Add(30 * time.Minute), from.Add(24*time.Hour + 30*time.Minute)}
	if result.Interval != "day" || !slices.EqualFunc(result.Buckets, wantBuckets, time.Time.Equal) {
		t.Fatalf("interval=%q, buckets=%v, want day %v", result.Interval, result.Buckets, wantBuckets)
	}
	if len(result.Cells) != 7 {
		t.Fatalf("cells = %+v", result.Cells)
	}
	previous := result.Cells[0]
	if previous.Bucket != 0 || previous.CredentialID != codexOne || previous.CredentialLabel != "gpt-pro-1011" || previous.UserID != oldOwner.ID || previous.Username != oldOwner.Username ||
		previous.APIKeyID != oldKey.ID || previous.KeyLabel != lastKeyName || previous.Requests != 1 || previous.Tokens != 17 || previous.PricedRequests != 1 || previous.Amount == nil || *previous.Amount != 1.25 {
		t.Fatalf("historical billing attribution = %+v", previous)
	}
	current := result.Cells[1]
	if current.Bucket != 0 || current.CredentialID != codexOne || current.UserID != newOwner.ID || current.APIKeyID != currentKey.ID ||
		current.KeyLabel != currentKeyName || current.Requests != 2 || current.Tokens != 33 || current.PricedRequests != 1 || current.Amount == nil || *current.Amount != 0 {
		t.Fatalf("current and unpriced attribution = %+v", current)
	}
	completeUnknown := result.Cells[2]
	if completeUnknown.Bucket != 1 || completeUnknown.Model != "" || completeUnknown.Requests != 1 || completeUnknown.Tokens != 0 ||
		completeUnknown.CredentialID != "" || completeUnknown.CredentialLabel != "" || completeUnknown.UserID != 0 || completeUnknown.Username != "" ||
		completeUnknown.APIKeyID != 0 || completeUnknown.KeyLabel != "" || completeUnknown.PricedRequests != 0 || completeUnknown.Amount != nil {
		t.Fatalf("all dimensions unknown = %+v", completeUnknown)
	}
	unknownIdentity := result.Cells[3]
	if unknownIdentity.CredentialID != "" || unknownIdentity.Model != "gpt-test" || unknownIdentity.Requests != 5 || unknownIdentity.Tokens != 125 ||
		unknownIdentity.PricedRequests != 0 || unknownIdentity.Amount != nil {
		t.Fatalf("unknown credential aliases = %+v", unknownIdentity)
	}
	if other := result.Cells[4]; other.CredentialID != codexTwo || other.CredentialLabel != "gpt-pro-lilab" || other.PricedRequests != 0 || other.Amount != nil {
		t.Fatalf("second Codex = %+v", other)
	}
	if another := result.Cells[5]; another.CredentialID != codexThree || !strings.HasPrefix(another.CredentialLabel, "codex plus · ") || another.KeyLabel != fmt.Sprintf("api-key-%d", unsafeKey.ID) {
		t.Fatalf("redacted labels = %+v", another)
	}
	if archived := result.Cells[6]; archived.CredentialID != deletedCodex || archived.CredentialLabel != "archived Codex" || archived.Requests != 1 || archived.Tokens != 8 {
		t.Fatalf("archived canonical credential = %+v", archived)
	}
	overview, errOverview := repo.UsageObservabilityOverview(t.Context(), UsageObservabilityOverviewQuery{
		From: &from, To: &to, Interval: "auto", Timezone: "Asia/Shanghai",
	})
	if errOverview != nil {
		t.Fatal(errOverview)
	}
	var trendTokens int64
	for _, cell := range result.Cells {
		trendTokens += cell.Tokens
	}
	if want := overview.Totals.TokenBreakdown.TotalTokens; trendTokens != want || overview.Totals.TotalTokens == want {
		t.Fatalf("account trend tokens=%d, overview accounting tokens=%d, overview raw tokens=%d", trendTokens, want, overview.Totals.TotalTokens)
	}
	body, errJSON := json.Marshal(result)
	if errJSON != nil {
		t.Fatal(errJSON)
	}
	for _, value := range []string{privateMail, "example-client-value", "example-archived-client-value", pastedKey, "unregistered-auth-index", "legacy-index", "legacy-id", "deleted-index", "deleted-id", "deleted-noncanonical"} {
		if strings.Contains(string(body), value) {
			t.Fatalf("response contains disallowed identifier %q", value)
		}
	}
}

func TestUsageAccountTrendsRejectsTooManyCells(t *testing.T) {
	repo, closeRepo := newBillingTestRepository(t, t.Context())
	defer closeRepo()
	db, errDB := repo.database()
	if errDB != nil {
		t.Fatal(errDB)
	}
	from := time.Date(2026, time.June, 9, 12, 0, 0, 0, time.UTC)
	errSeed := db.Exec(`WITH RECURSIVE sequence(n) AS (
		SELECT 1 UNION ALL SELECT n + 1 FROM sequence WHERE n < ?
	) INSERT INTO "usage" ("timestamp", "created_at", "model", "payload") SELECT ?, ?, 'model-' || n, '{}' FROM sequence`,
		maxUsageAccountTrendCells+1, from, from).Error
	if errSeed != nil {
		t.Fatal(errSeed)
	}
	result, errTrends := repo.UsageObservabilityAccountTrends(t.Context(), UsageAccountTrendsQuery{
		From: from, To: from.Add(time.Hour), Interval: "hour", Timezone: "UTC",
	})
	if !errors.Is(errTrends, ErrUsageAccountTrendTooManyCells) || len(result.Cells) != 0 {
		t.Fatalf("cells=%d, err=%v, want a size error and no partial response", len(result.Cells), errTrends)
	}
}

func BenchmarkUsageAccountTrendsSQLite(b *testing.B) {
	db, errOpen := OpenSQLite(b.Context(), filepath.Join(b.TempDir(), "home.db"))
	if errOpen != nil {
		b.Fatal(errOpen)
	}
	sqlDB, errDB := db.DB()
	if errDB != nil {
		b.Fatal(errDB)
	}
	b.Cleanup(func() {
		if errClose := sqlDB.Close(); errClose != nil {
			b.Error(errClose)
		}
	})
	if errMigrate := AutoMigrate(db); errMigrate != nil {
		b.Fatal(errMigrate)
	}
	from := time.Date(2026, time.June, 1, 0, 0, 0, 0, time.UTC)
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO "user" (id, username, created_at, updated_at) VALUES (1, 'benchmark-user', ?, ?)`, []any{from, from}},
		{`INSERT INTO api_key (id, api_key, display_name, user_id, created_at, updated_at) VALUES (1, 'benchmark-client', 'benchmark workstation', 1, ?, ?)`, []any{from, from}},
		{`INSERT INTO auth (uuid, id, "index", provider, label, auth_json, created_at, updated_at)
			VALUES ('benchmark-codex', 'benchmark-codex', 'benchmark-index', 'codex', 'benchmark codex', '{"attributes":{"plan_type":"pro"}}', ?, ?)`, []any{from, from}},
		{`WITH RECURSIVE sequence(n) AS (SELECT 0 UNION ALL SELECT n + 1 FROM sequence WHERE n < 499999), entries AS (
			SELECT n, strftime('%Y-%m-%d %H:%M:%S+00:00', ? + n * 5, 'unixepoch') AS at FROM sequence
		) INSERT INTO "usage" ("timestamp", created_at, auth_index, api_key, model, total_tokens, payload)
		SELECT at, at, 'benchmark-index', 'benchmark-client', 'model-' || n % 40, 100, json_object('benchmark', hex(zeroblob(512))) FROM entries`, []any{from.Unix()}},
		{`INSERT INTO billing_charge (id, usage_id, payload_hash, user_id, api_key_id, api_key_label, amount,
			billing_multiplier, price_snapshot, created_at)
		SELECT 'charge-' || id, id, 'usage-' || id, 1, 1, 'benchmark workstation', 0.01, 1, '{}', created_at FROM "usage" WHERE id % 4 <> 0`, nil},
	} {
		if errExec := db.Exec(stmt.sql, stmt.args...).Error; errExec != nil {
			b.Fatal(errExec)
		}
	}
	repo := NewRepository(db)
	pool, errPool := repo.OpenObservabilityPool(b.Context())
	if errPool != nil {
		b.Fatal(errPool)
	}
	b.Cleanup(func() {
		if errClose := pool.Close(); errClose != nil {
			b.Error(errClose)
		}
	})
	to := from.Add(30 * 24 * time.Hour)
	for _, days := range []int{7, 30} {
		b.Run(fmt.Sprintf("%dd", days), func(b *testing.B) {
			query := UsageAccountTrendsQuery{From: to.Add(-time.Duration(days) * 24 * time.Hour), To: to, Interval: "auto", Timezone: "Asia/Shanghai"}
			for b.Loop() {
				ctx, cancel := context.WithTimeout(b.Context(), 10*time.Second)
				result, errTrends := repo.UsageObservabilityAccountTrends(ctx, query)
				cancel()
				if errTrends != nil {
					b.Fatal(errTrends)
				}
				if len(result.Cells) == 0 {
					b.Fatal("benchmark returned no cells")
				}
				if _, errJSON := json.Marshal(result); errJSON != nil {
					b.Fatal(errJSON)
				}
			}
		})
	}
}
