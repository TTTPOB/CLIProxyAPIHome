package cluster

import (
	"cmp"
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
	sqliteOverviewUser = iota
	sqliteOverviewKey
	sqliteOverviewCredential
	sqliteOverviewProvider
	sqliteOverviewModel
	sqliteOverviewEndpoint
	sqliteOverviewError
	sqliteOverviewGroupCount
)

var sqliteOverviewGroups = [sqliteOverviewGroupCount]string{"user", "client_key", "credential", "provider", "model", "endpoint", "status_code"}

// Stream the filtered SQLite result once. Only aggregate state and exact
// latency samples are retained, not the underlying usage records.
func usageOverviewSQLite(db *gorm.DB, query UsageObservabilityOverviewQuery) (UsageObservabilityOverview, error) {
	recordQuery := usageObservabilityOverviewRecordQuery(query)
	location := usageObservabilityLocation(query.Timezone)
	trends, errTrends := newSQLiteOverviewTrends(query, location)
	if errTrends != nil {
		return UsageObservabilityOverview{}, errTrends
	}
	const liveWindowSeconds = 300
	cutoff := time.Now().UTC().Add(-liveWindowSeconds * time.Second)
	scope := usageObservabilityRecordScope(db.Table("usage"), recordQuery)
	rows, errRows := scope.Select(sqliteOverviewSelect(), cutoff).Rows()
	if errRows != nil {
		return UsageObservabilityOverview{}, errRows
	}
	defer func() {
		if errClose := rows.Close(); errClose != nil {
			logrus.WithError(errClose).Warn("close streaming overview rows")
		}
	}()

	var groups [sqliteOverviewGroupCount]map[string]*sqliteOverviewGroup
	for i := range groups {
		groups[i] = make(map[string]*sqliteOverviewGroup)
	}
	var scanned sqliteOverviewRow
	dest := scanned.scanDest()
	var total sqliteOverviewAccumulator
	var live sqliteOverviewAccumulator
	var bounds usageObservabilityOverviewBounds
	var ttftSum float64
	var ttftCount int64
	var missingUsers, missingKeys, missingCredentials, missingModels bool
	for rows.Next() {
		if errScan := rows.Scan(dest...); errScan != nil {
			return UsageObservabilityOverview{}, errScan
		}
		credential := groups[sqliteOverviewCredential]
		credentialGroup := sqliteOverviewAddGroup(credential, scanned.credentialID, scanned.credentialLabel, &scanned)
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
			live.add(&scanned)
		}
		trends.add(&scanned)

		user := sqliteOverviewAddGroup(groups[sqliteOverviewUser], scanned.userID, scanned.userLabel, &scanned)
		user.metadataUser(&scanned)
		key := sqliteOverviewAddGroup(groups[sqliteOverviewKey], scanned.keyID, scanned.keyLabel, &scanned)
		key.metadataKey(&scanned)
		sqliteOverviewAddGroup(groups[sqliteOverviewProvider], scanned.provider, scanned.provider, &scanned)
		model := sqliteOverviewAddGroup(groups[sqliteOverviewModel], scanned.model, scanned.model, &scanned)
		model.metadata.MetadataProvider = max(model.metadata.MetadataProvider, scanned.rawProvider)
		sqliteOverviewAddGroup(groups[sqliteOverviewEndpoint], scanned.endpoint, scanned.endpoint, &scanned)
		if scanned.failed {
			sqliteOverviewAddGroup(groups[sqliteOverviewError], scanned.status, scanned.status, &scanned).metadata.MetadataStatus = "failed"
		}
		if scanned.overflow {
			return UsageObservabilityOverview{}, fmt.Errorf("usage token sum: integer overflow")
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
	totalsRow.AvgTTFTMS = sqliteOverviewAverage(ttftSum, ttftCount)
	totalsRow.ActiveUserCount = sqliteOverviewDistinct(groups[sqliteOverviewUser], missingUsers)
	totalsRow.ActiveClientKeyCount = sqliteOverviewDistinct(groups[sqliteOverviewKey], missingKeys)
	totalsRow.ActiveCredentialCount = sqliteOverviewDistinct(groups[sqliteOverviewCredential], missingCredentials)
	totalsRow.ActiveModelCount = sqliteOverviewDistinct(groups[sqliteOverviewModel], missingModels)
	totals := usageObservabilityTotalsFromRow(&totalsRow)
	totals.P50LatencyMS = sqliteOverviewFloatPtr(total.latency.percentile(50))
	totals.P95LatencyMS = sqliteOverviewFloatPtr(total.latency.percentile(95))
	liveSummary := UsageObservabilityLiveSummary{
		WindowSeconds: liveWindowSeconds,
		RPM:           float64(live.count) / (float64(liveWindowSeconds) / 60),
		TPM:           float64(live.tokens[sqliteOverviewAccountingTotal]) / (float64(liveWindowSeconds) / 60),
		P50LatencyMS:  sqliteOverviewFloatPtr(live.latency.percentile(50)),
		P95LatencyMS:  sqliteOverviewFloatPtr(live.latency.percentile(95)),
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
		ModelEfficiency: sqliteOverviewRanking(groups[sqliteOverviewModel], sqliteOverviewModel, true),
		Top: UsageObservabilityTopGroups{
			Users:       sqliteOverviewRanking(groups[sqliteOverviewUser], sqliteOverviewUser, false),
			ClientKeys:  sqliteOverviewRanking(groups[sqliteOverviewKey], sqliteOverviewKey, false),
			Credentials: sqliteOverviewRanking(groups[sqliteOverviewCredential], sqliteOverviewCredential, false),
			Providers:   sqliteOverviewRanking(groups[sqliteOverviewProvider], sqliteOverviewProvider, false),
			Models:      sqliteOverviewRanking(groups[sqliteOverviewModel], sqliteOverviewModel, false),
			Endpoints:   sqliteOverviewRanking(groups[sqliteOverviewEndpoint], sqliteOverviewEndpoint, false),
			Errors:      sqliteOverviewRanking(groups[sqliteOverviewError], sqliteOverviewError, false),
		},
	}, nil
}

func sqliteOverviewDistinct(groups map[string]*sqliteOverviewGroup, hasMissing bool) int64 {
	n := len(groups)
	if missing := groups["unknown"]; hasMissing && missing != nil && !missing.known {
		n--
	}
	return int64(n)
}

// Reuse the production SQL's row-level identities, token normalization and
// effective status code; only grouping, ranking and percentiles move into Go.
func sqliteOverviewSelect() string {
	const usageTable = `"usage"`
	userID, userLabel := usageObservabilityAggregateSQLIdentity("user")
	keyID, keyLabel := usageObservabilityAggregateSQLIdentity("client_key")
	credentialID, credentialLabel := usageObservabilityAggregateSQLIdentity("credential")
	provider, _ := usageObservabilityAggregateSQLIdentity("provider")
	model, _ := usageObservabilityAggregateSQLIdentity("model")
	endpoint, _ := usageObservabilityAggregateSQLIdentity("endpoint")
	status, _ := usageObservabilityAggregateSQLIdentity("status_code")
	return strings.Join([]string{
		`CAST("usage"."timestamp" AS TEXT)`, `"usage"."timestamp"`,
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
	sqliteOverviewInput = iota
	sqliteOverviewOutput
	sqliteOverviewReasoning
	sqliteOverviewCached
	sqliteOverviewCacheRead
	sqliteOverviewCacheCreation
	sqliteOverviewTotal
	sqliteOverviewAccountingTotal
	sqliteOverviewAccountingInput
	sqliteOverviewUncachedInput
	sqliteOverviewAccountingCacheRead
	sqliteOverviewAccountingCacheWrite
	sqliteOverviewAccountingOutput
	sqliteOverviewNonReasoningOutput
	sqliteOverviewAccountingReasoning
	sqliteOverviewUnclassified
	sqliteOverviewCacheRate
	sqliteOverviewTokenFields
)

type sqliteOverviewRow struct {
	overflow                                                           bool
	latency, ttft                                                      int64
	timestamp                                                          string
	at                                                                 time.Time
	live, failed                                                       bool
	amount                                                             sql.NullFloat64
	quality                                                            string
	tokens                                                             [sqliteOverviewTokenFields]int64
	userID, userLabel, keyID, keyLabel, credentialID, credentialLabel  string
	provider, model, endpoint, status                                  string
	user, key                                                          sql.NullInt64
	username, keyMetadataLabel, keyMasked                              string
	authType, authIndex, authProvider, authUUID, authRetry, authStatus string
	authDisabled, authUnavailable                                      int64
	rawProvider                                                        string
	hasCredential, hasModel                                            bool
}

func (r *sqliteOverviewRow) scanDest() []any {
	dest := []any{&r.timestamp, &r.at, &r.live, &r.failed, &r.latency, &r.ttft, &r.amount, &r.quality}
	for i := range r.tokens {
		dest = append(dest, &r.tokens[i])
	}
	return append(dest, &r.userID, &r.userLabel, &r.keyID, &r.keyLabel, &r.credentialID, &r.credentialLabel,
		&r.provider, &r.model, &r.endpoint, &r.status, &r.user, &r.username, &r.key, &r.keyMetadataLabel,
		&r.keyMasked, &r.authType, &r.authIndex, &r.authProvider, &r.authUUID, &r.authRetry, &r.authStatus,
		&r.authDisabled, &r.authUnavailable, &r.rawProvider, &r.hasCredential, &r.hasModel)
}

func (r *sqliteOverviewRow) failureCount() int64 {
	if r.failed {
		return 1
	}
	return 0
}

// Store ordinary latency values in four bytes. Values larger than uint32 still
// participate in the exact percentile but always rank after the ordinary values.
type sqliteOverviewLatencies struct {
	normal []uint32
	large  []int64
	sorted bool
}

func (l *sqliteOverviewLatencies) add(value int64) {
	switch {
	case value < 0:
	case value <= math.MaxUint32:
		l.normal = append(l.normal, uint32(value))
	default:
		l.large = append(l.large, value)
	}
}

func (l *sqliteOverviewLatencies) percentile(p int) sql.NullFloat64 {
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

type sqliteOverviewAccumulator struct {
	count, failed    int64
	tokens           [sqliteOverviewTokenFields]int64
	quality          uint8
	amount           sql.NullFloat64
	amountCorrection float64
	amountUnits      int64
	amountUnscaled   bool
	latencySum       float64
	latency          sqliteOverviewLatencies
}

func (a *sqliteOverviewAccumulator) add(r *sqliteOverviewRow) {
	a.count++
	a.failed += r.failureCount()
	for i, n := range r.tokens {
		// Legacy counters can be signed, so even a subgroup may overflow
		// when the overall sum fits. Reject the entire row on any overflow.
		if (n > 0 && a.tokens[i] > math.MaxInt64-n) || (n < 0 && a.tokens[i] < math.MinInt64-n) {
			r.overflow = true
			return
		}
		a.tokens[i] += n
	}
	if r.quality == UsageTokenAccountingQualityInconsistent {
		a.quality = 2
	} else if r.quality == UsageTokenAccountingQualityUnclassified && r.tokens[sqliteOverviewUnclassified] > 0 && a.quality == 0 {
		a.quality = 1
	}
	if r.amount.Valid {
		old, value := a.amount.Float64, r.amount.Float64
		// Sum booked amounts in ledger units rather than adding rounded binary
		// floats. Keep the compensated sum for values outside the ledger scale.
		if !a.amountUnscaled {
			units := math.Round(value * billingAmountScale)
			if units >= -sqliteOverviewMaxExactAmountUnits && units <= sqliteOverviewMaxExactAmountUnits && billingRoundAmount(value) == value {
				a.amountUnits += int64(units)
				a.amountUnscaled = a.amountUnits < -sqliteOverviewMaxExactAmountUnits || a.amountUnits > sqliteOverviewMaxExactAmountUnits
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
const sqliteOverviewMaxExactAmountUnits = 1 << 53

func (a *sqliteOverviewAccumulator) totalAmount() sql.NullFloat64 {
	amount := a.amount
	if !a.amountUnscaled {
		amount.Float64 = float64(a.amountUnits) / billingAmountScale
	} else if !math.IsNaN(a.amountCorrection) {
		amount.Float64 += a.amountCorrection
	}
	return amount
}

func (a *sqliteOverviewAccumulator) averageLatency() sql.NullFloat64 {
	return sqliteOverviewAverage(a.latencySum, int64(len(a.latency.normal)+len(a.latency.large)))
}

func sqliteOverviewAverage(sum float64, count int64) sql.NullFloat64 {
	if count == 0 {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: sum / float64(count), Valid: true}
}

func sqliteOverviewFloatPtr(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	return &n.Float64
}

func (a *sqliteOverviewAccumulator) tokenQuality() string {
	return [...]string{UsageTokenAccountingQualityComplete, UsageTokenAccountingQualityUnclassified, UsageTokenAccountingQualityInconsistent}[a.quality]
}

func (a *sqliteOverviewAccumulator) totalsRow() usageObservabilityTotalsRow {
	i := func(n int64) sql.NullInt64 { return sql.NullInt64{Int64: n, Valid: true} }
	t := &a.tokens
	return usageObservabilityTotalsRow{
		RequestCount: a.count, SuccessCount: i(a.count - a.failed), FailedCount: i(a.failed),
		InputTokens: i(t[sqliteOverviewInput]), OutputTokens: i(t[sqliteOverviewOutput]), ReasoningTokens: i(t[sqliteOverviewReasoning]),
		CachedTokens: i(t[sqliteOverviewCached]), CacheReadTokens: i(t[sqliteOverviewCacheRead]), CacheCreationTokens: i(t[sqliteOverviewCacheCreation]),
		TotalTokens: i(t[sqliteOverviewTotal]), TokenAccountingQuality: a.tokenQuality(),
		AccountingTotalTokens: i(t[sqliteOverviewAccountingTotal]), AccountingInputTokens: i(t[sqliteOverviewAccountingInput]),
		UncachedInputTokens: i(t[sqliteOverviewUncachedInput]), AccountingCacheReadTokens: i(t[sqliteOverviewAccountingCacheRead]),
		AccountingCacheWriteTokens: i(t[sqliteOverviewAccountingCacheWrite]), AccountingOutputTokens: i(t[sqliteOverviewAccountingOutput]),
		NonReasoningOutputTokens: i(t[sqliteOverviewNonReasoningOutput]), AccountingReasoningTokens: i(t[sqliteOverviewAccountingReasoning]),
		UnclassifiedTokens: i(t[sqliteOverviewUnclassified]), TotalAmount: a.totalAmount(), AvgLatencyMS: a.averageLatency(),
	}
}

type sqliteOverviewGroup struct {
	sqliteOverviewAccumulator
	metadata usageObservabilityAggregateRow
	known    bool
}

func sqliteOverviewAddGroup(groups map[string]*sqliteOverviewGroup, id, label string, row *sqliteOverviewRow) *sqliteOverviewGroup {
	group := groups[id]
	if group == nil {
		group = &sqliteOverviewGroup{metadata: usageObservabilityAggregateRow{AggregateID: id}}
		groups[id] = group
	}
	group.add(row)
	group.metadata.AggregateLabel = max(group.metadata.AggregateLabel, label)
	group.metadata.LastUsedAt = max(group.metadata.LastUsedAt, row.timestamp)
	return group
}

func sqliteOverviewMaxID(a, b sql.NullInt64) sql.NullInt64 {
	if b.Valid && (!a.Valid || b.Int64 > a.Int64) {
		return b
	}
	return a
}

func (g *sqliteOverviewGroup) metadataUser(r *sqliteOverviewRow) {
	g.metadata.MetadataUserID = sqliteOverviewMaxID(g.metadata.MetadataUserID, r.user)
	g.metadata.MetadataUsername = max(g.metadata.MetadataUsername, r.username)
}

func (g *sqliteOverviewGroup) metadataKey(r *sqliteOverviewRow) {
	g.metadata.MetadataUserID = sqliteOverviewMaxID(g.metadata.MetadataUserID, r.user)
	g.metadata.MetadataAPIKeyID = sqliteOverviewMaxID(g.metadata.MetadataAPIKeyID, r.key)
	g.metadata.MetadataAPIKeyLabel = max(g.metadata.MetadataAPIKeyLabel, r.keyMetadataLabel)
	g.metadata.MetadataAPIKeyMasked = max(g.metadata.MetadataAPIKeyMasked, r.keyMasked)
}

func (g *sqliteOverviewGroup) metadataAuth(r *sqliteOverviewRow) {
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
}

func (g *sqliteOverviewGroup) item(groupBy string) UsageObservabilityAggregateItem {
	t := &g.tokens
	r := g.metadata
	r.RequestCount, r.SuccessCount, r.FailedCount = g.count, g.count-g.failed, g.failed
	r.InputTokens, r.OutputTokens, r.ReasoningTokens = t[sqliteOverviewInput], t[sqliteOverviewOutput], t[sqliteOverviewReasoning]
	r.CachedTokens, r.CacheReadTokens, r.CacheCreationTokens = t[sqliteOverviewCached], t[sqliteOverviewCacheRead], t[sqliteOverviewCacheCreation]
	r.TotalTokens, r.TokenAccountingQuality = t[sqliteOverviewTotal], g.tokenQuality()
	r.AccountingTotalTokens, r.AccountingInputTokens, r.UncachedInputTokens = t[sqliteOverviewAccountingTotal], t[sqliteOverviewAccountingInput], t[sqliteOverviewUncachedInput]
	r.AccountingCacheReadTokens, r.AccountingCacheWriteTokens = t[sqliteOverviewAccountingCacheRead], t[sqliteOverviewAccountingCacheWrite]
	r.AccountingOutputTokens, r.NonReasoningOutputTokens = t[sqliteOverviewAccountingOutput], t[sqliteOverviewNonReasoningOutput]
	r.AccountingReasoningTokens, r.UnclassifiedTokens = t[sqliteOverviewAccountingReasoning], t[sqliteOverviewUnclassified]
	r.CacheRateTotalTokens, r.CacheRateTokens = r.AccountingTotalTokens, t[sqliteOverviewCacheRate]
	r.TotalAmount, r.AvgLatencyMS = g.totalAmount(), g.averageLatency()
	r.P95LatencyMS = g.latency.percentile(95)
	return usageObservabilityAggregateItemFromRow(&r, groupBy)
}

func sqliteOverviewRanking(groups map[string]*sqliteOverviewGroup, kind int, byTokens bool) []UsageObservabilityAggregateItem {
	metric := func(g *sqliteOverviewGroup) int64 {
		if byTokens {
			return g.tokens[sqliteOverviewAccountingTotal]
		}
		return g.count // Error groups contain failed requests only.
	}
	compare := func(a, b *sqliteOverviewGroup) int {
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
	var top []*sqliteOverviewGroup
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
		items = append(items, group.item(sqliteOverviewGroups[kind]))
	}
	return items
}
