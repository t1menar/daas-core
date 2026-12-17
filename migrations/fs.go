// Package migrations хранит SQL golang-migrate, вкомпилированный в процесс core.
package migrations

import "embed"

// FS содержит up и down файлы первой миграции.
//
//go:embed 000001_init.up.sql
//go:embed 000001_init.down.sql
var FS embed.FS
