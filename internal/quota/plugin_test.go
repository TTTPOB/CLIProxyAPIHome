package quota

import (
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestPluginQuotaWindowScope(t *testing.T) {
	now := time.Date(2026, 12, 13, 1, 0, 0, 0, time.UTC)
	weekly := pluginapi.QuotaBucket{Window: "7d", RemainingFraction: 0, ResetTime: now.Add(time.Hour).Format(time.RFC3339)}
	group := pluginapi.QuotaGroup{Buckets: []pluginapi.QuotaBucket{weekly}}
	resp := pluginapi.QuotaFetchResponse{Groups: []pluginapi.QuotaGroup{group}}
	result, failure := pluginProbeResult(resp, true, now)
	if failure != nil || !result.partial || len(result.windows) != 1 {
		t.Fatalf("weekly only: %+v %v", result, failure)
	}
	w := result.windows[0]
	if w.Scope != "account" || w.Status != "exhausted" || w.PeriodUnit != "week" || w.ResetAt == nil || !w.ResetAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("weekly: %+v", w)
	}
	for _, groups := range [][]pluginapi.QuotaGroup{
		{group, group},
		{{Buckets: []pluginapi.QuotaBucket{weekly, {Window: "model-A", RemainingFraction: 0}}}},
	} {
		result, failure = pluginProbeResult(pluginapi.QuotaFetchResponse{Groups: groups}, true, now)
		if failure != nil || len(result.windows) != 2 || result.windows[0].Scope != "unknown" || result.windows[1].Scope != "unknown" {
			t.Fatalf("ambiguous scope: %+v %v", result, failure)
		}
	}
	for _, buckets := range [][]pluginapi.QuotaBucket{nil, {weekly, weekly}, {{Window: "5h", RemainingFraction: 1.2}}, {{Window: "5h", ResetTime: now.Format(time.RFC3339)}}} {
		resp.Groups[0].Buckets = buckets
		if _, failure = pluginProbeResult(resp, true, now); failure == nil {
			t.Fatalf("invalid observation accepted: %+v", buckets)
		}
	}
}
