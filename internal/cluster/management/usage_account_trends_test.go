package management

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPIHome/internal/cluster"
)

func TestGetUsageAccountTrends(t *testing.T) {
	handler, closeRepo := newUsageObservabilityTestHandler(t)
	defer closeRepo()
	seedUsageObservabilityManagementRecord(t, handler)

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	const path = "/v8/management/usage/account-trends"
	engine.GET(path, handler.GetUsageAccountTrends)
	request := func(query string) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path+query, nil))
		return response
	}

	const query = "?from=2026-06-10T00:00:00Z&to=2026-06-10T03:00:00Z&timezone=Asia%2FShanghai"
	response := request(query)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body)
	}
	var result cluster.UsageAccountTrends
	if errDecode := json.Unmarshal(response.Body.Bytes(), &result); errDecode != nil {
		t.Fatal(errDecode)
	}
	if result.Interval != "hour" || result.Timezone != "Asia/Shanghai" || len(result.Buckets) != 3 ||
		result.Buckets[1].Format(time.RFC3339) != "2026-06-10T01:00:00Z" || len(result.Cells) != 1 ||
		result.Cells[0].Bucket != 1 || result.Cells[0].Requests != 1 || result.Cells[0].Tokens != 150 {
		t.Fatalf("result = %+v", result)
	}

	empty := request("?from=2026-06-10T02:00:00Z&to=2026-06-10T03:00:00Z&interval=hour")
	if empty.Code != http.StatusOK || !strings.Contains(empty.Body.String(), `"cells":[]`) ||
		!strings.Contains(empty.Body.String(), `"buckets":["2026-06-10T02:00:00Z"]`) {
		t.Fatalf("empty response status = %d, body = %s", empty.Code, empty.Body)
	}

	for _, item := range []struct{ query, code string }{
		{"", "invalid_time_range"},
		{"?from=2026-06-10&to=2026-06-11", "invalid_time_range"},
		{"?from=2026-06-10T01:00:00Z&to=2026-06-10T01:00:00Z", "invalid_time_range"},
		{"?from=2026-06-11T01:00:00Z&to=2026-06-10T01:00:00Z", "invalid_time_range"},
		{query + "&interval=month", "invalid_interval"},
		{"?timezone=Not%2FAZone", "invalid_timezone"},
		{"?from=2026-06-01T00:00:00Z&to=2026-06-09T00:00:00Z&interval=minute", "invalid_interval_range"},
	} {
		response := request(item.query)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"error":"`+item.code+`"`) {
			t.Fatalf("query %q: status = %d, body = %s, want 400 %s", item.query, response.Code, response.Body, item.code)
		}
	}
}
