package sqlite_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/is-adjekofori/mkit"
	"github.com/is-adjekofori/mkit/dialect/sqlite"
)

func TestNewProviderRejectsNilDB(t *testing.T) {
	if _, err := sqlite.NewProvider(nil); err == nil {
		t.Fatal("expected error for nil *sql.DB")
	}
}

func TestProviderLiveRunnerLifecycleAndForeignKeySafeRebuild(t *testing.T) {
	db := openTestSQLite(t)
	prov, err := sqlite.NewProvider(db)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}

	// Build two changelogs:
	// 0001: create users + posts (posts.user_id -> users.id ON DELETE CASCADE)
	// 0002: alter users.bio to NOT NULL DEFAULT '' (triggers table rebuild on parent table!)
	s1 := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{
			{
				Name:       "users",
				PrimaryKey: []string{"id"},
				Columns: []*mkit.Column{
					{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true, AutoIncrement: true},
					{Name: "email", Type: mkit.TypeString, NotNull: true, Unique: true},
					{Name: "bio", Type: mkit.TypeString},
				},
			},
			{
				Name:       "posts",
				PrimaryKey: []string{"id"},
				Columns: []*mkit.Column{
					{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true, AutoIncrement: true},
					{Name: "user_id", Type: mkit.TypeInt64, NotNull: true},
					{Name: "title", Type: mkit.TypeString, NotNull: true},
				},
				ForeignKeys: []*mkit.ForeignKey{{
					Name:      "fk_posts_user_id",
					Column:    "user_id",
					RefTable:  "users",
					RefColumn: "id",
					OnDelete:  mkit.Cascade,
				}},
			},
		},
	}
	s2 := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{
			{
				Name:       "users",
				PrimaryKey: []string{"id"},
				Columns: []*mkit.Column{
					{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true, AutoIncrement: true},
					{Name: "email", Type: mkit.TypeString, NotNull: true, Unique: true},
					{Name: "bio", Type: mkit.TypeString, NotNull: true, Default: "''"},
				},
			},
			s1.Tables[1],
		},
	}

	cl1, err := mkit.Diff(nil, s1, nil)
	if err != nil {
		t.Fatalf("Diff 0001: %v", err)
	}
	cl1.Name = "init"
	raw1, err := mkit.MarshalChangelog(cl1)
	if err != nil {
		t.Fatalf("MarshalChangelog 0001: %v", err)
	}

	cl2, err := mkit.Diff(s1, s2, nil)
	if err != nil {
		t.Fatalf("Diff 0002: %v", err)
	}
	cl2.Name = "bio_not_null"
	raw2, err := mkit.MarshalChangelog(cl2)
	if err != nil {
		t.Fatalf("MarshalChangelog 0002: %v", err)
	}

	migFS := fstest.MapFS{
		"0001_init.yml":         {Data: raw1},
		"0002_bio_not_null.yml": {Data: raw2},
	}

	runner, err := mkit.NewRunnerFS(prov, migFS)
	if err != nil {
		t.Fatalf("NewRunnerFS: %v", err)
	}

	ctx := t.Context()

	// 1. Fresh DB: Status & LoadApplied are strictly read-only; Down returns ErrNoAppliedMigrations.
	statuses, err := runner.Status(ctx)
	if err != nil {
		t.Fatalf("Status on fresh DB: %v", err)
	}
	if len(statuses) != 2 || statuses[0].State != mkit.StatePending || statuses[1].State != mkit.StatePending {
		t.Fatalf("unexpected fresh statuses: %+v", statuses)
	}
	if _, err := runner.Down(ctx, 1); !errors.Is(err, mkit.ErrNoAppliedMigrations) {
		t.Fatalf("Down on fresh DB = %v, want ErrNoAppliedMigrations", err)
	}
	var hasTracking bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'mkit_migrations');`).Scan(&hasTracking); err != nil {
		t.Fatalf("check sqlite_master: %v", err)
	}
	if hasTracking {
		t.Fatal("Status and Down must NOT create mkit_migrations on a fresh DB")
	}

	// 2. Apply 0001 only, seed parent + child rows (posts has ON DELETE CASCADE -> users!).
	applied1, err := runner.UpN(ctx, 1)
	if err != nil || len(applied1) != 1 {
		t.Fatalf("UpN(1): %v, %v", applied1, err)
	}
	if _, err := db.Exec(`INSERT INTO "users" ("email", "bio") VALUES ('alice@example.com', 'hello');`); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO "posts" ("user_id", "title") VALUES (1, 'First Post');`); err != nil {
		t.Fatalf("seed post: %v", err)
	}

	// 3. Apply 0002 (rebuilds parent table "users").
	// If PRAGMA foreign_keys were NOT disabled during rebuild, DROP TABLE "users"
	// would either fail or trigger ON DELETE CASCADE and delete the post!
	applied2, err := runner.Up(ctx)
	if err != nil || len(applied2) != 1 {
		t.Fatalf("Up(0002 rebuild): %v, %v", applied2, err)
	}

	var postTitle string
	if err := db.QueryRow(`SELECT "title" FROM "posts" WHERE "user_id" = 1;`).Scan(&postTitle); err != nil || postTitle != "First Post" {
		t.Fatalf("child post lost or corrupted across parent rebuild: title=%q err=%v", postTitle, err)
	}
	var fkEnabled int
	if err := db.QueryRow("PRAGMA foreign_keys;").Scan(&fkEnabled); err != nil || fkEnabled != 1 {
		t.Fatalf("PRAGMA foreign_keys was not restored to ON after Up rebuild: %d, err=%v", fkEnabled, err)
	}

	// 4. Verify CheckDBSync passes.
	if err := runner.CheckDBSync(ctx); err != nil {
		t.Fatalf("CheckDBSync: %v", err)
	}

	// 5. Roll back 0002 (also rebuilds "users") and confirm child post still survives and FKs stay ON.
	rolled, err := runner.Down(ctx, 1)
	if err != nil || len(rolled) != 1 {
		t.Fatalf("Down(1): %v, %v", rolled, err)
	}
	if err := db.QueryRow(`SELECT "title" FROM "posts" WHERE "user_id" = 1;`).Scan(&postTitle); err != nil || postTitle != "First Post" {
		t.Fatalf("child post lost across rollback rebuild: title=%q err=%v", postTitle, err)
	}
	if err := db.QueryRow("PRAGMA foreign_keys;").Scan(&fkEnabled); err != nil || fkEnabled != 1 {
		t.Fatalf("PRAGMA foreign_keys was not restored to ON after Down rebuild: %d, err=%v", fkEnabled, err)
	}
}

func TestProviderRebuildRollsBackOnForeignKeyCheckViolation(t *testing.T) {
	db := openTestSQLite(t)
	prov, err := sqlite.NewProvider(db)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}

	s1 := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{
			{
				Name:       "users",
				PrimaryKey: []string{"id"},
				Columns: []*mkit.Column{
					{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true},
				},
			},
			{
				Name:       "orders",
				PrimaryKey: []string{"id"},
				Columns: []*mkit.Column{
					{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true},
					{Name: "user_id", Type: mkit.TypeInt64, NotNull: true},
				},
			},
		},
	}
	s2 := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{
			s1.Tables[0],
			{
				Name:       "orders",
				PrimaryKey: []string{"id"},
				Columns:    s1.Tables[1].Columns,
				ForeignKeys: []*mkit.ForeignKey{{
					Name:      "fk_orders_user_id",
					Column:    "user_id",
					RefTable:  "users",
					RefColumn: "id",
				}},
			},
		},
	}

	cl1, _ := mkit.Diff(nil, s1, nil)
	if _, err := prov.ApplyUp(t.Context(), cl1, nil, mkit.AppliedRecord{Version: "0001", Name: "init", Checksum: "c1"}); err != nil {
		t.Fatalf("ApplyUp 0001: %v", err)
	}

	// Insert an orphan order referencing nonexistent user_id 999.
	if _, err := db.Exec(`INSERT INTO "orders" ("id", "user_id") VALUES (10, 999);`); err != nil {
		t.Fatalf("insert orphan order: %v", err)
	}

	// Attempting to add the FK via table rebuild must be caught by PRAGMA foreign_key_check
	// and rolled back atomically, restoring PRAGMA foreign_keys = ON!
	cl2, _ := mkit.Diff(s1, s2, nil)
	_, err = prov.ApplyUp(t.Context(), cl2, s1, mkit.AppliedRecord{Version: "0002", Name: "add_fk", Checksum: "c2"})
	if !errors.Is(err, mkit.ErrMigrationFailed) || !strings.Contains(err.Error(), "foreign key violation") {
		t.Fatalf("expected foreign key violation ErrMigrationFailed, got %v", err)
	}

	// Tracking table must NOT have 0002 recorded.
	applied, err := prov.LoadApplied(t.Context())
	if err != nil {
		t.Fatalf("LoadApplied: %v", err)
	}
	if len(applied) != 1 || applied[0].Version != "0001" {
		t.Fatalf("expected only 0001 applied after rollback, got %+v", applied)
	}

	// PRAGMA foreign_keys must still be ON!
	var fkEnabled int
	if err := db.QueryRow("PRAGMA foreign_keys;").Scan(&fkEnabled); err != nil || fkEnabled != 1 {
		t.Fatalf("PRAGMA foreign_keys not restored after failed rebuild: %d, err=%v", fkEnabled, err)
	}
}

func TestProviderNonTransactionalExecutionLive(t *testing.T) {
	db := openTestSQLite(t)
	prov, err := sqlite.NewProvider(db)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}

	nonTx := false
	// VACUUM is explicitly forbidden inside a SQLite transaction, proving
	// transactional: false truly executes outside BEGIN/COMMIT!
	cl := &mkit.Changelog{
		Version:       mkit.ChangelogVersion,
		Name:          "vacuum_db",
		Transactional: &nonTx,
		Operations: []mkit.Operation{{
			Type:    mkit.OpRawSQL,
			Dialect: "sqlite",
			Up:      mkit.SQLStatements{"VACUUM;"},
			Down:    mkit.SQLStatements{"VACUUM;"},
		}},
	}

	if _, err := prov.ApplyUp(t.Context(), cl, nil, mkit.AppliedRecord{Version: "0001", Name: "vacuum_db", Checksum: "c1"}); err != nil {
		t.Fatalf("non-transactional ApplyUp(VACUUM): %v", err)
	}
	applied, err := prov.LoadApplied(t.Context())
	if err != nil || len(applied) != 1 || applied[0].Version != "0001" {
		t.Fatalf("LoadApplied after non-tx Up: %+v, %v", applied, err)
	}

	if _, err := prov.ApplyDown(t.Context(), cl, nil, "0001"); err != nil {
		t.Fatalf("non-transactional ApplyDown(VACUUM): %v", err)
	}
	applied, err = prov.LoadApplied(t.Context())
	if err != nil || len(applied) != 0 {
		t.Fatalf("LoadApplied after non-tx Down: %+v, %v", applied, err)
	}
}

// ---------- fake database/sql/driver tests for timestamp wire formats & error paths ----------

type fakeSQLiteState struct {
	mu               sync.Mutex
	tableExists      bool
	records          []mkit.AppliedRecord
	rawTimeFormat    string // "", "bytes", "string", "bad"
	failExecContains string
	inTx             bool
	txTableExists    bool
	txRecords        []mkit.AppliedRecord
}

type fakeSQLiteConnector struct{ state *fakeSQLiteState }

func (c *fakeSQLiteConnector) Connect(context.Context) (driver.Conn, error) {
	return &fakeSQLiteConn{state: c.state}, nil
}
func (c *fakeSQLiteConnector) Driver() driver.Driver { return nil }

type fakeSQLiteConn struct{ state *fakeSQLiteState }

func (c *fakeSQLiteConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *fakeSQLiteConn) Close() error                        { return nil }
func (c *fakeSQLiteConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *fakeSQLiteConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	s := c.state
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inTx = true
	s.txTableExists = s.tableExists
	s.txRecords = slices.Clone(s.records)
	return &fakeSQLiteTx{state: s}, nil
}

func (c *fakeSQLiteConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	s := c.state
	s.mu.Lock()
	defer s.mu.Unlock()

	if strings.Contains(query, "sqlite_master") {
		if len(args) != 1 || args[0].Value != "mkit_migrations" {
			return nil, fmt.Errorf("unexpected sqlite_master args: %+v", args)
		}
		exists := s.tableExists
		if s.inTx {
			exists = s.txTableExists
		}
		return &fakeSQLiteRows{cols: []string{"exists"}, rows: [][]driver.Value{{exists}}}, nil
	}

	if strings.Contains(query, `FROM "mkit_migrations"`) {
		recs := s.records
		if s.inTx {
			recs = s.txRecords
		}
		rows := make([][]driver.Value, len(recs))
		for i, r := range recs {
			var ts driver.Value = r.AppliedAt
			switch s.rawTimeFormat {
			case "bytes":
				ts = []byte(r.AppliedAt.UTC().Format("2006-01-02 15:04:05.999999"))
			case "string":
				ts = r.AppliedAt.UTC().Format(time.RFC3339Nano)
			case "bad":
				ts = "not-a-timestamp"
			}
			rows[i] = []driver.Value{r.Version, r.Name, r.Checksum, ts}
		}
		return &fakeSQLiteRows{cols: []string{"version", "name", "checksum", "applied_at"}, rows: rows}, nil
	}
	return &fakeSQLiteRows{}, nil
}

func (c *fakeSQLiteConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	s := c.state
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failExecContains != "" && strings.Contains(query, s.failExecContains) {
		return nil, errors.New("injected exec failure")
	}
	return driver.RowsAffected(1), nil
}

type fakeSQLiteTx struct{ state *fakeSQLiteState }

func (t *fakeSQLiteTx) Commit() error {
	s := t.state
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tableExists = s.txTableExists
	s.records = s.txRecords
	s.inTx = false
	return nil
}

func (t *fakeSQLiteTx) Rollback() error {
	s := t.state
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inTx = false
	return nil
}

type fakeSQLiteRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *fakeSQLiteRows) Columns() []string { return r.cols }
func (r *fakeSQLiteRows) Close() error      { return nil }
func (r *fakeSQLiteRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestProviderTimestampWireFormats(t *testing.T) {
	want := time.Date(2026, 6, 15, 10, 30, 45, 123456000, time.UTC)

	for _, mode := range []string{"", "bytes", "string"} {
		t.Run("format="+mode, func(t *testing.T) {
			st := &fakeSQLiteState{
				tableExists:   true,
				rawTimeFormat: mode,
				records: []mkit.AppliedRecord{{
					Version:   "0001",
					Name:      "init",
					Checksum:  "abc",
					AppliedAt: want,
				}},
			}
			db := sql.OpenDB(&fakeSQLiteConnector{state: st})
			defer func() { _ = db.Close() }()
			prov, err := sqlite.NewProvider(db)
			if err != nil {
				t.Fatalf("NewProvider: %v", err)
			}
			recs, err := prov.LoadApplied(t.Context())
			if err != nil {
				t.Fatalf("LoadApplied(%s): %v", mode, err)
			}
			if len(recs) != 1 || !recs[0].AppliedAt.Equal(want) {
				t.Fatalf("got %+v, want AppliedAt=%v", recs, want)
			}
		})
	}

	t.Run("unrecognized timestamp returns ErrMigrationFailed", func(t *testing.T) {
		st := &fakeSQLiteState{
			tableExists:   true,
			rawTimeFormat: "bad",
			records:       []mkit.AppliedRecord{{Version: "0001", Name: "init", Checksum: "abc", AppliedAt: want}},
		}
		db := sql.OpenDB(&fakeSQLiteConnector{state: st})
		defer func() { _ = db.Close() }()
		prov, _ := sqlite.NewProvider(db)
		if _, err := prov.LoadApplied(t.Context()); !errors.Is(err, mkit.ErrMigrationFailed) {
			t.Fatalf("got %v, want ErrMigrationFailed", err)
		}
	})
}
