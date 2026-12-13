package cluster

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"
)

func TestOverviewCalendarBuckets(t *testing.T) {
	ctx := context.Background()
	repo, closeRepo := newBillingTestRepository(t, ctx)
	defer closeRepo()
	db, errDB := repo.database()
	if errDB != nil {
		t.Fatal(errDB)
	}
	stamp := func(value string) time.Time {
		t.Helper()
		result, errParse := time.Parse(time.RFC3339, value)
		if errParse != nil {
			t.Fatal(errParse)
		}
		return result
	}
	type bucket struct {
		start, next string
		count       int64
	}
	for i, test := range []struct {
		name, timezone, interval string
		from, to                 string
		rows                     []string
		want                     []bucket
	}{
		{
			name: "half hour offset and exclusive end", timezone: "Asia/Kolkata", interval: "hour",
			from: "2026-06-14T12:29:00Z", to: "2026-06-14T14:30:00Z",
			rows: []string{"2026-06-14T12:29:00Z", "2026-06-14T12:30:00Z", "2026-06-14T14:30:00Z"},
			want: []bucket{
				{"2026-06-14T11:30:00Z", "2026-06-14T12:30:00Z", 1},
				{"2026-06-14T12:30:00Z", "2026-06-14T13:30:00Z", 1},
				{"2026-06-14T13:30:00Z", "2026-06-14T14:30:00Z", 0},
			},
		},
		{
			name: "spring forward day lasts 23 hours", timezone: "America/New_York", interval: "day",
			from: "2026-03-08T05:00:00Z", to: "2026-03-09T05:00:00Z",
			rows: []string{"2026-03-08T06:59:59Z", "2026-03-08T07:00:00Z", "2026-03-09T04:00:00Z"},
			want: []bucket{
				{"2026-03-08T05:00:00Z", "2026-03-09T04:00:00Z", 2},
				{"2026-03-09T04:00:00Z", "2026-03-10T04:00:00Z", 1},
			},
		},
		{
			name: "Monday week boundary with implicit end", timezone: "Asia/Kolkata", interval: "week",
			from: "2026-06-14T18:29:00Z",
			rows: []string{"2026-06-14T18:29:00Z", "2026-06-14T18:30:00Z"},
			want: []bucket{
				{"2026-06-07T18:30:00Z", "2026-06-14T18:30:00Z", 1},
				{"2026-06-14T18:30:00Z", "2026-06-21T18:30:00Z", 1},
			},
		},
		{
			name: "fall back keeps both occurrences and later hours", timezone: "America/New_York", interval: "hour",
			from: "2026-11-01T05:00:00Z", to: "2026-11-01T08:00:00Z",
			rows: []string{"2026-11-01T05:30:00Z", "2026-11-01T06:30:00Z", "2026-11-01T06:45:00Z", "2026-11-01T07:30:00Z"},
			want: []bucket{
				{"2026-11-01T05:00:00Z", "2026-11-01T06:00:00Z", 1},
				{"2026-11-01T06:00:00Z", "2026-11-01T07:00:00Z", 2},
				{"2026-11-01T07:00:00Z", "2026-11-01T08:00:00Z", 1},
			},
		},
		{
			name: "fall back minute at the fold", timezone: "America/New_York", interval: "minute",
			from: "2026-11-01T05:59:00Z", to: "2026-11-01T06:02:00Z",
			rows: []string{"2026-11-01T05:59:59Z", "2026-11-01T06:00:00Z", "2026-11-01T06:00:59Z", "2026-11-01T06:02:00Z"},
			want: []bucket{
				{"2026-11-01T05:59:00Z", "2026-11-01T06:00:00Z", 1},
				{"2026-11-01T06:00:00Z", "2026-11-01T06:01:00Z", 2},
				{"2026-11-01T06:01:00Z", "2026-11-01T06:02:00Z", 0},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			provider := fmt.Sprintf("calendar-%d", i)
			rows := make([]UsageRecord, 0, len(test.rows))
			for _, value := range test.rows {
				ts := stamp(value)
				rows = append(rows, UsageRecord{Timestamp: ts, CreatedAt: ts, Provider: provider, PayloadJSON: JSONB(`{}`)})
			}
			if errCreate := db.Create(&rows).Error; errCreate != nil {
				t.Fatal(errCreate)
			}
			from := stamp(test.from)
			q := UsageObservabilityOverviewQuery{From: &from, Timezone: test.timezone, Interval: test.interval, Provider: provider}
			if test.to != "" {
				to := stamp(test.to)
				q.To = &to
			}
			for _, impl := range []struct {
				name string
				call func(context.Context, UsageObservabilityOverviewQuery) (UsageObservabilityOverview, error)
			}{
				{"SQL", repo.UsageObservabilityOverview},
				{"Go", repo.overviewGoBench},
			} {
				t.Run(impl.name, func(t *testing.T) {
					overview, errOverview := impl.call(ctx, q)
					if errOverview != nil {
						t.Fatal(errOverview)
					}
					got := make([]bucket, 0, len(overview.Trend))
					var count int64
					for _, point := range overview.Trend {
						got = append(got, bucket{point.BucketStart.Format(time.RFC3339Nano), point.BucketEnd.Add(time.Nanosecond).Format(time.RFC3339Nano), point.RequestCount})
						count += point.RequestCount
					}
					if count != overview.Totals.RequestCount || !reflect.DeepEqual(got, test.want) {
						t.Errorf("buckets = %v (count %d, total %d), want %v", got, count, overview.Totals.RequestCount, test.want)
					}
				})
			}
		})
	}
}
