package cluster

import (
	"context"
	"database/sql"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func closeObservabilityTestResource(t *testing.T, resource io.Closer) {
	t.Helper()
	t.Cleanup(func() {
		if errClose := resource.Close(); errClose != nil {
			t.Error(errClose)
		}
	})
}

func TestSQLiteObservabilityPoolDriveURI(t *testing.T) {
	uri := sqliteFileURI("C:/Home Data/home.db")
	if got := uri.String(); got != "file:///C:/Home%20Data/home.db" {
		t.Fatalf("unexpected Windows file URI: %s", got)
	}
}

func TestSQLiteObservabilityPool(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	name := "home #100%.db"
	if runtime.GOOS != "windows" {
		name = "home ?#100%.db"
	}
	uri := sqliteFileURI(filepath.Join(t.TempDir(), name))
	uri.RawQuery = "mode=rwc"
	db, errOpen := OpenSQLite(ctx, uri.String())
	if errOpen != nil {
		t.Fatal(errOpen)
	}
	primary, errDB := db.DB()
	if errDB != nil {
		t.Fatal(errDB)
	}
	closeObservabilityTestResource(t, primary)
	if _, errCreate := primary.ExecContext(ctx, `CREATE TABLE sample AS SELECT 1 AS id UNION ALL SELECT 2`); errCreate != nil {
		t.Fatal(errCreate)
	}
	repo := NewRepository(db)
	if _, errDelete := primary.ExecContext(ctx, "PRAGMA journal_mode=DELETE"); errDelete != nil {
		t.Fatal(errDelete)
	}
	if failed, errMode := repo.OpenObservabilityPool(ctx); failed != nil || errMode == nil || repo.observabilityDB != nil {
		t.Fatalf("expected non-WAL startup failure with no reader installed: %v", errMode)
	}
	if _, errWAL := primary.ExecContext(ctx, "PRAGMA journal_mode=WAL"); errWAL != nil {
		t.Fatal(errWAL)
	}
	pool, errPool := repo.OpenObservabilityPool(ctx)
	if errPool != nil || pool == nil {
		t.Fatalf("expected a file reader pool: %v", errPool)
	}
	closeObservabilityTestResource(t, pool)
	readers, errReaders := repo.observabilityDatabase()
	if errReaders != nil || readers.Statement.ConnPool != pool || pool.Stats().MaxOpenConnections != 5 || primary.Stats().MaxOpenConnections != 1 {
		t.Fatalf("incorrect pool routing or limits: %v, reader=%+v primary=%+v", errReaders, pool.Stats(), primary.Stats())
	}

	t.Run("concurrent snapshots", func(t *testing.T) {
		testObservabilitySnapshots(t, ctx, primary, pool)
	})
	if errTx := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		txRepo := &Repository{db: tx, observabilityDB: readers}
		got, errGet := txRepo.observabilityDatabase()
		if errGet != nil || got != tx {
			t.Fatalf("read escaped transaction: %v", errGet)
		}
		return nil
	}); errTx != nil {
		t.Fatal(errTx)
	}
	if errClose := pool.Close(); errClose != nil {
		t.Fatal(errClose)
	}
	if errPing := primary.PingContext(ctx); errPing != nil {
		t.Fatalf("closing readers affected primary: %v", errPing)
	}
}

func testObservabilitySnapshots(t *testing.T, ctx context.Context, primary, pool *sql.DB) {
	// Keep five independent read snapshots open across a primary commit.
	var cursors []*sql.Rows
	var reader *sql.Conn
	for range 5 {
		conn, errConn := pool.Conn(ctx)
		if errConn != nil {
			t.Fatal(errConn)
		}
		closeObservabilityTestResource(t, conn)
		reader = conn
		for pragma, want := range map[string]string{"busy_timeout": "30000", "query_only": "1", "synchronous": "1", "journal_mode": "wal"} {
			var got string
			if errScan := conn.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); errScan != nil || got != want {
				t.Fatalf("%s=%q, want %q: %v", pragma, got, want, errScan)
			}
		}
		// Prove mode=ro itself enforces read-only access.
		if _, errDisable := conn.ExecContext(ctx, "PRAGMA query_only=OFF"); errDisable != nil {
			t.Fatal(errDisable)
		}
		if _, errWrite := conn.ExecContext(ctx, "INSERT INTO sample VALUES(0)"); errWrite == nil || !strings.Contains(errWrite.Error(), "readonly") {
			t.Fatalf("expected readonly error, got %v", errWrite)
		}
		rows, errQuery := conn.QueryContext(ctx, "SELECT id FROM sample")
		if errQuery != nil {
			t.Fatal(errQuery)
		}
		closeObservabilityTestResource(t, rows)
		if !rows.Next() {
			t.Fatalf("missing first row: %v", rows.Err())
		}
		cursors = append(cursors, rows)
	}
	if _, errInsert := primary.ExecContext(ctx, "INSERT INTO sample VALUES(3)"); errInsert != nil {
		t.Fatal(errInsert)
	}
	for _, rows := range cursors {
		if !rows.Next() || rows.Next() || rows.Err() != nil {
			t.Fatalf("expected exactly two rows in the original snapshot: %v", rows.Err())
		}
	}
	// Use a held connection for a fresh statement, without waiting for a sixth.
	var count int
	if errCount := reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM sample").Scan(&count); errCount != nil || count != 3 {
		t.Fatalf("expected committed row on fresh read: count=%d err=%v", count, errCount)
	}
}

func TestObservabilityPoolFallback(t *testing.T) {
	for _, backend := range []string{":memory:", "file:shared?mode=memory&cache=shared", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			var db *gorm.DB
			var errOpen error
			if backend == "postgres" {
				db, errOpen = gorm.Open(postgres.Open("host=localhost"), &gorm.Config{DisableAutomaticPing: true})
			} else {
				db, errOpen = OpenSQLite(t.Context(), backend)
			}
			if errOpen != nil {
				t.Fatal(errOpen)
			}
			primary, errDB := db.DB()
			if errDB != nil {
				t.Fatal(errDB)
			}
			closeObservabilityTestResource(t, primary)
			repo := NewRepository(db)
			if pool, errPool := repo.OpenObservabilityPool(t.Context()); pool != nil || errPool != nil {
				t.Fatalf("unexpected pool or error: %v %v", pool, errPool)
			}
			if got, errGet := repo.observabilityDatabase(); got != db || errGet != nil {
				t.Fatalf("expected primary: %v", errGet)
			}
		})
	}
}
