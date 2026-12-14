package cluster

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const maxUsageAccountTrendCells = 50_000

var ErrUsageAccountTrendTooManyCells = fmt.Errorf("usage account trends exceed %d cells; select a shorter range or coarser interval", maxUsageAccountTrendCells)

var usageAccountTrendSecretPattern = regexp.MustCompile(`(?i)\b(sk[-_]|gh[pousr]_|gho_|AIza|AKIA)[a-z0-9_-]+|\b[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)

type UsageAccountTrendsQuery struct {
	From, To time.Time
	Interval string
	Timezone string
}

type UsageAccountTrends struct {
	From     time.Time               `json:"from"`
	To       time.Time               `json:"to"`
	Interval string                  `json:"interval"`
	Timezone string                  `json:"timezone"`
	Buckets  []time.Time             `json:"buckets"`
	Cells    []UsageAccountTrendCell `json:"cells"`
}

type UsageAccountTrendCell struct {
	Bucket          int      `json:"bucket"`
	CredentialID    string   `json:"credential_id"`
	CredentialLabel string   `json:"credential_label"`
	UserID          uint     `json:"user_id"`
	Username        string   `json:"username"`
	APIKeyID        uint     `json:"api_key_id"`
	KeyLabel        string   `json:"key_label"`
	Model           string   `json:"model"`
	Requests        int64    `json:"requests"`
	Tokens          int64    `json:"tokens"`
	Amount          *float64 `json:"amount"`
	PricedRequests  int64    `json:"priced_requests"`
}

type usageAccountTrendKey struct {
	bucket       int
	credentialID string
	userID       uint
	apiKeyID     uint
	model        string
}

// UsageObservabilityAccountTrends streams one narrow query using the existing usage attribution joins.
func (r *Repository) UsageObservabilityAccountTrends(ctx context.Context, query UsageAccountTrendsQuery) (UsageAccountTrends, error) {
	from, to := query.From.UTC(), query.To.UTC()
	location := usageObservabilityLocation(query.Timezone)
	bounds := usageObservabilityOverviewBounds{}
	interval, errInterval := usageObservabilityOverviewIntervalForBounds(query.Interval, location, &from, &to, bounds)
	if errInterval != nil {
		return UsageAccountTrends{}, errInterval
	}
	result := UsageAccountTrends{
		From: from, To: to, Interval: interval, Timezone: location.String(),
		Buckets: []time.Time{}, Cells: []UsageAccountTrendCell{},
	}
	if !to.After(from) {
		return result, nil
	}
	start, _ := usageObservabilityBucketRange(from, interval, location)
	for cursor := start; cursor.Before(to); {
		result.Buckets = append(result.Buckets, cursor)
		_, end := usageObservabilityBucketRange(cursor, interval, location)
		next := end.Add(time.Nanosecond)
		if !next.After(cursor) {
			return UsageAccountTrends{}, errors.New("account trend bucket boundaries do not advance")
		}
		cursor = next
	}

	db, errDB := r.observabilityDatabase()
	if errDB != nil {
		return UsageAccountTrends{}, errDB
	}
	db = db.WithContext(contextOrBackground(ctx))
	credentials, errCredentials := usageAccountTrendCredentials(db)
	if errCredentials != nil {
		return UsageAccountTrends{}, errCredentials
	}
	recordQuery := UsageObservabilityRecordQuery{From: &from, To: &to}
	scope := usageObservabilityNarrowUsageScope(usageObservabilityClientJoins(db.Table("usage")), recordQuery).
		Joins(`LEFT JOIN "api_key" AS "trend_key" ON "trend_key"."id" = COALESCE("billing_charge"."api_key_id", "api_key"."id")`)
	rows, errRows := scope.Select(usageAccountTrendSelect).Rows()
	if errRows != nil {
		return UsageAccountTrends{}, errRows
	}
	defer func() {
		if errClose := rows.Close(); errClose != nil {
			logrus.Warn("close account trend rows failed")
		}
	}()

	indices := make(map[usageAccountTrendKey]int)
	models := make(map[string]string)
	var at time.Time
	var tokens int64
	var amount sql.NullFloat64
	var userID, apiKeyID uint
	var authIndex, username, keyLabel, rawModel string
	dest := []any{&at, &tokens, &amount, &authIndex, &userID, &username, &apiKeyID, &keyLabel, &rawModel}
	for rows.Next() {
		if errScan := rows.Scan(dest...); errScan != nil {
			return UsageAccountTrends{}, errScan
		}
		bucket := sort.Search(len(result.Buckets), func(i int) bool { return result.Buckets[i].After(at) }) - 1
		if bucket < 0 {
			return UsageAccountTrends{}, errors.New("usage timestamp precedes its account trend bucket")
		}
		// The map contains registered UUIDs only; raw aliases are never sent to the client.
		credential := credentials[authIndex]
		model, cached := models[rawModel]
		if !cached {
			model = usageAccountTrendSafeText(rawModel)
			if len(models) < 4096 && len(rawModel) <= 200 {
				models[rawModel] = model
			}
		}
		key := usageAccountTrendKey{bucket, credential.id, userID, apiKeyID, model}
		index, exists := indices[key]
		if !exists {
			if len(result.Cells) >= maxUsageAccountTrendCells {
				return UsageAccountTrends{}, ErrUsageAccountTrendTooManyCells
			}
			index = len(result.Cells)
			indices[key] = index
			result.Cells = append(result.Cells, UsageAccountTrendCell{
				Bucket: bucket, CredentialID: credential.id, CredentialLabel: credential.label,
				UserID: userID, Username: usageAccountTrendIdentityLabel(username, "user", userID),
				APIKeyID: apiKeyID, KeyLabel: usageAccountTrendIdentityLabel(keyLabel, "api-key", apiKeyID), Model: model,
			})
		}
		cell := &result.Cells[index]
		if (tokens > 0 && cell.Tokens > math.MaxInt64-tokens) || (tokens < 0 && cell.Tokens < math.MinInt64-tokens) {
			return UsageAccountTrends{}, errors.New("usage token sum: integer overflow")
		}
		cell.Requests++
		cell.Tokens += tokens
		if amount.Valid {
			if cell.Amount == nil {
				cell.Amount = new(float64)
			}
			*cell.Amount += amount.Float64
			cell.PricedRequests++
		}
	}
	if errRead := rows.Err(); errRead != nil {
		return UsageAccountTrends{}, errRead
	}

	slices.SortFunc(result.Cells, func(a, b UsageAccountTrendCell) int {
		return cmp.Or(cmp.Compare(a.Bucket, b.Bucket), cmp.Compare(a.CredentialID, b.CredentialID),
			cmp.Compare(a.UserID, b.UserID), cmp.Compare(a.APIKeyID, b.APIKeyID), cmp.Compare(a.Model, b.Model))
	})
	return result, nil
}

var usageAccountTrendSelect = `"usage"."timestamp", ` + usageObservabilitySQLAccountingTotalTokens(`"usage"`) + `,
	CASE WHEN "billing_charge"."amount" = 0 AND ("billing_charge"."cost_diagnostic" IN ('` + BillingCostDiagnosticUnpricedModel + `', '` + BillingCostDiagnosticPricingExprError + `')
		OR "billing_charge"."matched_price_rule" = 'default:zero')
		THEN NULL ELSE "billing_charge"."amount" END,
	COALESCE("usage"."auth_index", ''),
	COALESCE("billing_charge"."user_id", "api_key"."user_id", 0),
	COALESCE(NULLIF("user"."username", "usage"."api_key"), ''),
	COALESCE("billing_charge"."api_key_id", "api_key"."id", 0),
	COALESCE(NULLIF(NULLIF(TRIM("trend_key"."display_name"), ''), "trend_key"."api_key"),
		NULLIF(NULLIF("billing_charge"."api_key_label", "trend_key"."api_key"), "usage"."api_key"), ''),
	COALESCE(NULLIF("usage"."model", "usage"."api_key"), '')`

type usageAccountTrendCredential struct {
	id, label string
}

func usageAccountTrendCredentials(db *gorm.DB) (map[string]usageAccountTrendCredential, error) {
	plan := `json_extract("auth_json", '$.attributes.plan_type')`
	if usageObservabilityIsPostgres(db) {
		plan = `"auth_json" -> 'attributes' ->> 'plan_type'`
	}
	var records []struct {
		UUID, Index, ID, Provider, Label, APIKeyHash, Plan string
		Deleted                                            bool
	}
	if errRead := db.Unscoped().Model(&AuthRecord{}).Select(`"uuid", "index", "id", "provider", "label", "api_key_hash",
		"deleted_at" IS NOT NULL AS deleted,
		CASE WHEN "provider" = 'codex' THEN COALESCE(` + plan + `, '') ELSE '' END AS plan`).
		Order(`"uuid" ASC`).Scan(&records).Error; errRead != nil {
		return nil, errRead
	}

	// Use the same UUID > index > ID precedence as quota/usage, breaking alias ties by UUID.
	// Loading credentials once avoids repeating auth joins or JSON extraction for each usage row.
	resolved := make([]usageAccountTrendCredential, len(records))
	labelCounts := make(map[string]int, len(records))
	for i, record := range records {
		id := SafeQuotaRequestID(record.UUID)
		if record.Deleted && (len(id) != 36 || uuid.Validate(id) != nil) {
			continue
		}
		if id == "" || usageAccountTrendSecretPattern.MatchString(id) || (record.APIKeyHash != "" && hashValue(id) == record.APIKeyHash) {
			continue
		}
		label := usageAccountTrendCredentialLabel(id, record.Provider, record.Label, record.Plan, record.APIKeyHash)
		resolved[i] = usageAccountTrendCredential{id, label}
		labelCounts[label]++
	}
	lookup := make(map[string]usageAccountTrendCredential, len(records))
	for tier := range 3 {
		for i, record := range records {
			// A deleted record may claim only a confirmed canonical UUID, never a reusable alias.
			if record.Deleted && (tier != 0 || resolved[i].id == "") {
				continue
			}
			alias := [3]string{record.UUID, record.Index, record.ID}[tier]
			if alias == "" {
				continue
			}
			if _, exists := lookup[alias]; exists {
				continue
			}
			credential := resolved[i]
			if labelCounts[credential.label] > 1 {
				credential.label += " · " + hashValue(credential.id)[:8]
			}
			lookup[alias] = credential
		}
	}
	return lookup, nil
}

func usageAccountTrendSafeText(raw string) string {
	value := strings.TrimSpace(raw)
	if len(value) > 200 || strings.Contains(value, "@") || strings.ContainsFunc(value, unicode.IsControl) ||
		usageObservabilitySecretPattern.MatchString(value) || usageAccountTrendSecretPattern.MatchString(value) {
		return ""
	}
	return value
}

func usageAccountTrendIdentityLabel(value, kind string, id uint) string {
	if id == 0 {
		return ""
	}
	if safe := usageAccountTrendSafeText(value); safe != "" {
		return safe
	}
	return fmt.Sprintf("%s-%d", kind, id)
}

func usageAccountTrendCredentialLabel(id, provider, label, plan, keyHash string) string {
	name := usageAccountTrendSafeText(label)
	if strings.ContainsAny(name, `/\`) || (keyHash != "" && hashValue(name) == keyHash) {
		name = ""
	}
	if name != "" && !strings.EqualFold(name, provider) {
		return name
	}
	name = usageAccountTrendSafeText(provider)
	if name == "" {
		name = "credential"
	}
	if provider == "codex" {
		switch plan := strings.ToLower(strings.TrimSpace(plan)); plan {
		case "free", "go", "plus", "pro", "team", "business", "enterprise", "edu":
			name += " " + plan
		}
	}
	// The suffix remains stable even when two accounts have the same display name or plan.
	return name + " · " + hashValue(id)[:8]
}
