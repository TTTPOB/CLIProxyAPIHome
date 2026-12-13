package cluster

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const (
	goOverviewUser = iota
	goOverviewKey
	goOverviewCredential
	goOverviewProvider
	goOverviewModel
	goOverviewEndpoint
	goOverviewError
	goOverviewGroupCount
)

var goOverviewGroups = [goOverviewGroupCount]string{"user", "client_key", "credential", "provider", "model", "endpoint", "status_code"}

// overviewGoBench streams one SQLite query, without materializing usage records.
func (r *Repository) overviewGoBench(ctx context.Context, query UsageObservabilityOverviewQuery) (UsageObservabilityOverview, error) {
	db, errDB := r.observabilityDatabase()
	if errDB != nil {
		return UsageObservabilityOverview{}, errDB
	}
	var overview usageOverviewFunc = usageOverviewStreaming
	return overview(db.WithContext(contextOrBackground(ctx)), query)
}

func usageOverviewStreaming(db *gorm.DB, query UsageObservabilityOverviewQuery) (UsageObservabilityOverview, error) {
	if db.Dialector.Name() != "sqlite" {
		return UsageObservabilityOverview{}, fmt.Errorf("overviewGoBench requires SQLite")
	}
	recordQuery := usageObservabilityOverviewRecordQuery(query)
	location := usageObservabilityLocation(query.Timezone)
	trends, errTrends := newGoOverviewTrends(query, location)
	if errTrends != nil {
		return UsageObservabilityOverview{}, errTrends
	}
	const liveWindowSeconds = 300
	cutoff := time.Now().UTC().Add(-liveWindowSeconds * time.Second)
	scope := usageObservabilityRecordScope(db.Table("usage"), recordQuery)
	rows, errRows := scope.Select(goOverviewSelect(), cutoff).Rows()
	if errRows != nil {
		return UsageObservabilityOverview{}, errRows
	}
	defer func() {
		if errClose := rows.Close(); errClose != nil {
			logrus.WithError(errClose).Warn("close streaming overview rows")
		}
	}()

	var groups [goOverviewGroupCount]map[string]*goOverviewGroup
	for i := range groups {
		groups[i] = make(map[string]*goOverviewGroup)
	}
	var scanned goOverviewRow
	dest := scanned.scanDest()
	var total goOverviewAccumulator
	var live goOverviewAccumulator
	var bounds usageObservabilityOverviewBounds
	var ttftSum float64
	var ttftCount int64
	var missingUsers, missingKeys, missingCredentials, missingModels bool
	for rows.Next() {
		if errScan := rows.Scan(dest...); errScan != nil {
			return UsageObservabilityOverview{}, errScan
		}
		credential := groups[goOverviewCredential]
		credentialGroup := goOverviewAddGroup(credential, scanned.credentialID, scanned.credentialLabel, &scanned)
		credentialGroup.metadataAuth(&scanned)
		missingCredentials = missingCredentials || !scanned.hasCredential
		credentialGroup.known = credentialGroup.known || scanned.hasCredential
		if !bounds.MinTimestamp.Valid || scanned.timestamp < bounds.MinTimestamp.String {
			bounds.MinTimestamp = sql.NullString{String: scanned.timestamp, Valid: true}
		}
		if !bounds.MaxTimestamp.Valid || scanned.timestamp > bounds.MaxTimestamp.String {
			bounds.MaxTimestamp = sql.NullString{String: scanned.timestamp, Valid: true}
		}
		total.add(&scanned)
		if scanned.ttft > 0 {
			ttftSum += float64(scanned.ttft)
			ttftCount++
		}
		if scanned.live {
			live.count++
			live.failed += scanned.failureCount()
			live.tokens[goOverviewAccountingTotal] += scanned.tokens[goOverviewAccountingTotal]
			live.latency.add(scanned.latency)
		}
		trends.add(&scanned)

		user := goOverviewAddGroup(groups[goOverviewUser], scanned.userID, scanned.userLabel, &scanned)
		user.metadataUser(&scanned)
		key := goOverviewAddGroup(groups[goOverviewKey], scanned.keyID, scanned.keyLabel, &scanned)
		key.metadataKey(&scanned)
		goOverviewAddGroup(groups[goOverviewProvider], scanned.provider, scanned.provider, &scanned)
		model := goOverviewAddGroup(groups[goOverviewModel], scanned.model, scanned.model, &scanned)
		model.metadata.MetadataProvider = max(model.metadata.MetadataProvider, scanned.rawProvider)
		goOverviewAddGroup(groups[goOverviewEndpoint], scanned.endpoint, scanned.endpoint, &scanned)
		if scanned.failed {
			goOverviewAddGroup(groups[goOverviewError], scanned.status, scanned.status, &scanned).metadata.MetadataStatus = "failed"
		}
		missingUsers = missingUsers || !scanned.user.Valid
		missingKeys = missingKeys || !scanned.key.Valid
		missingModels = missingModels || !scanned.hasModel
		model.known = model.known || scanned.hasModel
	}
	if errRows = rows.Err(); errRows != nil {
		return UsageObservabilityOverview{}, errRows
	}
	interval, errInterval := usageObservabilityOverviewIntervalForBounds(query.Interval, location, query.From, query.To, bounds)
	if errInterval != nil {
		return UsageObservabilityOverview{}, errInterval
	}
	trend, errTrend := trends.finish(interval, recordQuery, bounds)
	if errTrend != nil {
		return UsageObservabilityOverview{}, errTrend
	}

	totalsRow := total.totalsRow()
	totalsRow.AvgTTFTMS = goOverviewAverage(ttftSum, ttftCount)
	totalsRow.ActiveUserCount = goOverviewDistinct(groups[goOverviewUser], missingUsers)
	totalsRow.ActiveClientKeyCount = goOverviewDistinct(groups[goOverviewKey], missingKeys)
	totalsRow.ActiveCredentialCount = goOverviewDistinct(groups[goOverviewCredential], missingCredentials)
	totalsRow.ActiveModelCount = goOverviewDistinct(groups[goOverviewModel], missingModels)
	totals := usageObservabilityTotalsFromRow(&totalsRow)
	totals.P50LatencyMS = goOverviewFloatPtr(total.latency.percentile(50))
	totals.P95LatencyMS = goOverviewFloatPtr(total.latency.percentile(95))
	liveSummary := UsageObservabilityLiveSummary{
		WindowSeconds: liveWindowSeconds,
		RPM:           float64(live.count) / (float64(liveWindowSeconds) / 60),
		TPM:           float64(live.tokens[goOverviewAccountingTotal]) / (float64(liveWindowSeconds) / 60),
		P50LatencyMS:  goOverviewFloatPtr(live.latency.percentile(50)),
		P95LatencyMS:  goOverviewFloatPtr(live.latency.percentile(95)),
	}
	if live.count > 0 {
		liveSummary.ErrorRate = float64(live.failed) / float64(live.count)
		liveSummary.SuccessRate = float64(live.count-live.failed) / float64(live.count)
	}
	return UsageObservabilityOverview{
		Range: UsageObservabilityOverviewRange{
			From:     usageObservabilityRangeTimeFromBounds(query.From, bounds, true),
			To:       usageObservabilityRangeTimeFromBounds(query.To, bounds, false),
			Timezone: firstNonEmptyUsageObservabilityString(query.Timezone, "UTC"),
			Interval: interval,
		},
		Live:            liveSummary,
		Totals:          totals,
		Trend:           trend,
		Activity:        usageObservabilityActivity(trend),
		CostBreakdown:   []UsageObservabilityCostBreakdownItem{},
		ModelEfficiency: goOverviewRanking(groups[goOverviewModel], goOverviewModel, true),
		Top: UsageObservabilityTopGroups{
			Users:       goOverviewRanking(groups[goOverviewUser], goOverviewUser, false),
			ClientKeys:  goOverviewRanking(groups[goOverviewKey], goOverviewKey, false),
			Credentials: goOverviewRanking(groups[goOverviewCredential], goOverviewCredential, false),
			Providers:   goOverviewRanking(groups[goOverviewProvider], goOverviewProvider, false),
			Models:      goOverviewRanking(groups[goOverviewModel], goOverviewModel, false),
			Endpoints:   goOverviewRanking(groups[goOverviewEndpoint], goOverviewEndpoint, false),
			Errors:      goOverviewRanking(groups[goOverviewError], goOverviewError, false),
		},
	}, nil
}

func goOverviewDistinct(groups map[string]*goOverviewGroup, hasMissing bool) int64 {
	n := len(groups)
	if missing := groups["unknown"]; hasMissing && missing != nil && !missing.known {
		n--
	}
	return int64(n)
}

// Reuse the production SQL's row-level identities, token normalization and
// effective status code; only grouping, ranking and percentiles move into Go.
func goOverviewSelect() string {
	const usageTable = `"usage"`
	userID, userLabel := usageObservabilityAggregateSQLIdentity("user")
	keyID, keyLabel := usageObservabilityAggregateSQLIdentity("client_key")
	credentialID, credentialLabel := usageObservabilityAggregateSQLIdentity("credential")
	provider, _ := usageObservabilityAggregateSQLIdentity("provider")
	model, _ := usageObservabilityAggregateSQLIdentity("model")
	endpoint, _ := usageObservabilityAggregateSQLIdentity("endpoint")
	status, _ := usageObservabilityAggregateSQLIdentity("status_code")
	return strings.Join([]string{
		`CAST("usage"."timestamp" AS TEXT)`, `CAST(strftime('%s', "usage"."timestamp") AS INTEGER)`,
		`"usage"."timestamp" >= ?`, `"usage"."failed"`, `"usage"."latency_ms"`, `"usage"."ttft_ms"`,
		`"billing_charge"."amount"`, `"usage"."token_accounting_quality"`,
		usageObservabilitySQLDisplayTokens(usageTable, "input_tokens"),
		usageObservabilitySQLDisplayTokens(usageTable, "output_tokens"),
		`"usage"."reasoning_tokens"`, `"usage"."cached_tokens"`,
		usageObservabilitySQLCacheReadTokens(usageTable), `"usage"."cache_creation_tokens"`, `"usage"."total_tokens"`,
		usageObservabilitySQLAccountingTotalTokens(usageTable), `"usage"."accounting_input_tokens"`,
		`"usage"."uncached_input_tokens"`, `"usage"."accounting_cache_read_tokens"`, `"usage"."accounting_cache_write_tokens"`,
		`"usage"."accounting_output_tokens"`, `"usage"."non_reasoning_output_tokens"`, `"usage"."accounting_reasoning_tokens"`,
		`"usage"."unclassified_tokens"`, usageObservabilitySQLCacheRateTokens(usageTable),
		userID, userLabel, keyID, keyLabel, credentialID, credentialLabel, provider, model, endpoint, status,
		`COALESCE("billing_charge"."user_id", "api_key"."user_id")`, `COALESCE("user"."username", '')`,
		`COALESCE("billing_charge"."api_key_id", "api_key"."id")`,
		`COALESCE("billing_charge"."api_key_label", CASE WHEN "api_key"."id" IS NULL THEN '' ELSE 'api-key-' || CAST("api_key"."id" AS TEXT) END)`,
		`COALESCE("billing_charge"."api_key_masked", '')`,
		`COALESCE("usage"."auth_type", '')`, `COALESCE(` + usageObservabilitySQLAuthIndex() + `, '')`,
		`COALESCE(` + usageObservabilitySQLAuthProvider() + `, '')`, `COALESCE(` + usageObservabilitySQLAuthUUID() + `, '')`,
		`COALESCE(` + usageObservabilitySQLAuthNextRetryAfter() + `, '')`, `COALESCE(` + usageObservabilitySQLAuthStatus() + `, '')`,
		`CASE WHEN ` + usageObservabilitySQLAuthDisabled() + ` THEN 1 ELSE 0 END`,
		`CASE WHEN ` + usageObservabilitySQLAuthUnavailable() + ` THEN 1 ELSE 0 END`,
		`COALESCE("usage"."provider", '')`, usageObservabilitySQLCredentialID() + ` IS NOT NULL`,
		`NULLIF("usage"."model", '') IS NOT NULL`,
	}, ", ")
}

const (
	goOverviewInput = iota
	goOverviewOutput
	goOverviewReasoning
	goOverviewCached
	goOverviewCacheRead
	goOverviewCacheCreation
	goOverviewTotal
	goOverviewAccountingTotal
	goOverviewAccountingInput
	goOverviewUncachedInput
	goOverviewAccountingCacheRead
	goOverviewAccountingCacheWrite
	goOverviewAccountingOutput
	goOverviewNonReasoningOutput
	goOverviewAccountingReasoning
	goOverviewUnclassified
	goOverviewCacheRate
	goOverviewTokenFields
)

type goOverviewRow struct {
	latency, ttft                                                      int64
	timestamp                                                          string
	epoch                                                              sql.NullInt64
	live, failed                                                       bool
	amount                                                             sql.NullFloat64
	quality                                                            string
	tokens                                                             [goOverviewTokenFields]int64
	userID, userLabel, keyID, keyLabel, credentialID, credentialLabel  string
	provider, model, endpoint, status                                  string
	user, key                                                          sql.NullInt64
	username, keyMetadataLabel, keyMasked                              string
	authType, authIndex, authProvider, authUUID, authRetry, authStatus string
	authDisabled, authUnavailable                                      int64
	rawProvider                                                        string
	hasCredential, hasModel                                            bool
}

func (r *goOverviewRow) scanDest() []any {
	dest := []any{&r.timestamp, &r.epoch, &r.live, &r.failed, &r.latency, &r.ttft, &r.amount, &r.quality}
	for i := range r.tokens {
		dest = append(dest, &r.tokens[i])
	}
	return append(dest, &r.userID, &r.userLabel, &r.keyID, &r.keyLabel, &r.credentialID, &r.credentialLabel,
		&r.provider, &r.model, &r.endpoint, &r.status, &r.user, &r.username, &r.key, &r.keyMetadataLabel,
		&r.keyMasked, &r.authType, &r.authIndex, &r.authProvider, &r.authUUID, &r.authRetry, &r.authStatus,
		&r.authDisabled, &r.authUnavailable, &r.rawProvider, &r.hasCredential, &r.hasModel)
}

func (r *goOverviewRow) failureCount() int64 {
	if r.failed {
		return 1
	}
	return 0
}

// Store ordinary latency values in four bytes. Values larger than uint32 still
// participate in the exact percentile but always rank after the ordinary values.
type goOverviewLatencies struct {
	normal []uint32
	large  []int64
	sorted bool
}

func (l *goOverviewLatencies) add(value int64) {
	switch {
	case value < 0:
	case value <= math.MaxUint32:
		l.normal = append(l.normal, uint32(value))
	default:
		l.large = append(l.large, value)
	}
}

func (l *goOverviewLatencies) percentile(p int) sql.NullFloat64 {
	count := len(l.normal) + len(l.large)
	if count == 0 {
		return sql.NullFloat64{}
	}
	if !l.sorted {
		slices.Sort(l.normal)
		slices.Sort(l.large)
		l.sorted = true
	}
	rank := (p*count+99)/100 - 1
	if rank < len(l.normal) {
		return sql.NullFloat64{Float64: float64(l.normal[rank]), Valid: true}
	}
	return sql.NullFloat64{Float64: float64(l.large[rank-len(l.normal)]), Valid: true}
}

type goOverviewAccumulator struct {
	count, failed    int64
	tokens           [goOverviewTokenFields]int64
	quality          uint8
	amount           sql.NullFloat64
	amountCorrection float64
	amountUnits      int64
	amountUnscaled   bool
	latencySum       float64
	latency          goOverviewLatencies
}

func (a *goOverviewAccumulator) add(r *goOverviewRow) {
	a.count++
	a.failed += r.failureCount()
	for i, n := range r.tokens {
		a.tokens[i] += n
	}
	if r.quality == "inconsistent" {
		a.quality = 2
	} else if r.quality == "unclassified" && r.tokens[goOverviewUnclassified] > 0 && a.quality == 0 {
		a.quality = 1
	}
	if r.amount.Valid {
		old, value := a.amount.Float64, r.amount.Float64
		// Sum booked amounts in ledger units rather than adding rounded binary
		// floats. Keep the compensated sum for values outside the ledger scale.
		if !a.amountUnscaled {
			units := math.Round(value * billingAmountScale)
			if units >= -goOverviewMaxExactAmountUnits && units <= goOverviewMaxExactAmountUnits && billingRoundAmount(value) == value {
				a.amountUnits += int64(units)
				a.amountUnscaled = a.amountUnits < -goOverviewMaxExactAmountUnits || a.amountUnits > goOverviewMaxExactAmountUnits
			} else {
				a.amountUnscaled = true
			}
		}
		next := old + value
		if math.Abs(old) >= math.Abs(value) {
			a.amountCorrection += (old - next) + value
		} else {
			a.amountCorrection += (value - next) + old
		}
		a.amount = sql.NullFloat64{Float64: next, Valid: true}
	}
	if r.latency >= 0 {
		a.latencySum += float64(r.latency)
		a.latency.add(r.latency)
	}
}

// Within this bound, converting the ledger units to float64 before the final
// division is exact; adding two such unit counts also cannot overflow int64.
const goOverviewMaxExactAmountUnits = 1 << 53

func (a *goOverviewAccumulator) totalAmount() sql.NullFloat64 {
	amount := a.amount
	if !a.amountUnscaled {
		amount.Float64 = float64(a.amountUnits) / billingAmountScale
	} else if !math.IsNaN(a.amountCorrection) {
		amount.Float64 += a.amountCorrection
	}
	return amount
}

func (a *goOverviewAccumulator) averageLatency() sql.NullFloat64 {
	return goOverviewAverage(a.latencySum, int64(len(a.latency.normal)+len(a.latency.large)))
}

func goOverviewAverage(sum float64, count int64) sql.NullFloat64 {
	if count == 0 {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: sum / float64(count), Valid: true}
}

func goOverviewFloatPtr(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	return &n.Float64
}

func (a *goOverviewAccumulator) tokenQuality() string {
	return [...]string{"complete", "unclassified", "inconsistent"}[a.quality]
}

func (a *goOverviewAccumulator) totalsRow() usageObservabilityTotalsRow {
	i := func(n int64) sql.NullInt64 { return sql.NullInt64{Int64: n, Valid: true} }
	t := &a.tokens
	return usageObservabilityTotalsRow{
		RequestCount: a.count, SuccessCount: i(a.count - a.failed), FailedCount: i(a.failed),
		InputTokens: i(t[goOverviewInput]), OutputTokens: i(t[goOverviewOutput]), ReasoningTokens: i(t[goOverviewReasoning]),
		CachedTokens: i(t[goOverviewCached]), CacheReadTokens: i(t[goOverviewCacheRead]), CacheCreationTokens: i(t[goOverviewCacheCreation]),
		TotalTokens: i(t[goOverviewTotal]), TokenAccountingQuality: a.tokenQuality(),
		AccountingTotalTokens: i(t[goOverviewAccountingTotal]), AccountingInputTokens: i(t[goOverviewAccountingInput]),
		UncachedInputTokens: i(t[goOverviewUncachedInput]), AccountingCacheReadTokens: i(t[goOverviewAccountingCacheRead]),
		AccountingCacheWriteTokens: i(t[goOverviewAccountingCacheWrite]), AccountingOutputTokens: i(t[goOverviewAccountingOutput]),
		NonReasoningOutputTokens: i(t[goOverviewNonReasoningOutput]), AccountingReasoningTokens: i(t[goOverviewAccountingReasoning]),
		UnclassifiedTokens: i(t[goOverviewUnclassified]), TotalAmount: a.totalAmount(), AvgLatencyMS: a.averageLatency(),
	}
}

type goOverviewGroup struct {
	goOverviewAccumulator
	metadata usageObservabilityAggregateRow
	known    bool
}

func goOverviewAddGroup(groups map[string]*goOverviewGroup, id, label string, row *goOverviewRow) *goOverviewGroup {
	group := groups[id]
	if group == nil {
		group = &goOverviewGroup{metadata: usageObservabilityAggregateRow{AggregateID: id}}
		groups[id] = group
	}
	group.add(row)
	group.metadata.AggregateLabel = max(group.metadata.AggregateLabel, label)
	group.metadata.LastUsedAt = max(group.metadata.LastUsedAt, row.timestamp)
	return group
}

func goOverviewMaxID(a, b sql.NullInt64) sql.NullInt64 {
	if b.Valid && (!a.Valid || b.Int64 > a.Int64) {
		return b
	}
	return a
}

func (g *goOverviewGroup) metadataUser(r *goOverviewRow) {
	g.metadata.MetadataUserID = goOverviewMaxID(g.metadata.MetadataUserID, r.user)
	g.metadata.MetadataUsername = max(g.metadata.MetadataUsername, r.username)
}

func (g *goOverviewGroup) metadataKey(r *goOverviewRow) {
	g.metadata.MetadataUserID = goOverviewMaxID(g.metadata.MetadataUserID, r.user)
	g.metadata.MetadataAPIKeyID = goOverviewMaxID(g.metadata.MetadataAPIKeyID, r.key)
	g.metadata.MetadataAPIKeyLabel = max(g.metadata.MetadataAPIKeyLabel, r.keyMetadataLabel)
	g.metadata.MetadataAPIKeyMasked = max(g.metadata.MetadataAPIKeyMasked, r.keyMasked)
}

func (g *goOverviewGroup) metadataAuth(r *goOverviewRow) {
	m := &g.metadata
	if r.hasCredential {
		m.MetadataCredentialID = max(m.MetadataCredentialID, r.credentialID)
	}
	m.MetadataCredentialType = max(m.MetadataCredentialType, r.authType)
	m.MetadataAuthIndex = max(m.MetadataAuthIndex, r.authIndex)
	m.MetadataCredentialProvider = max(m.MetadataCredentialProvider, r.authProvider)
	m.MetadataAuthUUID = max(m.MetadataAuthUUID, r.authUUID)
	m.MetadataAuthNextRetryAt = max(m.MetadataAuthNextRetryAt, r.authRetry)
	m.MetadataAuthStatus = max(m.MetadataAuthStatus, r.authStatus)
	m.MetadataAuthDisabled = max(m.MetadataAuthDisabled, r.authDisabled)
	m.MetadataAuthUnavailable = max(m.MetadataAuthUnavailable, r.authUnavailable)
	m.MetadataProvider = max(m.MetadataProvider, r.rawProvider)
	m.MetadataStatus = max(m.MetadataStatus, usageObservabilityRecordStatus(r.failed))
}

func (g *goOverviewGroup) item(groupBy string) UsageObservabilityAggregateItem {
	t := &g.tokens
	r := g.metadata
	r.RequestCount, r.SuccessCount, r.FailedCount = g.count, g.count-g.failed, g.failed
	r.InputTokens, r.OutputTokens, r.ReasoningTokens = t[goOverviewInput], t[goOverviewOutput], t[goOverviewReasoning]
	r.CachedTokens, r.CacheReadTokens, r.CacheCreationTokens = t[goOverviewCached], t[goOverviewCacheRead], t[goOverviewCacheCreation]
	r.TotalTokens, r.TokenAccountingQuality = t[goOverviewTotal], g.tokenQuality()
	r.AccountingTotalTokens, r.AccountingInputTokens, r.UncachedInputTokens = t[goOverviewAccountingTotal], t[goOverviewAccountingInput], t[goOverviewUncachedInput]
	r.AccountingCacheReadTokens, r.AccountingCacheWriteTokens = t[goOverviewAccountingCacheRead], t[goOverviewAccountingCacheWrite]
	r.AccountingOutputTokens, r.NonReasoningOutputTokens = t[goOverviewAccountingOutput], t[goOverviewNonReasoningOutput]
	r.AccountingReasoningTokens, r.UnclassifiedTokens = t[goOverviewAccountingReasoning], t[goOverviewUnclassified]
	r.CacheRateTotalTokens, r.CacheRateTokens = r.AccountingTotalTokens, t[goOverviewCacheRate]
	r.TotalAmount, r.AvgLatencyMS = g.totalAmount(), g.averageLatency()
	r.P95LatencyMS = g.latency.percentile(95)
	return usageObservabilityAggregateItemFromRow(&r, groupBy)
}

func goOverviewRanking(groups map[string]*goOverviewGroup, kind int, byTokens bool) []UsageObservabilityAggregateItem {
	metric := func(g *goOverviewGroup) int64 {
		if byTokens {
			return g.tokens[goOverviewAccountingTotal]
		}
		return g.count // Error groups contain failed requests only.
	}
	compare := func(a, b *goOverviewGroup) int {
		if c := cmp.Compare(metric(b), metric(a)); c != 0 {
			return c
		}
		if c := cmp.Compare(b.metadata.LastUsedAt, a.metadata.LastUsedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.metadata.AggregateLabel, b.metadata.AggregateLabel); c != 0 {
			return c
		}
		return cmp.Compare(a.metadata.AggregateID, b.metadata.AggregateID)
	}
	const limit = 10
	var top []*goOverviewGroup
	for _, group := range groups {
		index, _ := slices.BinarySearchFunc(top, group, compare)
		if index < limit {
			if len(top) == limit {
				top = top[:limit-1]
			}
			top = slices.Insert(top, index, group)
		}
	}
	items := make([]UsageObservabilityAggregateItem, 0, len(top))
	for _, group := range top {
		items = append(items, group.item(goOverviewGroups[kind]))
	}
	return items
}
