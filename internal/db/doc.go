// Package db provides mom's SQLite connection layer: driver selection,
// pragma configuration, and an FTS5 availability probe. It does not define
// any schema tables — that is handled by the migration framework built on
// top of this package (see MOM_IMPLEMENTATION_PLAN_v2.md §12).
//
// Driver choice: modernc.org/sqlite, a pure-Go, cgo-free implementation
// with FTS5 compiled in by default. mattn/go-sqlite3 requires cgo and an
// explicit FTS5 build tag, which complicates cross-compilation and breaks
// the "single static binary, easy distribution" goal from
// MOM_IMPLEMENTATION_PLAN_v2.md §29. modernc.org/sqlite registers itself
// under the database/sql driver name "sqlite".
package db
