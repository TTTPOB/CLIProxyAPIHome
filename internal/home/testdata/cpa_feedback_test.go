package pluginhost

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/redisqueue"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Run in CPA's pluginhost package in a disposable module copy.
func TestHomeQuotaWire(t *testing.T) {
	redisqueue.SetEnabled(true)
	redisqueue.SetUsageStatisticsEnabled(true)
	events, unsubscribe := redisqueue.SubscribeUsage()
	defer unsubscribe()
	const message = "Responses upstream rejected request"
	for _, tc := range []struct {
		name, code     string
		scoped, stream bool
		retry, status  int
	}{
		{"reference HTTP 429", "responses_bridge", false, false, 0, 429},
		{"temporary HTTP 429", pluginabi.ErrorCodeTransientRateLimit, false, false, 30, 429},
		{"quota HTTP 429", pluginabi.ErrorCodeCredentialQuota, false, false, 3600, 429},
		{"scoped HTTP 429", "custom", true, false, 3600, 429},
		{"HTTP 200 then SSE failure frame", "", false, true, 0, 200},
		{"HTTP 200 then structured quota close", pluginabi.ErrorCodeCredentialQuota, false, true, 3600, 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			reporter := helps.NewUsageReporter(ctx, "fixture", "model-a", &auth.Auth{ID: "fixture-id", Index: "fixture-index", Provider: "fixture"})
			detail := &pluginabi.Error{Code: tc.code, HTTPStatus: 429, Message: message, CredentialScoped: tc.scoped, RetryAfterSeconds: tc.retry}
			if tc.stream {
				in := make(chan pluginapi.ExecutorStreamChunk, 2)
				in <- pluginapi.ExecutorStreamChunk{Payload: []byte("data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"insufficient_quota\"}}}\n\n")}
				if tc.code != "" {
					in <- pluginapi.ExecutorStreamChunk{Err: rpcStreamError("", detail)}
				}
				close(in)
				for range (&executorAdapter{}).observeAndTranslateExecutorStream(ctx, preparedExecutorCall{outputFormat: "openai-response"}, in, reporter, nil) {
				}
			} else {
				// Same rpcError fields as the non-stream envelope decoder in rpc_client.go.
				reporter.PublishFailure(ctx, rpcError{Code: detail.Code, message: detail.Message, statusCode: detail.HTTPStatus, credentialScoped: detail.CredentialScoped, retryAfterSeconds: detail.RetryAfterSeconds})
			}
			timeout := time.After(5 * time.Second)
			for {
				select {
				case raw := <-events:
					var got struct {
						Failed bool
						Fail   json.RawMessage
						Model  string
					}
					if err := json.Unmarshal(raw, &got); err != nil {
						t.Fatal(err)
					}
					if got.Model == "" {
						continue
					}
					want := `{"status_code":429,"body":"Responses upstream rejected request"}`
					if tc.status == 200 {
						want = `{"status_code":200,"body":""}`
					}
					t.Logf("failed=%t fail=%s", got.Failed, got.Fail)
					if got.Model != "model-a" || got.Failed != (tc.status == 429) || string(got.Fail) != want {
						t.Fatal("CPA feedback changed; reassess the Home contract")
					}
					return
				case <-timeout:
					t.Fatal("missing CPA usage")
				}
			}
		})
	}
}
