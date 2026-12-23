// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"cmp"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
)

// migrationsFS holds the forward-only migrations, "<version>_<description>.sql"
// with a 4-digit version so they sort in order. sqlc generates its code from the
// same directory (see sqlc.yaml), so schema and code can't drift apart.
//
//go:embed migrations/*.sql
var migrationsFS embed.FS

type migration struct {
	version int
	name    string
	sql     string
}

// runMigrations applies every migration above PRAGMA user_version, each in its own
// transaction. On an error the database stays at the last applied version.
func runMigrations(db *sql.DB) error {
	current, err := userVersion(db)
	if err != nil {
		return err
	}

	migrations, err := parseMigrations(migrationsFS)
	if err != nil {
		return err
	}

	// A newer runwisp wrote this database. We can't migrate it back, and reading
	// it could misread the schema, so refuse. Otherwise the loop below would skip
	// everything and return nil.
	maxKnown := 0
	for _, m := range migrations {
		if m.version > maxKnown {
			maxKnown = m.version
		}
	}
	if current > maxKnown {
		return fmt.Errorf("database schema version %d is newer than this binary supports (max %d); upgrade runwisp to open this data directory", current, maxKnown)
	}

	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		if err := applyMigration(db, m); err != nil {
			return fmt.Errorf("apply migration %s: %w", m.name, err)
		}
	}
	return nil
}

// applyMigration runs one migration and stamps user_version, atomically.
func applyMigration(db *sql.DB, m migration) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(m.sql); err != nil {
		_ = tx.Rollback()
		return err
	}
	// PRAGMA takes no bound parameters. m.version is an int from an embedded
	// filename, never user input.
	if _, err := tx.Exec("PRAGMA user_version = " + strconv.Itoa(m.version)); err != nil { //NOSONAR: go:S2077 — m.version is an int from an embedded filename; PRAGMA cannot be parameterized
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func userVersion(db *sql.DB) (int, error) {
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return 0, fmt.Errorf("read user_version: %w", err)
	}
	return v, nil
}

// parseMigrations returns the migrations in version order. A malformed name or a
// duplicate version is an error, so a wrongly added file fails at startup.
func parseMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read migrations dir: %w", err)
	}

	migrations := make([]migration, 0, len(entries))
	seen := make(map[int]string, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		version, err := parseMigrationVersion(e.Name())
		if err != nil {
			return nil, err
		}
		if other, dup := seen[version]; dup {
			return nil, fmt.Errorf("duplicate migration version %d: %s and %s", version, other, e.Name())
		}
		seen[version] = e.Name()

		body, err := fs.ReadFile(fsys, "migrations/"+e.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", e.Name(), err)
		}
		migrations = append(migrations, migration{version: version, name: e.Name(), sql: string(body)})
	}

	slices.SortFunc(migrations, func(a, b migration) int { return cmp.Compare(a.version, b.version) })
	return migrations, nil
}

// parseMigrationVersion turns "0002_add_run_labels.sql" into 2.
func parseMigrationVersion(name string) (int, error) {
	prefix, _, found := strings.Cut(name, "_")
	if !found {
		return 0, fmt.Errorf("migration %q must be named <version>_<description>.sql", name)
	}
	version, err := strconv.Atoi(prefix)
	if err != nil {
		return 0, fmt.Errorf("migration %q has a non-numeric version prefix: %w", name, err)
	}
	if version <= 0 {
		return 0, fmt.Errorf("migration %q must have a positive version prefix", name)
	}
	return version, nil
}
