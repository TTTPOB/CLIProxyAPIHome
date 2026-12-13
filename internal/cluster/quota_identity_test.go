package cluster

import (
	"context"
	"strconv"
	"testing"
	"time"
)

func TestPluginQuotaIdentityOnProviderReplacement(t *testing.T) {
	const id = "55555555-5555-4555-8555-555555555555"
	const base = "https://example.test/v1"
	for _, tc := range []struct {
		name, key, url string
		changed        bool
	}{
		{"rotate", "replacement", base, true},
		{"move", "original", "https://other.test/v1", true},
		{"priority", "original", base, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			repo := newCredentialFoundationTestRepository(t)
			repo.SetQuotaPluginSupport(func(_ context.Context, provider string) bool { return provider == "openai-compatible-fixture" })
			gate := NewQuotaGate(repo)
			repo.SetQuotaSnapshotObserver(gate.Observe)
			replace := func(key, url string, priority int) int64 {
				t.Helper()
				config := map[string]any{"openai-compatibility": []any{map[string]any{"name": "fixture", "base-url": url, "priority": priority, "api-key-entries": []any{map[string]any{"id": id, "api-key": key}}}}}
				if errReplace := repo.ReplaceConfigSnapshot(ctx, config); errReplace != nil {
					t.Fatal(errReplace)
				}
				auth, record, errGet := repo.GetAuth(ctx, id)
				if errGet != nil || auth == nil || auth.Attributes["api_key"] != key || auth.Attributes["base_url"] != url || auth.Attributes["priority"] != strconv.Itoa(priority) {
					t.Fatalf("provider reconciliation failed: %v", errGet)
				}
				return record.QuotaIdentityVersion
			}
			version := replace("original", base, 1)
			now := time.Now().UTC()
			reset := now.Add(7 * 24 * time.Hour)
			zero := 0.0
			input := QuotaSnapshotWrite{CredentialID: id, QuotaStatus: "exhausted", CollectionStatus: "success", Source: "active_probe", ObservedAt: &now, LastSuccessAt: &now, NextProbeAt: &reset, ReplaceWindows: true, Windows: []QuotaWindow{{ID: "plugin:0:7d", Scope: "account", RemainingRatio: &zero, ObservedAt: now, ResetAt: &reset}}}
			if ok, errSave := repo.UpsertQuotaSnapshot(ctx, input); errSave != nil || !ok {
				t.Fatalf("save: %v %v", ok, errSave)
			}
			check := func(wantBlocked bool) {
				t.Helper()
				if errLoad := gate.Load(ctx); errLoad != nil {
					t.Fatal(errLoad)
				}
				ids := map[string]struct{}{}
				gate.Exclude(ids)
				_, blocked := ids[id]
				item, errRead := repo.GetQuotaCredential(ctx, id, now)
				if errRead != nil {
					t.Fatal(errRead)
				}
				if blocked != wantBlocked || item.QuotaBlocked != wantBlocked || (len(item.Windows) == 1) != wantBlocked || (!wantBlocked && (item.Freshness != "never" || item.NextProbeAt != nil)) {
					t.Fatalf("blocked=%v windows=%d freshness=%s next=%v", blocked, len(item.Windows), item.Freshness, item.NextProbeAt)
				}
			}
			check(true)
			next := replace(tc.key, tc.url, 2)
			check(!tc.changed)
			if (next > version) != tc.changed {
				t.Fatalf("identity generation: %d -> %d", version, next)
			}
			if ok, errClaim := repo.ClaimEligibleQuotaProbe(ctx, id, "test", now, time.Minute); errClaim != nil || ok != tc.changed {
				t.Fatalf("scheduled probe: %v %v", ok, errClaim)
			}
		})
	}
}
