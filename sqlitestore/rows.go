package sqlitestore

import (
	"context"
	"database/sql"
)

// Queryer is a [Tx], or anything else with the query call of database/sql.
type Queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Each calls do for every row, and stops at its first error or when the context
// ends.
func Each(ctx context.Context, q Queryer, do func(*sql.Rows) error, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := do(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// All reads every row into a T.
func All[T any](ctx context.Context, q Queryer, scan func(*sql.Rows) (T, error), query string, args ...any) ([]T, error) {
	var all []T
	err := Each(ctx, q, func(r *sql.Rows) error {
		v, err := scan(r)
		all = append(all, v)
		return err
	}, query, args...)
	if err != nil {
		return nil, err
	}
	return all, nil
}

// One reads the first row into a T, and says whether there was one.
func One[T any](ctx context.Context, q Queryer, scan func(*sql.Rows) (T, error), query string, args ...any) (v T, found bool, err error) {
	var none T
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return none, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return none, false, rows.Err()
	}
	if v, err = scan(rows); err != nil {
		return none, false, err
	}
	return v, true, rows.Err()
}
