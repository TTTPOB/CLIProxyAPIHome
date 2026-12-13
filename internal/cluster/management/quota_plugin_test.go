//go:build linux && cgo

package management

import (
	"context"
	"encoding/json"
	"math"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginhost"
	coreauth "github.com/router-for-me/CLIProxyAPIHome/internal/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPIHome/internal/cluster"
	appconfig "github.com/router-for-me/CLIProxyAPIHome/internal/config"
	"github.com/router-for-me/CLIProxyAPIHome/internal/home"
	"github.com/router-for-me/CLIProxyAPIHome/internal/quota"
)

func TestPluginQuotaSnapshots(t *testing.T) {
	root := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-buildmode=c-shared", "-o", filepath.Join(root, "plugins", runtime.GOOS, runtime.GOARCH, "probe-v1.0.0.so"), "./testdata/quotaplugin")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Chdir(root)
	openRepo := func() (*cluster.Repository, func()) {
		db, errOpen := cluster.OpenSQLite(t.Context(), filepath.Join(root, "home.db"))
		if errOpen != nil {
			t.Fatal(errOpen)
		}
		sqlDB, errDB := db.DB()
		if errDB != nil {
			t.Fatal(errDB)
		}
		if errMigrate := cluster.AutoMigrate(db); errMigrate != nil {
			t.Fatal(errMigrate)
		}
		return cluster.NewRepository(db), func() {
			if errClose := sqlDB.Close(); errClose != nil {
				t.Error(errClose)
			}
		}
	}
	repo, closeRepo := openRepo()
	h := NewHandler(repo, nil, "192.0.2.10", 0)
	rt, err := home.NewRuntime(&appconfig.Config{AuthDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Stop()
	h.runtime = rt
	enabled := true
	rt.PluginHost().ApplyConfig(t.Context(), pluginhost.RuntimeConfig{Enabled: true, Dir: "plugins", Configs: map[string]pluginhost.PluginInstanceConfig{"probe": {Enabled: &enabled}}})
	now := time.Now().UTC()
	collector := quota.NewCollector(h.repo, quota.Options{PluginHost: rt.PluginHost(), Now: func() time.Time { return now }})
	h.SetQuotaRecollectTrigger(collector)
	defer collector.Stop()
	const provider = "openai-compatible-fixture"
	for id, key := range map[string]string{"one": "fixture-a", "two": "fixture-b", "three": "fixture-empty"} {
		a := &coreauth.Auth{ID: id, Index: id, Provider: provider, Status: coreauth.StatusActive, Attributes: map[string]string{"source": "config:fixture", "api_key": key, "compat_name": "fixture", "provider_key": provider}}
		if _, errSave := repo.UpsertAuth(t.Context(), a, "test"); errSave != nil {
			t.Fatal(errSave)
		}
	}
	get := func(id string) *cluster.QuotaCredentialSnapshot {
		t.Helper()
		item, errGet := repo.GetQuotaCredential(t.Context(), id, now)
		if errGet != nil {
			t.Fatal(errGet)
		}
		return item
	}
	if item := get("one"); item.CollectionStatus != "idle" || item.Freshness != "never" {
		t.Fatalf("before probe: %+v", item)
	}
	post := func(body string, handler gin.HandlerFunc, status int) string {
		t.Helper()
		r := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(r)
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(body))
		handler(c)
		if r.Code != status {
			t.Fatalf("%d: %s", r.Code, r.Body.String())
		}
		return r.Body.String()
	}
	check := func(id string, ratio float64) {
		t.Helper()
		item := get(id)
		if len(item.Windows) != 2 || len(item.PrimaryWindows) != 2 || item.Windows[0].ID != "plugin:0:5h" || item.Windows[1].PeriodUnit != "week" || item.Windows[0].RemainingRatio == nil || math.Abs(*item.Windows[0].RemainingRatio-ratio) > 1e-9 || item.QuotaBlocked != (ratio == 0) {
			t.Fatalf("%s: %+v", id, item)
		}
	}
	for range 2 {
		body := post(`{"auth_index":"one","plugin_id":"probe"}`, h.FetchCredentialQuota, 200)
		if !strings.Contains(body, `"remainingFraction":0.7`) {
			t.Fatal(body)
		}
		check("one", .7)
	}
	body := post(`{"credential_ids":["two"],"providers":["openai-compatible-fixture"]}`, h.CollectQuota, 202)
	collector.Wait()
	if !strings.Contains(body, `"accepted":1`) {
		t.Fatal(body)
	}
	check("two", .4)
	check("one", .7)
	if get("three").Freshness != "never" {
		t.Fatal("collect ignored ID filter")
	}
	// The initial scheduled pass needs no usage or management request.
	observed := make(chan string, 3)
	repo.SetQuotaSnapshotObserver(func(_ context.Context, input cluster.QuotaSnapshotWrite) { observed <- input.CredentialID })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	scheduledAt := now
	scheduled := quota.NewCollector(repo, quota.Options{PluginHost: rt.PluginHost(), Now: func() time.Time { return scheduledAt }})
	defer scheduled.Stop()
	scheduled.Start(ctx)
	select {
	case id := <-observed:
		if id != "three" {
			t.Fatalf("unexpected scheduled probe: %s", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("scheduled probe did not commit")
	}
	cancel()
	check("three", 0)
	r := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(r)
	c.Request = httptest.NewRequest("GET", "/quota/credentials/three", nil)
	c.Params = gin.Params{{Key: "credential_id", Value: "three"}}
	h.GetQuotaCredential(c)
	var detail struct {
		Credential cluster.QuotaCredentialSnapshot
		Windows    []cluster.QuotaWindow
	}
	if errDecode := json.Unmarshal(r.Body.Bytes(), &detail); errDecode != nil || !detail.Credential.QuotaBlocked || len(detail.Windows) != 2 {
		t.Fatal(r.Body.String())
	}
	now = now.Add(time.Hour)
	if errWrite := os.WriteFile("fixture-fail", nil, 0600); errWrite != nil {
		t.Fatal(errWrite)
	}
	post(`{"auth_index":"one"}`, h.FetchCredentialQuota, 200)
	check("one", .7)
	if item := get("one"); item.Freshness != "stale" || item.CollectionStatus != "failed" || item.NextProbeAt == nil || !item.NextProbeAt.After(now) {
		t.Fatalf("failed retry: %+v", item)
	}
	if ok, errClaim := repo.ClaimEligibleQuotaProbe(t.Context(), "one", "other", now, time.Minute); errClaim != nil || ok {
		t.Fatalf("retry backoff: %v %v", ok, errClaim)
	}
	closeRepo()
	repo, closeRepo = openRepo()
	defer closeRepo()
	check("one", .7)
	check("two", .4)
	check("three", 0)
	// Reopening without the plugin must not turn history into a refresh action.
	for _, id := range []string{"one", "two", "three"} {
		if item := get(id); item.CollectionStatus != "unsupported" {
			t.Fatalf("%s after unload: %s", id, item.CollectionStatus)
		}
	}
	list, errList := repo.ListQuotaCredentials(t.Context(), cluster.QuotaListQuery{Now: now, CollectionStatuses: map[string]struct{}{"unsupported": {}}})
	if errList != nil || list.Total != 3 {
		t.Fatalf("unsupported rows: %d %v", list.Total, errList)
	}
	gate := cluster.NewQuotaGate(repo)
	if cleared, errClear := gate.Clear(t.Context(), "three", now); errClear != nil || !cleared {
		t.Fatalf("manual clear: %v %v", cleared, errClear)
	}
	if item := get("three"); item.QuotaBlocked || item.CollectionStatus != "unsupported" || len(item.Windows) != 2 {
		t.Fatalf("after clear: %+v", item)
	}
	repo.SetQuotaPluginSupport(rt.PluginHost().HasQuotaProviderContext)
	if get("one").CollectionStatus != "failed" || get("two").CollectionStatus != "success" {
		t.Fatal("plugin availability must not overwrite stored collection results")
	}
}
