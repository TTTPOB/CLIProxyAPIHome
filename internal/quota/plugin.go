package quota

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	coreauth "github.com/router-for-me/CLIProxyAPIHome/internal/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPIHome/internal/cluster"
	log "github.com/sirupsen/logrus"
)

func pluginRequest(auth *coreauth.Auth) pluginapi.QuotaFetchRequest {
	return pluginapi.QuotaFetchRequest{AuthID: auth.ID, AuthIndex: auth.Index, Provider: auth.Provider, Attributes: auth.Attributes, Metadata: auth.Metadata}
}

// FetchPluginQuota keeps the synchronous SDK response independent of snapshot
// ownership. An explicit provider override must not write another account's data.
func (c *Collector) FetchPluginQuota(ctx context.Context, auth *coreauth.Auth, pluginID, provider string) (pluginapi.QuotaFetchResponse, bool, error) {
	host := c.options.PluginHost
	claimed := false
	selected := host.QuotaProviderPluginIDs(ctx)[strings.ToLower(strings.TrimSpace(auth.Provider))]
	if quotaAuthEnabled(auth) && !quotaProbeEligible(auth) && strings.EqualFold(provider, auth.Provider) && selected != "" && (pluginID == "" || pluginID == selected) {
		var errClaim error
		claimed, errClaim = c.repo.ForceClaimEligibleQuotaProbe(ctx, auth.ID, c.options.Owner, c.options.Now().UTC(), c.options.LeaseDuration)
		if errClaim != nil {
			log.WithError(errClaim).WithField("credential_id", auth.ID).Warn("quota collector: manual claim failed")
		}
	}
	req := pluginRequest(auth)
	req.Provider = provider
	var resp pluginapi.QuotaFetchResponse
	var handled bool
	var errFetch error
	if pluginID != "" {
		resp, handled, errFetch = host.FetchQuotaByPlugin(ctx, pluginID, req)
	} else {
		resp, handled, errFetch = host.FetchQuota(ctx, req)
	}
	if claimed {
		result, failure := pluginProbeResult(resp, handled && errFetch == nil, c.options.Now().UTC())
		c.completeProbe(ctx, auth, result, failure)
	}
	return resp, handled, errFetch
}

func pluginProbeResult(resp pluginapi.QuotaFetchResponse, success bool, now time.Time) (probeResult, *probeError) {
	failure := &probeError{code: "PLUGIN_QUOTA_FAILED", message: "Plugin returned no usable quota windows.", retryable: true}
	if !success {
		return probeResult{}, failure
	}
	result := probeResult{replaceWindows: true, boundWindowLifetimes: true}
	account := len(resp.Groups) == 1
	for i, group := range resp.Groups {
		seen := make(map[string]bool)
		for _, b := range group.Buckets {
			label := strings.TrimSpace(b.Window)
			key := strings.ToLower(label)
			if key == "" || strings.Contains(key, ",") || seen[key] || math.IsNaN(b.RemainingFraction) || b.RemainingFraction < 0 || b.RemainingFraction > 1 {
				return probeResult{}, failure
			}
			seen[key] = true
			w := cluster.QuotaWindow{ID: fmt.Sprintf("plugin:%d:%s", i, key), Label: &label, Scope: "unknown", Mode: "unknown", Unit: "percentage", RemainingRatio: &b.RemainingFraction, ObservedAt: now, Source: "active_probe", Priority: len(result.windows)}

			if b.ResetTime != "" {
				reset, errParse := time.Parse(time.RFC3339Nano, b.ResetTime)
				if errParse != nil || !reset.After(now) {
					return probeResult{}, failure
				}
				w.ResetAt = &reset
			}
			if seconds := pluginWindowSeconds(key); seconds > 0 {
				w.WindowSeconds = &seconds
				w.PeriodUnit, w.PeriodValue = quotaProbePeriod(seconds)
			} else {
				account = false
			}
			cluster.NormalizeQuotaWindowValues(&w)
			result.windows = append(result.windows, w)
		}
		if seen["5h"] != seen["7d"] {
			result.partial = true
		}
	}
	if len(result.windows) == 0 {
		return probeResult{}, failure
	}
	// The SDK has no scope field. Named limits and multiple groups can
	// describe separate models rather than an account-wide pool.
	if account {
		for i := range result.windows {
			result.windows[i].Scope = "account"
		}
	}
	return result, nil
}

func pluginWindowSeconds(key string) int64 {
	if days, ok := strings.CutSuffix(key, "d"); ok {
		n, errParse := strconv.ParseUint(days, 10, 32)
		if errParse != nil {
			return 0
		}
		return int64(n) * 86400
	}
	d, errParse := time.ParseDuration(key)
	if errParse != nil || d < time.Second {
		return 0
	}
	return int64(d / time.Second)
}
