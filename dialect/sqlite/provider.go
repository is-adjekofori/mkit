package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/is-adjekofori/mkit"
)

const migrationsTable = "mkit_migrations"

// Provider implements [mkit.Provider] for SQLite 3.35+ over any standard-library
// [*sql.DB] connection pool (for example, opened via modernc.org/sqlite or
// github.com/mattn/go-sqlite3).
//
// Provider embeds the SQLite [mkit.Dialect], keeps applied migration history in
// an internal "mkit_migrations" table, runs read-only checks without mutating
// the database, and lazily creates the tracking table on the first applied
// migration.
//
// Whenever a migration requires an automatic SQLite table rebuild and
// PRAGMA foreign_keys is enabled on the connection, Provider follows SQLite's
// official 12-step rebuild discipline on a single pinned connection: disabling
// foreign_keys before starting the transaction, running PRAGMA foreign_key_check
// prior to commit (rolling back atomically on any violation), and restoring
// PRAGMA foreign_keys = ON after the transaction completes.
type Provider struct {
	dialect
	db *sql.DB
}

// NewProvider validates db and returns a ready-to-use SQLite [Provider].
func NewProvider(db *sql.DB) (*Provider, error) {
	if db == nil {
		return nil, errors.New("mkit/dialect/sqlite: nil database handle")
	}
	return &Provider{db: db}, nil
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func tableExists(ctx context.Context, q queryRower, tableName string) (bool, error) {
	const query = `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?);`
	var exists bool
	if err := q.QueryRowContext(ctx, query, tableName).Scan(&exists); err != nil {
		return false, fmt.Errorf("%w: check tracking table %q: %v", mkit.ErrMigrationFailed, tableName, err)
	}
	return exists, nil
}

func pragmaForeignKeysEnabled(ctx context.Context, q queryRower) (bool, error) {
	var enabled int
	if err := q.QueryRowContext(ctx, "PRAGMA foreign_keys;").Scan(&enabled); err != nil {
		return false, fmt.Errorf("%w: query PRAGMA foreign_keys: %v", mkit.ErrMigrationFailed, err)
	}
	return enabled != 0, nil
}

func checkForeignKeys(ctx context.Context, q querier) error {
	rows, err := q.QueryContext(ctx, "PRAGMA foreign_key_check;")
	if err != nil {
		return fmt.Errorf("%w: run PRAGMA foreign_key_check: %v", mkit.ErrMigrationFailed, err)
	}
	defer rows.Close()

	if rows.Next() {
		var tbl string
		var rowid sql.NullInt64
		var parent string
		var fkid int
		if err := rows.Scan(&tbl, &rowid, &parent, &fkid); err != nil {
			return fmt.Errorf("%w: foreign key violation detected after table rebuild (scan detail failed: %v)", mkit.ErrMigrationFailed, err)
		}
		if rowid.Valid {
			return fmt.Errorf("%w: foreign key violation after table rebuild: table %q rowid %d references %q (fkid %d)", mkit.ErrMigrationFailed, tbl, rowid.Int64, parent, fkid)
		}
		return fmt.Errorf("%w: foreign key violation after table rebuild: table %q references %q (fkid %d)", mkit.ErrMigrationFailed, tbl, parent, fkid)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%w: iterate PRAGMA foreign_key_check: %v", mkit.ErrMigrationFailed, err)
	}
	return nil
}

type migrationsTableMigrator struct{}

func (migrationsTableMigrator) Migrate(t *mkit.TableBuilder) {
	t.TableName(migrationsTable)
	t.StringColumn("version").PrimaryKey().NotNull()
	t.StringColumn("name").NotNull()
	t.StringColumn("checksum").NotNull()
	t.DateTimeColumn("applied_at").NotNull()
}

func (p *Provider) renderCreateTrackingTable() ([]string, error) {
	schema, err := mkit.Collect(migrationsTableMigrator{})
	if err != nil {
		return nil, fmt.Errorf("%w: build tracking table schema: %v", mkit.ErrMigrationFailed, err)
	}
	tbl := schema.Tables[0]
	cl := &mkit.Changelog{
		Version: mkit.ChangelogVersion,
		Operations: []mkit.Operation{{
			Type:     mkit.OpCreateTable,
			Table:    tbl.Name,
			TableDef: tbl,
		}},
	}
	return p.RenderUp(cl, &mkit.Schema{Version: mkit.SchemaVersion})
}

// LoadApplied returns all previously applied migration records from SQLite.
// It is strictly read-only: if the internal tracking table does not yet exist,
// LoadApplied returns (nil, nil) without creating it.
func (p *Provider) LoadApplied(ctx context.Context) ([]mkit.AppliedRecord, error) {
	exists, err := tableExists(ctx, p.db, migrationsTable)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}

	query := fmt.Sprintf(
		"SELECT %s, %s, %s, %s FROM %s ORDER BY %s ASC",
		p.quoteIdent("version"),
		p.quoteIdent("name"),
		p.quoteIdent("checksum"),
		p.quoteIdent("applied_at"),
		p.quoteIdent(migrationsTable),
		p.quoteIdent("version"),
	)

	rows, err := p.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("%w: query tracking table %q: %v", mkit.ErrMigrationFailed, migrationsTable, err)
	}
	defer rows.Close()

	var out []mkit.AppliedRecord
	for rows.Next() {
		var rec mkit.AppliedRecord
		var rawTime any
		if err := rows.Scan(&rec.Version, &rec.Name, &rec.Checksum, &rawTime); err != nil {
			return nil, fmt.Errorf("%w: scan tracking row: %v", mkit.ErrMigrationFailed, err)
		}
		t, err := parseAppliedTime(rawTime)
		if err != nil {
			return nil, fmt.Errorf("%w: parse applied_at for version %q: %v", mkit.ErrMigrationFailed, rec.Version, err)
		}
		rec.AppliedAt = t
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: iterate tracking rows: %v", mkit.ErrMigrationFailed, err)
	}
	return out, nil
}

// ApplyUp renders and executes the upward SQL for cl (relative to prev) and
// persists record. By default statements run inside a single transaction,
// lazily creating the internal tracking table if it does not yet exist. When
// cl.IsTransactional() is false, statements execute sequentially outside a
// transaction on a single pinned connection.
func (p *Provider) ApplyUp(ctx context.Context, cl *mkit.Changelog, prev *mkit.Schema, record mkit.AppliedRecord) ([]string, error) {
	stmts, hasRebuild, err := p.renderUpWithMeta(cl, prev)
	if err != nil {
		return nil, fmt.Errorf("mkit/dialect/sqlite: render up %s (%s): %w", record.Version, record.Name, err)
	}

	if !cl.IsTransactional() {
		return p.applyUpNonTx(ctx, stmts, hasRebuild, record)
	}

	if hasRebuild {
		return p.applyUpTxRebuild(ctx, stmts, record)
	}

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: begin tx for %s (%s): %v", mkit.ErrMigrationFailed, record.Version, record.Name, err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := p.execUpInTx(ctx, tx, stmts, false, record); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("%w: commit %s (%s): %v", mkit.ErrMigrationFailed, record.Version, record.Name, err)
	}
	return stmts, nil
}

func (p *Provider) applyUpTxRebuild(ctx context.Context, stmts []string, record mkit.AppliedRecord) ([]string, error) {
	conn, err := p.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: acquire connection for %s (%s): %v", mkit.ErrMigrationFailed, record.Version, record.Name, err)
	}
	defer func() { _ = conn.Close() }()

	fkWasOn, err := pragmaForeignKeysEnabled(ctx, conn)
	if err != nil {
		return nil, err
	}
	if fkWasOn {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF;"); err != nil {
			return nil, fmt.Errorf("%w: disable foreign_keys for rebuild %s (%s): %v", mkit.ErrMigrationFailed, record.Version, record.Name, err)
		}
		// LIFO defer order guarantees tx.Rollback() completes before restoring
		// PRAGMA foreign_keys = ON outside the transaction, and before conn.Close().
		defer func() {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA foreign_keys = ON;")
		}()
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: begin tx for %s (%s): %v", mkit.ErrMigrationFailed, record.Version, record.Name, err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := p.execUpInTx(ctx, tx, stmts, fkWasOn, record); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("%w: commit %s (%s): %v", mkit.ErrMigrationFailed, record.Version, record.Name, err)
	}
	return stmts, nil
}

func (p *Provider) execUpInTx(ctx context.Context, tx *sql.Tx, stmts []string, verifyFKs bool, record mkit.AppliedRecord) error {
	exists, err := tableExists(ctx, tx, migrationsTable)
	if err != nil {
		return err
	}
	if !exists {
		bootstrapStmts, err := p.renderCreateTrackingTable()
		if err != nil {
			return err
		}
		for i, stmt := range bootstrapStmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("%w: create tracking table %q statement #%d: %v\nSQL:\n%s", mkit.ErrMigrationFailed, migrationsTable, i+1, err, stmt)
			}
		}
	}

	for i, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("%w: apply %s (%s) statement #%d: %v\nSQL:\n%s", mkit.ErrMigrationFailed, record.Version, record.Name, i+1, err, stmt)
		}
	}

	if verifyFKs {
		if err := checkForeignKeys(ctx, tx); err != nil {
			return err
		}
	}

	appliedAt := record.AppliedAt
	if appliedAt.IsZero() {
		appliedAt = time.Now().UTC()
	}

	insertSQL := fmt.Sprintf(
		"INSERT INTO %s (%s, %s, %s, %s) VALUES (?, ?, ?, ?)",
		p.quoteIdent(migrationsTable),
		p.quoteIdent("version"),
		p.quoteIdent("name"),
		p.quoteIdent("checksum"),
		p.quoteIdent("applied_at"),
	)
	if _, err := tx.ExecContext(ctx, insertSQL, record.Version, record.Name, record.Checksum, appliedAt.UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("%w: record version %s (%s): %v", mkit.ErrMigrationFailed, record.Version, record.Name, err)
	}
	return nil
}

// ApplyDown infers and executes the downward (rollback) SQL for cl (relative to
// prev) and deletes the tracking row for version. By default statements run
// inside a single transaction; when cl.IsTransactional() is false, statements
// execute sequentially outside a transaction on a single pinned connection.
func (p *Provider) ApplyDown(ctx context.Context, cl *mkit.Changelog, prev *mkit.Schema, version string) ([]string, error) {
	stmts, hasRebuild, err := p.renderDownWithMeta(cl, prev)
	if err != nil {
		return nil, fmt.Errorf("mkit/dialect/sqlite: render down %s: %w", version, err)
	}

	if !cl.IsTransactional() {
		return p.applyDownNonTx(ctx, stmts, hasRebuild, version)
	}

	if hasRebuild {
		return p.applyDownTxRebuild(ctx, stmts, version)
	}

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: begin rollback tx for %s: %v", mkit.ErrMigrationFailed, version, err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := p.execDownInTx(ctx, tx, stmts, false, version); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("%w: commit rollback %s: %v", mkit.ErrMigrationFailed, version, err)
	}
	return stmts, nil
}

func (p *Provider) applyDownTxRebuild(ctx context.Context, stmts []string, version string) ([]string, error) {
	conn, err := p.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: acquire connection for rollback %s: %v", mkit.ErrMigrationFailed, version, err)
	}
	defer func() { _ = conn.Close() }()

	fkWasOn, err := pragmaForeignKeysEnabled(ctx, conn)
	if err != nil {
		return nil, err
	}
	if fkWasOn {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF;"); err != nil {
			return nil, fmt.Errorf("%w: disable foreign_keys for rollback rebuild %s: %v", mkit.ErrMigrationFailed, version, err)
		}
		defer func() {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA foreign_keys = ON;")
		}()
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: begin rollback tx for %s: %v", mkit.ErrMigrationFailed, version, err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := p.execDownInTx(ctx, tx, stmts, fkWasOn, version); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("%w: commit rollback %s: %v", mkit.ErrMigrationFailed, version, err)
	}
	return stmts, nil
}

func (p *Provider) execDownInTx(ctx context.Context, tx *sql.Tx, stmts []string, verifyFKs bool, version string) error {
	for i, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("%w: rollback %s statement #%d: %v\nSQL:\n%s", mkit.ErrMigrationFailed, version, i+1, err, stmt)
		}
	}

	if verifyFKs {
		if err := checkForeignKeys(ctx, tx); err != nil {
			return err
		}
	}

	deleteSQL := fmt.Sprintf(
		"DELETE FROM %s WHERE %s = ?",
		p.quoteIdent(migrationsTable),
		p.quoteIdent("version"),
	)
	if _, err := tx.ExecContext(ctx, deleteSQL, version); err != nil {
		return fmt.Errorf("%w: delete tracking row for %s: %v", mkit.ErrMigrationFailed, version, err)
	}
	return nil
}

func (p *Provider) applyUpNonTx(ctx context.Context, stmts []string, hasRebuild bool, record mkit.AppliedRecord) ([]string, error) {
	conn, err := p.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: acquire connection for non-transactional %s (%s): %v", mkit.ErrMigrationFailed, record.Version, record.Name, err)
	}
	defer func() { _ = conn.Close() }()

	fkWasOn := false
	if hasRebuild {
		fkWasOn, err = pragmaForeignKeysEnabled(ctx, conn)
		if err != nil {
			return nil, err
		}
		if fkWasOn {
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF;"); err != nil {
				return nil, fmt.Errorf("%w: disable foreign_keys for non-transactional rebuild %s (%s): %v", mkit.ErrMigrationFailed, record.Version, record.Name, err)
			}
			defer func() {
				_, _ = conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA foreign_keys = ON;")
			}()
		}
	}

	exists, err := tableExists(ctx, conn, migrationsTable)
	if err != nil {
		return nil, err
	}
	if !exists {
		bootstrapStmts, err := p.renderCreateTrackingTable()
		if err != nil {
			return nil, err
		}
		for i, stmt := range bootstrapStmts {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				return nil, fmt.Errorf("%w: create tracking table %q statement #%d: %v\nSQL:\n%s", mkit.ErrMigrationFailed, migrationsTable, i+1, err, stmt)
			}
		}
	}

	for i, stmt := range stmts {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return nil, fmt.Errorf("%w: apply %s (%s) (non-transactional) statement #%d: %v\nSQL:\n%s", mkit.ErrMigrationFailed, record.Version, record.Name, i+1, err, stmt)
		}
	}

	if fkWasOn {
		if err := checkForeignKeys(ctx, conn); err != nil {
			return nil, err
		}
	}

	appliedAt := record.AppliedAt
	if appliedAt.IsZero() {
		appliedAt = time.Now().UTC()
	}

	insertSQL := fmt.Sprintf(
		"INSERT INTO %s (%s, %s, %s, %s) VALUES (?, ?, ?, ?)",
		p.quoteIdent(migrationsTable),
		p.quoteIdent("version"),
		p.quoteIdent("name"),
		p.quoteIdent("checksum"),
		p.quoteIdent("applied_at"),
	)
	if _, err := conn.ExecContext(ctx, insertSQL, record.Version, record.Name, record.Checksum, appliedAt.UTC().Format(time.RFC3339Nano)); err != nil {
		return nil, fmt.Errorf("%w: record version %s (%s): %v", mkit.ErrMigrationFailed, record.Version, record.Name, err)
	}
	return stmts, nil
}

func (p *Provider) applyDownNonTx(ctx context.Context, stmts []string, hasRebuild bool, version string) ([]string, error) {
	conn, err := p.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: acquire connection for non-transactional rollback %s: %v", mkit.ErrMigrationFailed, version, err)
	}
	defer func() { _ = conn.Close() }()

	fkWasOn := false
	if hasRebuild {
		fkWasOn, err = pragmaForeignKeysEnabled(ctx, conn)
		if err != nil {
			return nil, err
		}
		if fkWasOn {
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF;"); err != nil {
				return nil, fmt.Errorf("%w: disable foreign_keys for non-transactional rollback rebuild %s: %v", mkit.ErrMigrationFailed, version, err)
			}
			defer func() {
				_, _ = conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA foreign_keys = ON;")
			}()
		}
	}

	for i, stmt := range stmts {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return nil, fmt.Errorf("%w: rollback %s (non-transactional) statement #%d: %v\nSQL:\n%s", mkit.ErrMigrationFailed, version, i+1, err, stmt)
		}
	}

	if fkWasOn {
		if err := checkForeignKeys(ctx, conn); err != nil {
			return nil, err
		}
	}

	deleteSQL := fmt.Sprintf(
		"DELETE FROM %s WHERE %s = ?",
		p.quoteIdent(migrationsTable),
		p.quoteIdent("version"),
	)
	if _, err := conn.ExecContext(ctx, deleteSQL, version); err != nil {
		return nil, fmt.Errorf("%w: delete tracking row for %s: %v", mkit.ErrMigrationFailed, version, err)
	}
	return stmts, nil
}

var appliedTimeLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02 15:04:05.999999999+00:00",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05",
}

func parseAppliedTime(src any) (time.Time, error) {
	switch v := src.(type) {
	case nil:
		return time.Time{}, nil
	case time.Time:
		return v.UTC(), nil
	case []byte:
		return parseTimeString(string(v))
	case string:
		return parseTimeString(v)
	default:
		return time.Time{}, fmt.Errorf("unsupported timestamp type %T", src)
	}
}

func parseTimeString(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	for _, layout := range appliedTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized timestamp %q", s)
}
