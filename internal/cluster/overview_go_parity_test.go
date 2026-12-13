package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestOverviewGoBenchParity(t *testing.T) {
	ctx := context.Background()
	repo, closeRepo := newBillingTestRepository(t, ctx)
	defer closeRepo()
	db, errDB := repo.database()
	if errDB != nil {
		t.Fatal(errDB)
	}
	now := time.Now().UTC().Truncate(time.Second)
	spring := time.Date(2026, time.March, 8, 7, 0, 0, 0, time.UTC)
	fall := time.Date(2026, time.November, 1, 6, 0, 0, 0, time.UTC)
	nextRetry := now.Add(time.Hour)
	auths := []AuthRecord{
		{UUID: "credential-a", ID: "stored-id", Index: "stored-index", Provider: "codex", Label: "Primary", AuthJSON: JSONB(`{}`), NextRetryAfter: &nextRetry},
		{UUID: "credential-b", ID: "stored-id", Index: "secondary", Provider: "openai", Label: "Secondary", AuthJSON: JSONB(`{}`), Disabled: true},
	}
	if errCreate := db.Create(&auths).Error; errCreate != nil {
		t.Fatal(errCreate)
	}
	username := "overview-parity"
	user, errUser := repo.CreateUser(ctx, UserUpdate{Username: &username})
	if errUser != nil {
		t.Fatal(errUser)
	}
	clientKey := "fixture-overview-go"
	if _, errKey := repo.CreateAPIKeyForUser(ctx, user.ID, APIKeyUserUpdate{APIKey: &clientKey}); errKey != nil {
		t.Fatal(errKey)
	}
	providers := []string{"zebra", "OpenAI", "", " codex ", "anthropic"}
	credentials := []string{"credential-a", "stored-index", "stored-id", "", "unknown", " raw "}
	var usage []UsageRecord
	for i := range 240 {
		stamp := []time.Time{spring, fall, now}[i%3].Add(time.Duration(i/3-40) * time.Minute)
		row := UsageRecord{
			Timestamp: stamp, CreatedAt: stamp, Provider: providers[i%len(providers)],
			Model: fmt.Sprintf("model-%02d", i%13), Endpoint: []string{"/v1/chat", "/v1/responses", ""}[(i/3)%3],
			AuthIndex: credentials[(i/3)%len(credentials)], AuthType: []string{"oauth", "API-KEY", "file_auth", ""}[(i/5)%4],
			HomeIP: []string{"192.0.2.1", "192.0.2.2"}[i%2],
			Failed: i%4 == 0, FailStatusCode: 400 + i%17, TTFTMS: int64(i % 13), LatencyMS: int64(i%21 - 2),
			PayloadJSON: JSONB(`{}`), InputTokens: 13, OutputTokens: 7, CachedTokens: 3, CacheCreationTokens: 2, TotalTokens: 20,
		}
		if i%2 == 0 {
			row.APIKey = clientKey
		}
		if i%9 == 0 {
			row.Model = "unknown"
		} else if i%8 == 0 {
			row.Model = ""
		} else if i%5 == 0 {
			row.Model = " model-01 "
		}
		if i%7 == 0 {
			row.LatencyMS = math.MaxUint32 + int64(i) + 1
		}
		if i%5 == 0 {
			row.TokenAccountingVersion = UsageTokenAccountingSchemaVersion
			row.TokenAccountingQuality = UsageTokenAccountingQualityComplete
			row.AccountingTotalTokens, row.AccountingInputTokens, row.AccountingOutputTokens = 28, 19, 9
			row.AccountingCacheReadTokens, row.UncachedInputTokens, row.NonReasoningOutputTokens = 4, 15, 9
		} else if i%7 == 0 {
			row.TokenAccountingQuality, row.UnclassifiedTokens = "unclassified", 3
		} else if i%3 == 0 {
			row.TokenAccountingQuality = "inconsistent"
		}
		usage = append(usage, row)
	}
	if errCreate := db.CreateInBatches(&usage, 20).Error; errCreate != nil {
		t.Fatal(errCreate)
	}
	for i, row := range usage {
		if i%11 != 0 {
			continue
		}
		charge := BillingChargeRecord{ID: fmt.Sprintf("charge-overview-%d", i), UsageID: row.ID, PayloadHash: fmt.Sprintf("fixture-hash-%d", i),
			UserID: &user.ID, Amount: float64(i%17-8) / 8, APIKeyLabel: "Billed label", APIKeyMasked: "fixture masked", PriceSnapshot: JSONB(`{}`), CreatedAt: now}
		if errCreate := db.Create(&charge).Error; errCreate != nil {
			t.Fatal(errCreate)
		}
	}
	ptr := func(value time.Time) *time.Time { return &value }
	for _, c := range []struct {
		name string
		q    UsageObservabilityOverviewQuery
	}{
		{"auto missing bounds", UsageObservabilityOverviewQuery{}},
		{"fixed half-hour offset", UsageObservabilityOverviewQuery{From: ptr(now.Add(-12 * time.Minute)), To: ptr(now.Add(15 * time.Minute)), Interval: "hour", Timezone: "Asia/Kolkata"}},
		{"live and minute", UsageObservabilityOverviewQuery{From: ptr(now.Add(-4 * time.Minute)), To: ptr(now.Add(4 * time.Minute)), Interval: "minute"}},
		{"spring hour", UsageObservabilityOverviewQuery{From: ptr(spring.Add(-time.Hour)), To: ptr(spring.Add(time.Hour)), Interval: "hour", Timezone: "America/New_York"}},
		{"fall minute", UsageObservabilityOverviewQuery{From: ptr(fall.Add(-time.Hour)), To: ptr(fall.Add(time.Hour)), Interval: "minute", Timezone: "America/New_York"}},
		{"fall hour", UsageObservabilityOverviewQuery{From: ptr(fall.Add(-time.Hour)), To: ptr(fall.Add(time.Hour)), Interval: "hour", Timezone: "America/New_York"}},
		{"DST with implicit start", UsageObservabilityOverviewQuery{To: ptr(fall.Add(time.Hour)), Timezone: "America/New_York", Interval: "day"}},
		{"weekly with implicit end", UsageObservabilityOverviewQuery{From: ptr(spring.Add(-time.Hour)), Timezone: "Europe/Berlin", Interval: "week"}},
		{"filters", UsageObservabilityOverviewQuery{Provider: " OPENAI ", Model: "model-%", HomeIP: "192.0.2.1", Endpoint: "/v1", CredentialType: "api-key"}},
		{"empty implicit", UsageObservabilityOverviewQuery{Provider: "missing-provider"}},
		{"empty explicit", UsageObservabilityOverviewQuery{Provider: "missing-provider", From: ptr(now.Add(-time.Hour)), To: &now, Interval: "minute"}},
		{"bucket cap", UsageObservabilityOverviewQuery{From: &spring, To: &fall, Interval: "minute"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			want, errWant := repo.UsageObservabilityOverview(ctx, c.q)
			got, errGot := repo.overviewGoBench(ctx, c.q)
			if errWant != nil || errGot != nil {
				if c.name == "bucket cap" && errors.Is(errWant, ErrUsageObservabilityTooManyTrendBuckets) && errors.Is(errGot, ErrUsageObservabilityTooManyTrendBuckets) {
					return
				}
				t.Fatalf("Go error %v, SQL error %v", errGot, errWant)
			}
			if !reflect.DeepEqual(got, want) {
				wantJSON, _ := json.MarshalIndent(want, "", "  ")
				gotJSON, _ := json.MarshalIndent(got, "", "  ")
				wantLines, gotLines := strings.Split(string(wantJSON), "\n"), strings.Split(string(gotJSON), "\n")
				for i := 0; i < min(len(wantLines), len(gotLines)); i++ {
					if wantLines[i] != gotLines[i] {
						t.Fatalf("first JSON difference at line %d:\nGo: %s\nSQL: %s\ncontext: %v", i+1, gotLines[i], wantLines[i], wantLines[max(0, i-4):i])
					}
				}
				t.Fatalf("Go versus SQL differ (JSON lines: %d versus %d)", len(gotLines), len(wantLines))
			}
		})
	}
}
