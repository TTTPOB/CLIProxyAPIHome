package management

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPIHome/internal/cluster"
)

func (h *Handler) GetUsageAccountTrends(c *gin.Context) {
	query, errParse := parseUsageAccountTrendsHTTPQuery(c)
	if errParse != nil {
		respondUsageHTTPError(c, errParse)
		return
	}
	ctx, cancel := h.requestContext(c)
	defer cancel()
	release, errAcquire := h.acquireHeavyStatisticsSlot(ctx, c)
	if errAcquire != nil {
		respondError(c, http.StatusInternalServerError, "usage_account_trends_load_failed", errAcquire)
		return
	}
	trends, errTrends := h.repo.UsageObservabilityAccountTrends(ctx, query)
	release()
	switch {
	case errors.Is(errTrends, cluster.ErrUsageObservabilityTooManyTrendBuckets):
		respondUsageHTTPError(c, newUsageHTTPError("invalid_interval_range", "interval produces more than %d buckets; select a shorter range or coarser interval", cluster.UsageObservabilityMaxTrendBuckets))
	case errors.Is(errTrends, cluster.ErrUsageAccountTrendTooManyCells):
		respondUsageHTTPError(c, newUsageHTTPError("usage_account_trends_too_many_cells", "%v", errTrends))
	case errTrends != nil:
		// Driver errors can include values from the scanned row.
		respondError(c, http.StatusInternalServerError, "usage_account_trends_load_failed", nil)
	default:
		c.JSON(http.StatusOK, trends)
	}
}

func parseUsageAccountTrendsHTTPQuery(c *gin.Context) (cluster.UsageAccountTrendsQuery, *usageHTTPError) {
	query := cluster.UsageAccountTrendsQuery{}
	_, timezone, errTimezone := parseUsageTimezone(c.Query("timezone"))
	if errTimezone != nil {
		return query, errTimezone
	}
	interval, errInterval := parseUsageInterval(c.Query("interval"))
	if errInterval != nil {
		return query, errInterval
	}
	from, errFrom := time.Parse(time.RFC3339Nano, strings.TrimSpace(c.Query("from")))
	to, errTo := time.Parse(time.RFC3339Nano, strings.TrimSpace(c.Query("to")))
	if errFrom != nil || errTo != nil || from.IsZero() || to.IsZero() {
		return query, newUsageHTTPError("invalid_time_range", "from and to must be RFC3339 timestamps")
	}
	if !to.After(from) {
		return query, newUsageHTTPError("invalid_time_range", "from must be before to")
	}
	return cluster.UsageAccountTrendsQuery{From: from, To: to, Timezone: timezone, Interval: interval}, nil
}
