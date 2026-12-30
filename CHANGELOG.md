# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added
- Standalone Go module `github.com/is-adjekofori/mkit` extracted from `github.com/is-adjekofori/gokit` with full commit history preserved.
- Core `mkit` package (zero `database/sql` dependency): declarative `Migrator` schema builder (`*TableBuilder`, `*ColumnBuilder`, `*ForeignKeyBuilder`, fluent `*IndexBuilder`), generated columns (`GeneratedStored`, `GeneratedVirtual`, `GeneratedIdentity`), partial/covering/expression/ordered/method/`NULLS NOT DISTINCT` indexes, upward-only editable YAML changelogs, interactive `RenameResolver` + `Diff`, `Apply`/`Replay`/`StepChangelog`, `OpRawSQL` (`type: raw_sql` with optional `dialect` guard and three-state `down` / `ErrIrreversibleMigration`), top-level `transactional: false`, `GenerateEmpty`, offline `Preview`/`PreviewDir`, offline drift detection (`CheckDrift`/`CheckDriftDir`/`DriftReport`), `Dialect` & `Provider` contracts, and `Runner` (`NewRunner`, `NewRunnerFS`, `Register`, `CheckSync`, `CheckDBSync`).
- `postgres` subpackage (`github.com/is-adjekofori/mkit/postgres`): PostgreSQL `Dialect` and SQL-driver-free `Provider` over `*sql.DB` with read-only `LoadApplied`, lazy atomic `"mkit_migrations"` bootstrap, non-transactional execution on a pinned `*sql.Conn`, generated column transitions (PG 17+ `SET EXPRESSION AS`, PG 13+ `DROP EXPRESSION`, warned recreation preserving dependent constraints/indexes), advanced index rendering/validation, and `raw_sql` execution.
- `cmd/mkit` CLI (`init`, `inspect [--verbose]`, `generate <name> [--empty] [--dry-run] [--no-prompt]`, `preview <version> [--down]`, `check [--db] [--verbose]`, `up [--steps N]`, `down [steps]`, `status`) with bundled pure-Go `pgx/v5/stdlib` PostgreSQL execution and optional `--provider-import` custom provider harness support.
- User-facing Agent Skill under `.agents/skills/mkit/` installable via `npx skills add is-adjekofori/mkit`.
