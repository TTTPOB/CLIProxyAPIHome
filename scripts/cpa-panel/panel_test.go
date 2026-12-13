package panel

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPIHome/internal/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPIHome/internal/cluster"
	"github.com/router-for-me/CLIProxyAPIHome/internal/config"
	"github.com/router-for-me/CLIProxyAPIHome/internal/home"
	"github.com/router-for-me/CLIProxyAPIHome/internal/managementhttp"
)

func TestCodexPanel(t *testing.T) {
	file := os.Getenv("CPA_PANEL_HTML")
	if file == "" {
		t.Skip("run bash panel.sh test")
	}
	t.Setenv("MANAGEMENT_PASSWORD", "panel-fixture")
	dir := t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := cluster.OpenSQLite(t.Context(), filepath.Join(dir, "home.db"))
	check(err)
	sqlDB, err := db.DB()
	check(err)
	defer func() { check(sqlDB.Close()) }()
	check(cluster.AutoMigrate(db))
	repo := cluster.NewRepository(db)
	check(repo.ReplaceConfigSnapshot(t.Context(), map[string]any{"auth-dir": dir}))
	for _, id := range []string{"alpha", "beta"} {
		_, errUpsert := repo.UpsertAuth(t.Context(), &auth.Auth{
			ID: id, Index: id, FileName: id, Provider: "codex", Status: auth.StatusActive,
			Metadata: map[string]any{"type": "codex", "email": id + "@example.invalid"},
		}, "fixture")
		check(errUpsert)
	}
	runtime, err := home.NewRuntime(&config.Config{AuthDir: dir})
	check(err)
	defer runtime.Stop()
	built, err := managementhttp.Build(filepath.Join(dir, "config.yaml"), managementhttp.WithDatabaseManagement(managementhttp.DatabaseManagementOption{
		Enabled: true, Repository: repo, Runtime: runtime,
	}))
	check(err)
	// Only expose the two read endpoints, even if the browser interception fails.
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == "GET" || r.Method == "OPTIONS") && (r.URL.Path == "/v8/management/config" || r.URL.Path == "/v8/management/credentials") {
			built.Engine.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	defer api.Close()
	response, err := http.Get(api.URL + "/v8/management/config")
	check(err)
	check(response.Body.Close())
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated config: got %d, want 401", response.StatusCode)
	}
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, file) }))
	defer web.Close()
	script, err := os.ReadFile("smoke.js")
	check(err)
	session := fmt.Sprintf("-s=cpa-panel-%d", os.Getpid())
	run := func(args ...string) string {
		t.Helper()
		out, errRun := exec.CommandContext(t.Context(), "playwright-cli", append([]string{session}, args...)...).CombinedOutput()
		if errRun != nil || strings.Contains(string(out), "### Error") {
			t.Fatalf("%v: %s", errRun, out)
		}
		return string(out)
	}
	cfg := os.Getenv("PLAYWRIGHT_CONFIG")
	if cfg == "" {
		cfg = filepath.Join(os.Getenv("HOME"), ".config/playwright-cli/default.json")
	}
	run("open", "--config", cfg, "about:blank")
	defer run("close")
	code := strings.NewReplacer("PANEL_URL", web.URL, "HOME_URL", api.URL).Replace(string(script))
	out := run("--raw", "run-code", code)
	if !strings.Contains(out, "cancelled; consume=0") {
		t.Fatal(out)
	}
	t.Log(out)
}
