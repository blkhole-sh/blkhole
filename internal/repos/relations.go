package repos

import (
	"context"
	"database/sql"
)

// loadNamedRelations splits ordered (id, name) rows into matching DTO arrays.
func loadNamedRelations(ctx context.Context, db *sql.DB, query string, parentID int) ([]int, []string, error) {
	rows, err := db.QueryContext(ctx, query, parentID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	ids, names := []int{}, []string{}
	for rows.Next() {
		var id int
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
		names = append(names, name)
	}
	return ids, names, rows.Err()
}
