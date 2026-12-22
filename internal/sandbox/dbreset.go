package sandbox

import (
	"context"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
)

var sqlIdentRe = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// ValidateSQLIdent ensures database/role identifiers cannot carry SQL injection.
func ValidateSQLIdent(ident string) error {
	if !sqlIdentRe.MatchString(ident) {
		return fmt.Errorf("invalid SQL identifier %q", ident)
	}
	return nil
}

// BuildCloneFromTemplateSQL validates identifiers and returns statements to reset targetDB from templateDB.
func BuildCloneFromTemplateSQL(targetDB, templateDB string) ([]string, error) {
	if err := ValidateSQLIdent(targetDB); err != nil {
		return nil, err
	}
	if err := ValidateSQLIdent(templateDB); err != nil {
		return nil, err
	}
	if targetDB == templateDB {
		return nil, fmt.Errorf("target database and template database must differ (%q)", targetDB)
	}
	return []string{
		fmt.Sprintf(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '%s' AND pid <> pg_backend_pid()`, targetDB),
		fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, targetDB),
		fmt.Sprintf(`CREATE DATABASE "%s" TEMPLATE "%s"`, targetDB, templateDB),
	}, nil
}

// CloneFromTemplate replaces targetDB with a fresh clone of templateDB over an admin connection.
func CloneFromTemplate(ctx context.Context, adminDSN, targetDB, templateDB string) error {
	stmts, err := BuildCloneFromTemplateSQL(targetDB, templateDB)
	if err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		return fmt.Errorf("connect admin postgres: %w", err)
	}
	defer conn.Close(ctx)

	for _, sql := range stmts {
		if _, err := conn.Exec(ctx, sql); err != nil {
			return fmt.Errorf("template reset step failed (%s): %w", sql, err)
		}
	}
	return nil
}
