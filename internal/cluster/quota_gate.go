package cluster

import (
	"context"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// migrateCodexQuotaBlocks also runs after portable imports. Old snapshots have
// no dispatch decision; only fresh base windows with a future reset are proof.
func migrateCodexQuotaBlocks(db *gorm.DB) error {
	now := time.Now().UTC()
	var rows []QuotaWindowRecord
	errRead := db.Model(&QuotaWindowRecord{}).Select("quota_window.*").
		Joins("JOIN quota_snapshot s ON s.credential_id = quota_window.credential_id").
		Joins("JOIN auth a ON a.uuid = s.credential_id").
		Where("a.provider = ? AND a.deleted_at IS NULL", "codex").
		Where("s.quota_blocked = ? AND s.quota_cleared_at IS NULL AND s.expires_at > ?", false, now).
		Where("quota_window.scope = ? AND COALESCE(quota_window.scope_id, '') = '' AND quota_window.status = ? AND quota_window.is_unlimited = ?", "account", "exhausted", false).
		Where("quota_window.reset_at > ? AND (quota_window.expires_at IS NULL OR quota_window.expires_at > ?)", now, now).
		Find(&rows).Error
	if errRead != nil {
		return errRead
	}
	windows := make(map[string][]QuotaWindow)
	for _, row := range rows {
		if row.WindowID != "codex-5-hour" && row.WindowID != "codex-1-week" && (row.WindowSeconds == nil || *row.WindowSeconds <= 0 || row.WindowID != codexQuotaWindowID("", *row.WindowSeconds)) {
			continue
		}
		windows[row.CredentialID] = append(windows[row.CredentialID], QuotaWindow{ID: row.WindowID, Scope: row.Scope, Status: row.Status, ResetAt: row.ResetAt, ObservedAt: row.ObservedAt})
	}
	for id, group := range windows {
		var record QuotaSnapshotRecord
		ApplyQuotaBlock(&record, QuotaSnapshotRecord{}, QuotaSnapshotWrite{CollectionStatus: "success", ObservedAt: &now, Windows: group})
		if errUpdate := db.Model(&QuotaSnapshotRecord{}).Where("credential_id = ? AND quota_blocked = ? AND quota_cleared_at IS NULL", id, false).
			Updates(map[string]any{"quota_blocked": record.QuotaBlocked, "quota_blocked_by": record.QuotaBlockedBy, "next_probe_at": record.NextProbeAt}).Error; errUpdate != nil {
			return errUpdate
		}
	}
	return nil
}

// ApplyQuotaBlock runs inside the snapshot transaction. Only an observation of
// the blocking window can release it; a missing bucket is not a refill.
func ApplyQuotaBlock(record *QuotaSnapshotRecord, existing QuotaSnapshotRecord, input QuotaSnapshotWrite) {
	record.QuotaBlocked, record.QuotaBlockedBy, record.QuotaClearedAt = existing.QuotaBlocked, existing.QuotaBlockedBy, existing.QuotaClearedAt
	if input.ObservedAt == nil || (input.CollectionStatus != "success" && input.CollectionStatus != "partial") {
		return
	}
	if existing.QuotaClearedAt != nil && !input.ObservedAt.After(*existing.QuotaClearedAt) {
		record.NextProbeAt = existing.NextProbeAt
		return
	}
	blocked := make(map[string]bool)
	for _, id := range strings.Split(existing.QuotaBlockedBy, ",") {
		if id != "" {
			blocked[id] = true
		}
	}
	var firstReset *time.Time
	observedBlock := false
	for _, w := range input.Windows {
		// Other native providers can expose optional spending or bonus buckets.
		if w.Scope != "account" || quotaStringValue(w.ScopeID) != "" || (!strings.HasPrefix(w.ID, "plugin:") && !strings.HasPrefix(w.ID, "codex-")) {
			continue
		}
		if existing.QuotaClearedAt != nil && !w.ObservedAt.After(*existing.QuotaClearedAt) {
			continue
		}
		// Custom plugin labels may contain the delimiter.
		id := url.QueryEscape(w.ID)
		if w.IsUnlimited || w.Status == "healthy" || w.Status == "low" {
			delete(blocked, id)
			continue
		}
		if w.Status != "exhausted" {
			continue
		}
		blocked[id] = true
		observedBlock = true
		if w.ResetAt != nil && w.ResetAt.After(*input.ObservedAt) && (firstReset == nil || w.ResetAt.Before(*firstReset)) {
			firstReset = quotaUTC(w.ResetAt)
		}
	}
	ids := make([]string, 0, len(blocked))
	for id := range blocked {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	record.QuotaBlockedBy = strings.Join(ids, ",")
	record.QuotaBlocked = len(ids) > 0
	// Snapshot freshness governs display, not the reset of an exhausted account.
	// A sparse observation of another window must not shorten the pending wait.
	if firstReset != nil {
		record.NextProbeAt = firstReset
	} else if record.QuotaBlocked && !observedBlock && existing.NextProbeAt != nil && existing.NextProbeAt.After(*input.ObservedAt) {
		record.NextProbeAt = existing.NextProbeAt
	}
}

// QuotaGate is a read-only dispatch index over the repository's quota rows.
// Serialize database refreshes with clears, without holding the dispatch lock
// during database I/O.
type QuotaGate struct {
	repo    *Repository
	refresh sync.Mutex
	mu      sync.RWMutex
	blocked map[string]struct{}
}

func NewQuotaGate(repo *Repository) *QuotaGate {
	return &QuotaGate{repo: repo, blocked: make(map[string]struct{})}
}

func (g *QuotaGate) Exclude(ids map[string]struct{}) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	for id := range g.blocked {
		ids[id] = struct{}{}
	}
}

// Load rebuilds the index at startup and on the existing collector tick.
func (g *QuotaGate) Load(ctx context.Context) error {
	g.refresh.Lock()
	defer g.refresh.Unlock()
	db, errDB := g.repo.database()
	if errDB != nil {
		return errDB
	}
	var ids []string
	if errLoad := db.WithContext(ctx).Model(&QuotaSnapshotRecord{}).Where("quota_blocked = ?", true).Pluck("credential_id", &ids).Error; errLoad != nil {
		return errLoad
	}
	blocked := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		blocked[id] = struct{}{}
	}
	g.mu.Lock()
	g.blocked = blocked
	g.mu.Unlock()
	return nil
}

// Observe reads committed state rather than replaying a potentially delayed event.
func (g *QuotaGate) Observe(ctx context.Context, input QuotaSnapshotWrite) {
	g.refresh.Lock()
	defer g.refresh.Unlock()
	db, errDB := g.repo.database()
	if errDB != nil {
		log.WithError(errDB).Warn("quota gate unavailable")
		return
	}
	var blocked bool
	if errRead := db.WithContext(ctx).Model(&QuotaSnapshotRecord{}).Where("credential_id = ?", input.CredentialID).Pluck("quota_blocked", &blocked).Error; errRead != nil {
		log.WithError(errRead).Warn("quota gate refresh failed")
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if blocked {
		g.blocked[input.CredentialID] = struct{}{}
	} else {
		delete(g.blocked, input.CredentialID)
	}
}

// Clear invalidates the outstanding lease so an old probe cannot undo a reset.
func (g *QuotaGate) Clear(ctx context.Context, id string, now time.Time) (bool, error) {
	g.refresh.Lock()
	defer g.refresh.Unlock()
	db, errDB := g.repo.database()
	if errDB != nil {
		return false, errDB
	}
	var previous QuotaSnapshotRecord
	errClear := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if errRead := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("credential_id = ?", id).Limit(1).Find(&previous).Error; errRead != nil {
			return errRead
		}
		if previous.CredentialID == "" {
			return nil
		}
		return tx.Model(&QuotaSnapshotRecord{}).Where("credential_id = ?", id).Updates(map[string]any{"quota_blocked": false, "quota_blocked_by": "", "quota_cleared_at": now, "next_probe_at": now, "probe_lease_owner": "", "probe_lease_expires_at": nil, "probe_activity_at": nil}).Error
	})
	if errClear != nil {
		return false, errClear
	}
	g.mu.Lock()
	delete(g.blocked, id)
	g.mu.Unlock()
	return previous.QuotaBlocked, nil
}
