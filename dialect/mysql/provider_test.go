package mysql_test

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
	"time"

	"github.com/is-adjekofori/mkit"
	"github.com/is-adjekofori/mkit/dialect/mysql"
)

// fakeMySQLState simulates MySQL tracking-table state, timestamp wire formats
// (time.Time, []byte, string), and tx commit/rollback behind database/sql/driver.
type fakeMySQLState struct {
	mu               sync.Mutex
	tableExists      bool
	records          []mkit.AppliedRecord
	rawTimeFormat    string // "", "bytes", "string"
	events           []string
	failExecContains string
	failSelectErr    error

	inTx          bool
	txTableExists bool
	txRecords     []mkit.AppliedRecord
}

type fakeMySQLConnector struct {
	state *fakeMySQLState
}

func (c *fakeMySQLConnector) Connect(context.Context) (driver.Conn, error) {
	return &fakeMySQLConn{state: c.state}, nil
}

func (c *fakeMySQLConnector) Driver() driver.Driver { return nil }

type fakeMySQLConn struct {
	state *fakeMySQLState
}

func (c *fakeMySQLConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *fakeMySQLConn) Close() error                        { return nil }
func (c *fakeMySQLConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *fakeMySQLConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	s := c.state
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inTx = true
	s.txTableExists = s.tableExists
	s.txRecords = slices.Clone(s.records)
	s.events = append(s.events, "BEGIN")
	return &fakeMySQLTx{state: s}, nil
}

func (c *fakeMySQLConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	s := c.state
	s.mu.Lock()
	defer s.mu.Unlock()

	s.events = append(s.events, "QUERY: "+query)

	if strings.Contains(query, "information_schema.tables") {
		if !strings.Contains(query, "table_schema = DATABASE()") || !strings.Contains(query, "table_name = ?") {
			return nil, fmt.Errorf("unexpected tableExists query: %s", query)
		}
		if len(args) != 1 || args[0].Value != "mkit_migrations" {
			return nil, fmt.Errorf("unexpected tableExists args: %+v", args)
		}
		exists := s.tableExists
		if s.inTx {
			exists = s.txTableExists
		}
		return &fakeMySQLRows{
			cols: []string{"exists"},
			rows: [][]driver.Value{{exists}},
		}, nil
	}

	if strings.Contains(query, "FROM `mkit_migrations`") {
		if s.failSelectErr != nil {
			return nil, s.failSelectErr
		}
		recs := s.records
		if s.inTx {
			recs = s.txRecords
		}
		rows := make([][]driver.Value, len(recs))
		for i, r := range recs {
			var ts driver.Value = r.AppliedAt
			switch s.rawTimeFormat {
			case "bytes":
				ts = []byte(r.AppliedAt.UTC().Format("2006-01-02 15:04:05.000000"))
			case "string":
				ts = r.AppliedAt.UTC().Format("2006-01-02 15:04:05")
			}
			rows[i] = []driver.Value{r.Version, r.Name, r.Checksum, ts}
		}
		return &fakeMySQLRows{
			cols: []string{"version", "name", "checksum", "applied_at"},
			rows: rows,
		}, nil
	}

	return nil, fmt.Errorf("unexpected query: %s", query)
}

func (c *fakeMySQLConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	s := c.state
	s.mu.Lock()
	defer s.mu.Unlock()

	s.events = append(s.events, "EXEC: "+query)

	if s.failExecContains != "" && strings.Contains(query, s.failExecContains) {
		return nil, errors.New("simulated mysql execution error")
	}

	if strings.HasPrefix(query, "CREATE TABLE `mkit_migrations`") {
		if s.inTx {
			s.txTableExists = true
		} else {
			s.tableExists = true
		}
		return driver.RowsAffected(0), nil
	}

	if strings.HasPrefix(query, "INSERT INTO `mkit_migrations`") {
		if !strings.Contains(query, "VALUES (?, ?, ?, ?)") {
			return nil, fmt.Errorf("expected ? placeholders in INSERT: %s", query)
		}
		if len(args) != 4 {
			return nil, fmt.Errorf("expected 4 INSERT args, got %d", len(args))
		}
		rec := mkit.AppliedRecord{
			Version:   args[0].Value.(string),
			Name:      args[1].Value.(string),
			Checksum:  args[2].Value.(string),
			AppliedAt: args[3].Value.(time.Time),
		}
		if s.inTx {
			s.txRecords = append(s.txRecords, rec)
		} else {
			s.records = append(s.records, rec)
		}
		return driver.RowsAffected(1), nil
	}

	if strings.HasPrefix(query, "DELETE FROM `mkit_migrations`") {
		if !strings.Contains(query, "WHERE `version` = ?") {
			return nil, fmt.Errorf("expected ? placeholder in DELETE: %s", query)
		}
		if len(args) != 1 {
			return nil, fmt.Errorf("expected 1 DELETE arg, got %d", len(args))
		}
		ver := args[0].Value.(string)
		if s.inTx {
			s.txRecords = slices.DeleteFunc(s.txRecords, func(r mkit.AppliedRecord) bool {
				return r.Version == ver
			})
		} else {
			s.records = slices.DeleteFunc(s.records, func(r mkit.AppliedRecord) bool {
				return r.Version == ver
			})
		}
		return driver.RowsAffected(1), nil
	}

	return driver.RowsAffected(0), nil
}

type fakeMySQLTx struct {
	state *fakeMySQLState
}

func (t *fakeMySQLTx) Commit() error {
	s := t.state
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tableExists = s.txTableExists
	s.records = slices.Clone(s.txRecords)
	s.inTx = false
	s.events = append(s.events, "COMMIT")
	return nil
}

func (t *fakeMySQLTx) Rollback() error {
	s := t.state
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inTx = false
	s.txTableExists = false
	s.txRecords = nil
	s.events = append(s.events, "ROLLBACK")
	return nil
}

type fakeMySQLRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *fakeMySQLRows) Columns() []string { return r.cols }
func (r *fakeMySQLRows) Close() error      { return nil }
func (r *fakeMySQLRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func openFakeMySQLDB(t *testing.T) (*sql.DB, *fakeMySQLState) {
	t.Helper()
	state := &fakeMySQLState{}
	db := sql.OpenDB(&fakeMySQLConnector{state: state})
	t.Cleanup(func() { _ = db.Close() })
	return db, state
}

func TestNewProvider_NilDB(t *testing.T) {
	if _, err := mysql.NewProvider(nil); err == nil {
		t.Fatal("expected error for nil *sql.DB")
	}
}

func TestProvider_LoadAppliedLazyBootstrapApplyUpDownAndRollback(t *testing.T) {
	ctx := context.Background()
	db, state := openFakeMySQLDB(t)

	provider, err := mysql.NewProvider(db)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	if provider.Name() != "mysql" {
		t.Fatalf("Name() = %q, want mysql", provider.Name())
	}

	// 1. Fresh DB: LoadApplied checks information_schema, returns nil without DDL.
	recs, err := provider.LoadApplied(ctx)
	if err != nil || len(recs) != 0 {
		t.Fatalf("LoadApplied(fresh) = (%+v, %v), want empty", recs, err)
	}
	if state.tableExists {
		t.Fatal("LoadApplied must not create mkit_migrations")
	}

	v1Schema := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey().AutoIncrement(false)
		t.StringColumn("email").NotNull().MaxLen(255)
	}))
	cl1, err := mkit.Diff(nil, v1Schema, nil)
	if err != nil {
		t.Fatalf("Diff v1: %v", err)
	}

	// 2. Failure during first ApplyUp rolls back transaction and surfaces ErrMigrationFailed.
	state.failExecContains = "CREATE TABLE `users`"
	_, err = provider.ApplyUp(ctx, cl1, &mkit.Schema{Version: mkit.SchemaVersion}, mkit.AppliedRecord{
		Version:  "0001",
		Name:     "init",
		Checksum: "abc",
	})
	if !errors.Is(err, mkit.ErrMigrationFailed) {
		t.Fatalf("ApplyUp(failed) = %v, want ErrMigrationFailed", err)
	}
	if state.tableExists || len(state.records) != 0 {
		t.Fatalf("expected rollback on failure: tableExists=%v records=%+v", state.tableExists, state.records)
	}
	state.failExecContains = ""
	state.events = nil

	// 3. First ApplyUp lazily creates mkit_migrations, runs CREATE TABLE `users`, inserts 0001, and commits.
	appliedAt := time.Date(2026, 12, 30, 12, 34, 56, 0, time.UTC)
	stmts, err := provider.ApplyUp(ctx, cl1, &mkit.Schema{Version: mkit.SchemaVersion}, mkit.AppliedRecord{
		Version:   "0001",
		Name:      "init",
		Checksum:  "sha256-0001",
		AppliedAt: appliedAt,
	})
	if err != nil {
		t.Fatalf("ApplyUp(0001) failed: %v", err)
	}
	if len(stmts) != 1 || !strings.Contains(stmts[0], "CREATE TABLE `users`") {
		t.Fatalf("ApplyUp statements should only contain changelog DDL, got: %v", stmts)
	}
	if !state.tableExists || len(state.records) != 1 {
		t.Fatalf("expected tracking table + 1 record, got tableExists=%v records=%+v", state.tableExists, state.records)
	}
	joinedEvents := strings.Join(state.events, "\n")
	for _, want := range []string{
		"CREATE TABLE `mkit_migrations`",
		"`version` VARCHAR(255) NOT NULL",
		"`checksum` VARCHAR(128) NOT NULL",
		"`applied_at` DATETIME(6) NOT NULL",
		"ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;",
		"INSERT INTO `mkit_migrations` (`version`, `name`, `checksum`, `applied_at`) VALUES (?, ?, ?, ?)",
		"COMMIT",
	} {
		if !strings.Contains(joinedEvents, want) {
			t.Fatalf("SQL trace missing %q:\n%s", want, joinedEvents)
		}
	}

	// 4. LoadApplied parses time.Time, []byte, and string timestamps cleanly (parseTime=true and false).
	for _, mode := range []string{"", "bytes", "string"} {
		state.rawTimeFormat = mode
		recs, err = provider.LoadApplied(ctx)
		if err != nil || len(recs) != 1 || recs[0].Version != "0001" || recs[0].Checksum != "sha256-0001" || !recs[0].AppliedAt.Equal(appliedAt) {
			t.Fatalf("LoadApplied(format=%q) = (%+v, %v), want appliedAt=%v", mode, recs, err, appliedAt)
		}
	}
	state.rawTimeFormat = ""

	// 5. Second ApplyUp MUST NOT recreate mkit_migrations.
	v2Schema := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey().AutoIncrement(false)
		t.StringColumn("email").NotNull().MaxLen(255)
		t.StringColumn("bio")
	}))
	cl2, err := mkit.Diff(v1Schema, v2Schema, nil)
	if err != nil {
		t.Fatalf("Diff v2: %v", err)
	}
	state.events = nil
	stmts2, err := provider.ApplyUp(ctx, cl2, v1Schema, mkit.AppliedRecord{
		Version:  "0002",
		Name:     "add_bio",
		Checksum: "sha256-0002",
	})
	if err != nil {
		t.Fatalf("ApplyUp(0002) failed: %v", err)
	}
	if len(stmts2) != 1 || stmts2[0] != "ALTER TABLE `users` ADD COLUMN `bio` TEXT;" {
		t.Fatalf("unexpected v2 stmts: %v", stmts2)
	}
	if strings.Contains(strings.Join(state.events, "\n"), "CREATE TABLE `mkit_migrations`") {
		t.Fatalf("second ApplyUp must not recreate mkit_migrations:\n%s", strings.Join(state.events, "\n"))
	}

	// 6. ApplyDown rolls back 0002 and deletes its tracking row.
	state.events = nil
	downStmts, err := provider.ApplyDown(ctx, cl2, v1Schema, "0002")
	if err != nil {
		t.Fatalf("ApplyDown(0002) failed: %v", err)
	}
	if len(downStmts) != 1 || downStmts[0] != "ALTER TABLE `users` DROP COLUMN `bio`;" {
		t.Fatalf("unexpected ApplyDown stmts: %v", downStmts)
	}
	if len(state.records) != 1 || state.records[0].Version != "0001" {
		t.Fatalf("expected only 0001 remaining after ApplyDown, got %+v", state.records)
	}
	downTrace := strings.Join(state.events, "\n")
	if !strings.Contains(downTrace, "DELETE FROM `mkit_migrations` WHERE `version` = ?") || !strings.Contains(downTrace, "COMMIT") {
		t.Fatalf("unexpected ApplyDown trace:\n%s", downTrace)
	}

	// 7. Query error surfaces ErrMigrationFailed without masking.
	state.failSelectErr = errors.New("unknown column checksum")
	if _, err := provider.LoadApplied(ctx); !errors.Is(err, mkit.ErrMigrationFailed) {
		t.Fatalf("LoadApplied(query err) = %v, want ErrMigrationFailed", err)
	}
}

func TestProvider_NonTransactionalAndIrreversible(t *testing.T) {
	ctx := context.Background()
	db, state := openFakeMySQLDB(t)

	provider, err := mysql.NewProvider(db)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}

	nonTx := false
	cl := &mkit.Changelog{
		Version:       mkit.ChangelogVersion,
		Name:          "optimize_users",
		Transactional: &nonTx,
		Operations: []mkit.Operation{{
			Type:    mkit.OpRawSQL,
			Dialect: "mysql",
			Up:      []string{"ALTER TABLE `users` ADD INDEX `idx_users_email` (`email`), ALGORITHM=INPLACE, LOCK=NONE;"},
			Down:    []string{"DROP INDEX `idx_users_email` ON `users`;"},
		}},
	}
	emptySchema := &mkit.Schema{Version: mkit.SchemaVersion}

	// 1. Failure mid-migration does NOT record the tracking row and mentions non-transactional.
	state.failExecContains = "ALGORITHM=INPLACE"
	_, err = provider.ApplyUp(ctx, cl, emptySchema, mkit.AppliedRecord{
		Version:  "0001",
		Name:     "optimize_users",
		Checksum: "sha-1",
	})
	if !errors.Is(err, mkit.ErrMigrationFailed) || !strings.Contains(err.Error(), "non-transactional") {
		t.Fatalf("ApplyUp(non-tx failed) = %v, want ErrMigrationFailed mentioning non-transactional", err)
	}
	if len(state.records) != 0 {
		t.Fatalf("expected zero tracking records after non-tx failure, got %+v", state.records)
	}
	if strings.Contains(strings.Join(state.events, "\n"), "BEGIN") {
		t.Fatalf("non-transactional ApplyUp must not start a transaction:\n%s", strings.Join(state.events, "\n"))
	}

	// 2. Successful non-transactional ApplyUp runs outside BEGIN/COMMIT and inserts tracking row.
	state.failExecContains = ""
	state.events = nil
	stmts, err := provider.ApplyUp(ctx, cl, emptySchema, mkit.AppliedRecord{
		Version:  "0001",
		Name:     "optimize_users",
		Checksum: "sha-1",
	})
	if err != nil {
		t.Fatalf("ApplyUp(non-tx): %v", err)
	}
	if len(stmts) != 1 || !strings.Contains(stmts[0], "ALGORITHM=INPLACE") {
		t.Fatalf("unexpected stmts: %v", stmts)
	}
	trace := strings.Join(state.events, "\n")
	if strings.Contains(trace, "BEGIN") || strings.Contains(trace, "COMMIT") {
		t.Fatalf("non-transactional ApplyUp must not use BEGIN/COMMIT:\n%s", trace)
	}
	if len(state.records) != 1 || state.records[0].Version != "0001" {
		t.Fatalf("expected 0001 recorded, got %+v", state.records)
	}

	// 3. Non-transactional ApplyDown runs outside BEGIN/COMMIT and removes tracking row.
	state.events = nil
	downStmts, err := provider.ApplyDown(ctx, cl, emptySchema, "0001")
	if err != nil {
		t.Fatalf("ApplyDown(non-tx): %v", err)
	}
	if len(downStmts) != 1 || downStmts[0] != "DROP INDEX `idx_users_email` ON `users`;" {
		t.Fatalf("unexpected downStmts: %v", downStmts)
	}
	downTrace := strings.Join(state.events, "\n")
	if strings.Contains(downTrace, "BEGIN") || strings.Contains(downTrace, "COMMIT") {
		t.Fatalf("non-transactional ApplyDown must not use BEGIN/COMMIT:\n%s", downTrace)
	}
	if len(state.records) != 0 {
		t.Fatalf("expected 0 records after ApplyDown, got %+v", state.records)
	}

	// 4. Irreversible raw_sql fails ApplyDown with ErrIrreversibleMigration without executing DB queries.
	irrev := &mkit.Changelog{
		Version: mkit.ChangelogVersion,
		Operations: []mkit.Operation{{
			Type: mkit.OpRawSQL,
			Up:   []string{"DELETE FROM `legacy`;"},
		}},
	}
	state.events = nil
	if _, err := provider.ApplyDown(ctx, irrev, emptySchema, "0002"); !errors.Is(err, mkit.ErrIrreversibleMigration) {
		t.Fatalf("ApplyDown(irreversible) = %v, want ErrIrreversibleMigration", err)
	}
	if len(state.events) != 0 {
		t.Fatalf("irreversible ApplyDown must not execute DB queries, got: %v", state.events)
	}
}
