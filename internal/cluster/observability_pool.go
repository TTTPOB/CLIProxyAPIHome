package cluster

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

const sqliteObservabilityConnections = 5

func sqliteFileURI(absolutePath string) url.URL {
	path := filepath.ToSlash(absolutePath)
	// Keep Windows drive letters in the path, not the URI authority.
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return url.URL{Scheme: "file", Path: path}
}

// OpenObservabilityPool installs a read-only pool for file-backed SQLite.
// Call once after migration, before sharing the repository. The caller owns
// the returned pool and must close it before closing the primary database.
func (r *Repository) OpenObservabilityPool(ctx context.Context) (*sql.DB, error) {
	db, errDB := r.database()
	if errDB != nil {
		return nil, errDB
	}
	primary, ok := db.Statement.ConnPool.(*sql.DB)
	if !ok || db.Dialector.Name() != "sqlite" {
		return nil, nil
	}
	if r.observabilityDB != nil {
		return nil, fmt.Errorf("observability pool already open")
	}

	// SQLite resolves relative paths and file: URIs and reports an empty
	// filename for memory databases, which cannot be reopened this way.
	ctx = contextOrBackground(ctx)
	var path string
	if errPath := primary.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path); errPath != nil {
		return nil, errPath
	}
	if path == "" {
		return nil, nil
	}
	// The driver applies these pragmas to every new physical connection.
	dsn := sqliteFileURI(path)
	dsn.RawQuery = url.Values{
		"mode":    {"ro"},
		"_pragma": {"busy_timeout(30000)", "synchronous(NORMAL)", "query_only(1)"},
	}.Encode()
	pool, errOpen := sql.Open(sqlite.DriverName, dsn.String())
	if errOpen != nil {
		return nil, errOpen
	}
	pool.SetMaxOpenConns(sqliteObservabilityConnections)
	pool.SetMaxIdleConns(sqliteObservabilityConnections)
	var mode string
	if errMode := pool.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); errMode != nil {
		return nil, errors.Join(errMode, pool.Close())
	}
	if !strings.EqualFold(mode, "wal") {
		return nil, errors.Join(fmt.Errorf("SQLite observability requires WAL, got %q", mode), pool.Close())
	}
	readers, errGORM := gorm.Open(sqlite.Dialector{Conn: pool}, &gorm.Config{Logger: db.Logger})
	if errGORM != nil {
		return nil, errors.Join(errGORM, pool.Close())
	}
	r.observabilityDB = readers
	return pool, nil
}

func (r *Repository) observabilityDatabase() (*gorm.DB, error) {
	db, errDB := r.database()
	if errDB != nil || r.observabilityDB == nil {
		return db, errDB
	}
	// Never leave an explicit transaction or pinned connection.
	if _, ok := db.Statement.ConnPool.(*sql.DB); !ok {
		return db, nil
	}
	return r.observabilityDB, nil
}
