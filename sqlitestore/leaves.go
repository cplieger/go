package sqlitestore

import (
	"slices"
	"strings"
)

// LeavesOut says what a backup leaves out of a table: all its rows, or the values
// of some columns. It is for a library that writes rows elsewhere.
func (d *DB) LeavesOut(table string) (rows bool, columns []string) {
	for _, p := range d.parts {
		rows = rows || slices.Contains(p.NoBackup, table)
		for _, s := range p.Secret {
			if t, col, _ := strings.Cut(s, "."); t == table {
				columns = append(columns, col)
			}
		}
	}
	return rows, columns
}
