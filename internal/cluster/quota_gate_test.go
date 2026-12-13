package cluster

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	coreauth "github.com/router-for-me/CLIProxyAPIHome/internal/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPIHome/internal/registry"
)

func TestQuotaGateV21MigrationAndImport(t *testing.T) {
	ctx := t.Context()
	repo := newQuotaTestRepository(t)
	db, errDB := repo.database()
	if errDB != nil {
		t.Fatal(errDB)
	}
	// Recreate the empty quota table in this temporary database without v22 columns.
	if errDrop := db.Migrator().DropTable(&QuotaSnapshotRecord{}); errDrop != nil {
		t.Fatal(errDrop)
	}
	if errSchema := db.AutoMigrate(&databaseSnapshotV21QuotaSnapshotRecord{}); errSchema != nil {
		t.Fatal(errSchema)
	}
	now := time.Now().UTC().Truncate(time.Second)
	observed, expires, reset := now.Add(-time.Minute), now.Add(30*time.Minute), now.Add(5*time.Hour)
	for _, id := range []string{"base", "stale", "expired-reset", "model", "legacy", "other", "stale-window", "summary-only"} {
		provider := "codex"
		if id == "other" {
			provider = "claude"
		}
		seedQuotaSnapshotAuth(t, repo, id, provider, id, map[string]any{"type": provider})
		row := databaseSnapshotV21QuotaSnapshotRecord{CredentialID: id, QuotaStatus: "exhausted", CollectionStatus: "success", Source: "active_probe", ObservedAt: &observed, ExpiresAt: &expires, NextProbeAt: &expires, CollectorVersion: codexQuotaSnapshotVersion, ParserVersion: codexQuotaSnapshotVersion}
		window := QuotaWindowRecord{CredentialID: id, WindowID: "codex-5-hour", Scope: "account", Status: "exhausted", ResetAt: &reset, ObservedAt: observed, ExpiresAt: &expires, Mode: "rolling", Source: "active_probe", Unit: "percentage", PeriodUnit: "hour"}
		switch id {
		case "base":
			row.QuotaStatus = "healthy"
		case "stale":
			row.ExpiresAt = &observed
		case "expired-reset":
			window.ResetAt = &observed
		case "model":
			window.Scope = "model"
		case "legacy":
			window.WindowID = "codex-primary"
		case "stale-window":
			window.ExpiresAt = &observed
		case "summary-only":
			window.Status = "healthy"
		}
		if errInsert := db.Create(&row).Error; errInsert != nil {
			t.Fatal(errInsert)
		}
		if errWindow := db.Create(&window).Error; errWindow != nil {
			t.Fatal(errWindow)
		}
	}
	path := filepath.Join(t.TempDir(), "backup-v21.zip")
	if _, errExport := exportDatabaseSnapshotVersion(ctx, db, path, 21); errExport != nil {
		t.Fatal(errExport)
	}
	check := func(t *testing.T, target *Repository) {
		t.Helper()
		gate := NewQuotaGate(target)
		if errLoad := gate.Load(ctx); errLoad != nil {
			t.Fatal(errLoad)
		}
		ids := map[string]struct{}{}
		gate.Exclude(ids)
		if _, ok := ids["base"]; !ok || len(ids) != 1 {
			t.Fatalf("migrated exclusions = %v, want base only", ids)
		}
		snapshot, errGet := target.GetQuotaCredential(ctx, "base", now)
		if errGet != nil || snapshot.NextProbeAt == nil || !snapshot.NextProbeAt.Equal(reset) {
			t.Fatalf("reset schedule: %+v %v", snapshot, errGet)
		}
		targetDB, errTarget := target.database()
		if errTarget != nil {
			t.Fatal(errTarget)
		}
		// A later startup must not overwrite an existing gate's retry schedule.
		retry := now.Add(10 * time.Minute)
		if errSet := targetDB.Model(&QuotaSnapshotRecord{}).Where("credential_id = ?", "base").Update("next_probe_at", retry).Error; errSet != nil {
			t.Fatal(errSet)
		}
		if errMigrate := AutoMigrate(targetDB); errMigrate != nil {
			t.Fatal(errMigrate)
		}
		unchanged, errRead := target.GetQuotaCredential(ctx, "base", now)
		if errRead != nil || unchanged.NextProbeAt == nil || !unchanged.NextProbeAt.Equal(retry) {
			t.Fatalf("startup changed retry: %+v %v", unchanged, errRead)
		}
		if _, errClear := gate.Clear(ctx, "base", now); errClear != nil {
			t.Fatal(errClear)
		}
		if errMigrate := AutoMigrate(targetDB); errMigrate != nil {
			t.Fatal(errMigrate)
		}
		if errLoad := gate.Load(ctx); errLoad != nil {
			t.Fatal(errLoad)
		}
		clear(ids)
		gate.Exclude(ids)
		if len(ids) != 0 {
			t.Fatal("migration undid manual clear")
		}
	}
	t.Run("upgrade", func(t *testing.T) {
		if errMigrate := AutoMigrate(db); errMigrate != nil {
			t.Fatal(errMigrate)
		}
		check(t, repo)
	})
	t.Run("import", func(t *testing.T) {
		snapshot, errOpen := OpenDatabaseSnapshot(ctx, path)
		if errOpen != nil {
			t.Fatal(errOpen)
		}
		defer func() {
			if errClose := snapshot.Close(); errClose != nil {
				t.Error(errClose)
			}
		}()
		target := openDatabaseSnapshotSQLiteTestDB(t, filepath.Join(t.TempDir(), "target.db"))
		if _, errImport := ImportDatabaseSnapshot(ctx, target, snapshot, nil); errImport != nil {
			t.Fatal(errImport)
		}
		check(t, NewRepository(target))
	})
}

func TestQuotaGateDispatch(t *testing.T) {
	ctx := context.Background()
	repo := newQuotaTestRepository(t)
	gate := NewQuotaGate(repo)
	repo.SetQuotaSnapshotObserver(gate.Observe)
	manager := coreauth.NewManager(NewRuntimeAdapter(repo, "localhost"), &coreauth.RoundRobinSelector{}, nil)
	t.Cleanup(manager.Shutdown)
	manager.SetQuotaGate(gate)
	const provider = "quota-test"
	const a, b, disabled = "quota-a", "quota-b", "quota-disabled"
	for _, id := range []string{a, b, disabled} {
		registry.GetGlobalRegistry().RegisterClient(id, provider, []*registry.ModelInfo{{ID: "alpha", Object: "model", OwnedBy: provider}, {ID: "beta", Object: "model", OwnedBy: provider}})
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(id) })
		auth := &coreauth.Auth{ID: id, Index: id, Provider: provider, Status: coreauth.StatusActive, Disabled: id == disabled}
		if _, errSave := repo.UpsertAuth(ctx, auth, "register"); errSave != nil {
			t.Fatal(errSave)
		}
		if _, errRegister := manager.Register(coreauth.WithSkipPersist(ctx), auth); errRegister != nil {
			t.Fatal(errRegister)
		}
	}
	now := time.Now().UTC().Add(-time.Minute)
	write := func(id, window, status, scope string, at time.Time) {
		t.Helper()
		reset, next := at.Add(time.Minute), at.Add(time.Hour)
		input := QuotaSnapshotWrite{CredentialID: id, QuotaStatus: status, CollectionStatus: "success", Source: "active_probe", ObservedAt: &at, LastSuccessAt: &at, NextProbeAt: &next, ReplaceWindows: true, Windows: []QuotaWindow{{ID: window, Status: status, Scope: scope, ObservedAt: at, ResetAt: &reset}}}
		if ok, errWrite := repo.UpsertQuotaSnapshot(ctx, input); errWrite != nil || !ok {
			t.Fatalf("snapshot accepted=%v error=%v", ok, errWrite)
		}
	}
	calls := map[string]int{}
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls[r.Header.Get("X-Test-Credential")]++
		w.WriteHeader(http.StatusOK)
	})
	request := func(model, want string) {
		t.Helper()
		d, errDispatch := manager.Dispatch(ctx, []string{provider}, model, coreauth.Options{})
		if want == "" {
			if errDispatch == nil || d != nil {
				t.Fatalf("all blocked: decision=%v, error=%v", d, errDispatch)
			}
			return
		}
		if errDispatch != nil {
			t.Fatal(errDispatch)
		}
		req := httptest.NewRequest(http.MethodPost, "/"+model, nil)
		req.Header.Set("X-Test-Credential", d.Auth.ID)
		upstream.ServeHTTP(httptest.NewRecorder(), req)
		if d.Auth.ID != want {
			t.Fatalf("got %q, want %q", d.Auth.ID, want)
		}
	}
	write(a, "plugin:0:5h", "exhausted", "account", now)
	write(b, "plugin:0:7d", "exhausted", "model", now)
	for i := 0; i < 100; i++ {
		request([]string{"alpha", "beta"}[i%2], b)
	}
	if calls[a] != 0 || calls[b] != 100 {
		t.Fatal(calls)
	}
	t.Logf("100 dispatches across two models: exhausted=%d other=%d", calls[a], calls[b])
	write(b, "plugin:0:7d", "exhausted", "account", now.Add(time.Second))
	request("alpha", "")
	write(a, "plugin:0:7d", "healthy", "account", now.Add(time.Second))
	request("beta", "")
	gate = NewQuotaGate(repo)
	if errLoad := gate.Load(ctx); errLoad != nil {
		t.Fatal(errLoad)
	}
	manager.SetQuotaGate(gate)
	repo.SetQuotaSnapshotObserver(gate.Observe)
	request("beta", "")
	if _, errClear := manager.ClearQuotaCooldown(ctx, a, "alpha"); errClear != nil {
		t.Fatal(errClear)
	}
	request("alpha", "")
	result, errClear := manager.ClearQuotaCooldown(ctx, a, "")
	if errClear != nil || !result.Cleared {
		t.Fatalf("clear=%+v err=%v", result, errClear)
	}
	request("alpha", a)
	write(a, "plugin:0:5h", "exhausted", "account", now.Add(2*time.Second))
	if errLoad := gate.Load(ctx); errLoad != nil {
		t.Fatal(errLoad)
	}
	request("beta", a)
	write(a, "plugin:0:5h", "exhausted", "account", now.Add(2*time.Minute))
	request("beta", "")
	write(b, "plugin:0:7d", "healthy", "account", now.Add(3*time.Minute))
	request("beta", b)
}

func TestQuotaGateCodexSparseHeaders(t *testing.T) {
	ctx := context.Background()
	repo := newQuotaTestRepository(t)
	const id = "gate-codex"
	seedQuotaSnapshotAuth(t, repo, id, "codex", "Codex", map[string]any{"type": "codex", "email": "test@example.com"})
	gate := NewQuotaGate(repo)
	repo.SetQuotaSnapshotObserver(gate.Observe)
	start := time.Now().UTC().Add(-time.Minute)
	appendHeader := func(seq, minutes, used int, want bool) {
		t.Helper()
		at := start.Add(time.Duration(seq) * time.Second)
		payload := fmt.Sprintf(`{"timestamp":%q,"provider":"codex","auth_type":"oauth","auth_index":%q,"request_id":"gate-%d","response_headers":{"X-Codex-Active-Limit":["codex"],"X-Codex-Primary-Used-Percent":["%d"],"X-Codex-Primary-Window-Minutes":["%d"],"X-Codex-Primary-Reset-After-Seconds":["600"]}}`, at.Format(time.RFC3339Nano), id, seq, used, minutes)
		if _, errAppend := repo.AppendUsageWithRuntime(ctx, payload, UsageRuntimeMetadata{}); errAppend != nil {
			t.Fatal(errAppend)
		}
		ids := map[string]struct{}{}
		gate.Exclude(ids)
		if _, blocked := ids[id]; blocked != want {
			t.Fatalf("header %d: blocked=%v want %v", seq, blocked, want)
		}
	}
	appendHeader(1, 300, 100, true)
	appendHeader(2, 10080, 10, true)
	appendHeader(3, 300, 10, false)
	appendHeader(4, 300, 100, true)
	if cleared, errClear := gate.Clear(ctx, id, start.Add(10*time.Second)); errClear != nil || !cleared {
		t.Fatalf("clear=%v error=%v", cleared, errClear)
	}
	appendHeader(5, 300, 100, false)
	appendHeader(11, 300, 100, true)
}

func TestQuotaGateProbeSchedule(t *testing.T) {
	t.Run("early reset", func(t *testing.T) { testQuotaGateSchedule(t, time.Minute) })
	t.Run("five hour reset", func(t *testing.T) { testQuotaGateSchedule(t, 5*time.Hour) })
}

func testQuotaGateSchedule(t *testing.T, delay time.Duration) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reset, next := now.Add(delay), now.Add(30*time.Minute)
	ctx := context.Background()
	repo := newQuotaTestRepository(t)
	const id = "gate-reprobe"
	seedQuotaSnapshotAuth(t, repo, id, "codex", "Codex", map[string]any{"type": "codex"})
	gate := NewQuotaGate(repo)
	repo.SetQuotaSnapshotObserver(gate.Observe)
	input := QuotaSnapshotWrite{CredentialID: id, QuotaStatus: "exhausted", Source: "active_probe", ObservedAt: &now, CollectionStatus: "partial", NextProbeAt: &next, ExpiresAt: &next, CollectorVersion: QuotaSnapshotVersion("codex"), Windows: []QuotaWindow{{ID: "codex-7d", Scope: "account", Status: "exhausted", ResetAt: &reset, ObservedAt: now}}}
	if ok, errSave := repo.UpsertQuotaSnapshot(ctx, input); errSave != nil || !ok {
		t.Fatalf("write=%v err=%v", ok, errSave)
	}
	claim := func(at time.Time, want bool) {
		t.Helper()
		if ok, errClaim := repo.ClaimEligibleQuotaProbe(ctx, id, "owner", at, time.Minute); errClaim != nil || ok != want {
			t.Fatalf("claim at %v: %v err=%v", at, ok, errClaim)
		}
	}
	if next.Before(reset) {
		claim(next, false)
		if ok, errClaim := repo.ForceClaimEligibleQuotaProbe(ctx, id, "manual", next, time.Minute); errClaim != nil || !ok {
			t.Fatalf("manual claim=%v err=%v", ok, errClaim)
		}
	}
	claim(reset.Add(-time.Second), false)
	claim(reset, true)
	retry := reset.Add(5 * time.Minute)
	if errFail := repo.FailQuotaProbeAt(ctx, id, "owner", QuotaCollectionError{Code: "UPSTREAM_UNAVAILABLE", Retryable: true}, retry, reset); errFail != nil {
		t.Fatal(errFail)
	}
	claim(retry.Add(-time.Second), false)
	claim(retry, true)
	if errLoad := gate.Load(ctx); errLoad != nil {
		t.Fatal(errLoad)
	}
	blocked := make(map[string]struct{})
	gate.Exclude(blocked)
	if len(blocked) != 1 {
		t.Fatal("failed recheck released the credential")
	}
	input.ObservedAt = &retry
	input.QuotaStatus = "healthy"
	input.Windows[0].Status = "healthy"
	input.Windows[0].ObservedAt = retry
	input.ExpectedProbeOwner = "owner"
	input.ClearProbeLease = true
	if ok, errSave := repo.UpsertQuotaSnapshot(ctx, input); errSave != nil || !ok {
		t.Fatalf("recovery=%v err=%v", ok, errSave)
	}
	clear(blocked)
	gate.Exclude(blocked)
	if len(blocked) != 0 {
		t.Fatal("confirmed recovery did not release the credential")
	}
}
