package home

import (
	"testing"
	"time"

	coreauth "github.com/router-for-me/CLIProxyAPIHome/internal/cliproxy/auth"
)

// These are the scheduling fields emitted by the CPA wire probe in testdata.
// Neither the plugin ABI's retry delay nor its credential scope reaches Home.
func TestPluginUsageFeedbackScope(t *testing.T) {
	for _, tc := range []struct {
		name, outcome string
		cooldown      bool
	}{
		{"indistinguishable 429", `"failed":true,"fail":{"status_code":429,"body":"Responses upstream rejected request"}`, true},
		{"SSE failure frame without error detail", `"failed":false,"fail":{"status_code":200,"body":""}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credential := &coreauth.Auth{ID: "fixture-id", Index: "fixture-index", Provider: "fixture", Status: coreauth.StatusActive}
			rt := newUsageResultTestRuntime(t, credential)
			payload := `{"auth_index":"fixture-index","provider":"fixture","model":"model-a",` + tc.outcome + `}`
			if err := rt.RecordUsagePayload(t.Context(), payload); err != nil {
				t.Fatal(err)
			}
			got, ok := rt.coreManager.GetByID(credential.ID)
			if !ok {
				t.Fatal("credential disappeared")
			}
			selector := &coreauth.FillFirstSelector{}
			check := func(model string, available bool) {
				t.Helper()
				selected, err := selector.Pick(t.Context(), got.Provider, model, coreauth.Options{}, []*coreauth.Auth{got})
				if (err == nil && selected != nil) != available {
					t.Fatalf("%s: want availability %t, got selection=%t err=%v", model, available, selected != nil, err)
				}
			}
			check("model-b", true)
			check("model-a", !tc.cooldown)
			if tc.cooldown {
				state := got.ModelStates["model-a"]
				if state == nil || state.Quota.Scope != "model" || !state.NextRetryAfter.After(time.Now()) {
					t.Fatal("expected model-only backoff")
				}
				state.NextRetryAfter = time.Now().Add(-time.Minute)
				state.Quota.NextRecoverAt = state.NextRetryAfter
				check("model-a", true)
			}
		})
	}
}
