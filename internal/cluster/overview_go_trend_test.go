package cluster

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Most requests specify both bounds, so only the applied bucket scheme is
// populated. With missing bounds, retain the few candidate bucket schemes
// rather than buffering source rows to determine the interval after scanning.
type goOverviewTrend struct {
	interval string
	buckets  map[int64]*goOverviewAccumulator
}

type goOverviewTrends struct {
	location *time.Location
	all      []goOverviewTrend
}

func newGoOverviewTrends(q UsageObservabilityOverviewQuery, location *time.Location) (goOverviewTrends, error) {
	trends := goOverviewTrends{location: location}
	interval := strings.ToLower(strings.TrimSpace(q.Interval))
	var intervals []string
	if q.From != nil && q.To != nil {
		var errInterval error
		interval, errInterval = usageObservabilityOverviewIntervalForBounds(q.Interval, location, q.From, q.To, usageObservabilityOverviewBounds{})
		if errInterval != nil {
			return goOverviewTrends{}, errInterval
		}
		intervals = []string{interval}
	} else {
		switch interval {
		case "minute", "hour", "day", "week":
			intervals = []string{interval}
		default:
			intervals = []string{"hour", "day", "week"}
		}
	}
	for _, candidate := range intervals {
		trends.all = append(trends.all, goOverviewTrend{candidate, make(map[int64]*goOverviewAccumulator)})
	}
	return trends, nil
}

func (t *goOverviewTrends) add(row *goOverviewRow) {
	for i := range t.all {
		candidate := &t.all[i]
		if candidate.buckets == nil {
			continue
		}
		start, _ := usageObservabilityBucketRange(time.Unix(row.epoch.Int64, 0), candidate.interval, t.location)
		bucket := start.Unix()
		a := candidate.buckets[bucket]
		if a == nil {
			if len(candidate.buckets) >= 2*UsageObservabilityMaxTrendBuckets {
				candidate.buckets = nil
				continue
			}
			a = &goOverviewAccumulator{}
			candidate.buckets[bucket] = a
		}
		a.add(row)
	}
}

func (t *goOverviewTrends) finish(interval string, q UsageObservabilityRecordQuery, bounds usageObservabilityOverviewBounds) ([]UsageObservabilityTrendPoint, error) {
	for _, candidate := range t.all {
		if candidate.interval != interval {
			continue
		}
		if candidate.buckets == nil {
			return nil, fmt.Errorf("%w: interval %q", ErrUsageObservabilityTooManyTrendBuckets, interval)
		}
		keys := make([]int64, 0, len(candidate.buckets))
		for bucket := range candidate.buckets {
			keys = append(keys, bucket)
		}
		slices.Sort(keys)
		points := make([]UsageObservabilityTrendPoint, 0, len(keys))
		for _, key := range keys {
			a := candidate.buckets[key]
			totals := a.totalsRow()
			row := usageObservabilityTotalsFromRow(&totals)
			start, end := usageObservabilityBucketRange(time.Unix(key, 0).UTC(), interval, t.location)
			points = append(points, UsageObservabilityTrendPoint{
				BucketStart: start, BucketEnd: end, RequestCount: row.RequestCount,
				SuccessCount: row.SuccessCount, FailedCount: row.FailedCount,
				InputTokens: row.InputTokens, OutputTokens: row.OutputTokens, ReasoningTokens: row.ReasoningTokens,
				CachedTokens: row.CachedTokens, CacheReadTokens: row.CacheReadTokens, CacheCreationTokens: row.CacheCreationTokens,
				TotalTokens:    row.TotalTokens,
				TokenBreakdown: row.TokenBreakdown, TotalAmount: row.TotalAmount, AvgLatencyMS: row.AvgLatencyMS,
				P95LatencyMS: goOverviewFloatPtr(a.latency.percentile(95)),
			})
		}
		return usageObservabilityFillTrend(points, interval, t.location, q.From, q.To, bounds)
	}
	return nil, fmt.Errorf("no Go overview bucket scheme for %s", interval)
}
