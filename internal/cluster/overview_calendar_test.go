package cluster

import (
	"slices"
	"testing"
	"time"
)

func TestUsageObservabilityOverviewCalendarBoundaries(t *testing.T) {
	t.Parallel()

	type bucket struct {
		start, next string
		count       int64
	}
	for _, test := range []struct {
		name, interval, zone string
		from, to             string
		rows                 []string
		want                 []bucket
	}{
		{
			name: "skipped midnight starts at the first valid instant", interval: "day", zone: "America/Santiago",
			from: "2025-09-07T03:30:00Z", to: "2025-09-07T05:30:00Z",
			rows: []string{"2025-09-07T03:45:00Z", "2025-09-07T04:45:00Z"},
			want: []bucket{
				{"2025-09-06T04:00:00Z", "2025-09-07T04:00:00Z", 1},
				{"2025-09-07T04:00:00Z", "2025-09-08T03:00:00Z", 1},
			},
		},
		{
			zone: "Asia/Kolkata", name: "hour crosses a local boundary", interval: "hour",
			from: "2026-06-14T12:29:00Z", to: "2026-06-14T14:30:00Z",
			rows: []string{"2026-06-14T12:29:00Z", "2026-06-14T12:30:00Z", "2026-06-14T14:30:00Z"},
			want: []bucket{
				{"2026-06-14T11:30:00Z", "2026-06-14T12:30:00Z", 1},
				{"2026-06-14T12:30:00Z", "2026-06-14T13:30:00Z", 1},
				{"2026-06-14T13:30:00Z", "2026-06-14T14:30:00Z", 0},
			},
		},
		{
			zone: "Asia/Kolkata", name: "week starts on local Monday with implicit end", interval: "week",
			from: "2026-06-14T18:29:00Z",
			rows: []string{"2026-06-14T18:29:00Z", "2026-06-14T18:30:00Z"},
			want: []bucket{
				{"2026-06-07T18:30:00Z", "2026-06-14T18:30:00Z", 1},
				{"2026-06-14T18:30:00Z", "2026-06-21T18:30:00Z", 1},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo, db := newOverviewTestRepository(t)
			stamp := func(value string) time.Time {
				t.Helper()
				result, errParse := time.Parse(time.RFC3339, value)
				if errParse != nil {
					t.Fatal(errParse)
				}
				return result
			}
			rows := make([]UsageRecord, 0, len(test.rows))
			for _, value := range test.rows {
				at := stamp(value)
				rows = append(rows, UsageRecord{Timestamp: at, CreatedAt: at, PayloadJSON: JSONB(`{}`)})
			}
			if errCreate := db.Create(&rows).Error; errCreate != nil {
				t.Fatal(errCreate)
			}
			from := stamp(test.from)
			query := UsageObservabilityOverviewQuery{From: &from, Timezone: test.zone, Interval: test.interval}
			if test.to != "" {
				to := stamp(test.to)
				query.To = &to
			}
			overview, errOverview := repo.UsageObservabilityOverview(t.Context(), query)
			if errOverview != nil {
				t.Fatal(errOverview)
			}
			got := make([]bucket, 0, len(overview.Trend))
			for _, point := range overview.Trend {
				got = append(got, bucket{point.BucketStart.Format(time.RFC3339Nano), point.BucketEnd.Add(time.Nanosecond).Format(time.RFC3339Nano), point.RequestCount})
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("buckets = %v, want %v", got, test.want)
			}
			if overview.Totals.RequestCount != 2 {
				t.Errorf("total requests = %d, want 2", overview.Totals.RequestCount)
			}
		})
	}
}
