package main

import (
	"database/sql"
	"fmt"
	"os"

	_ "github.com/mattn/go-sqlite3"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: m3-sql DB QUERY")
		os.Exit(2)
	}
	db, err := sql.Open("sqlite3", os.Args[1])
	if err != nil {
		fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(os.Args[2])
	if err != nil {
		fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		fatal(err)
	}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			fatal(err)
		}
		for i, val := range vals {
			if i > 0 {
				fmt.Print("\t")
			}
			fmt.Print(show(val))
		}
		fmt.Println()
	}
	if err := rows.Err(); err != nil {
		fatal(err)
	}
}

func show(val any) string {
	switch v := val.(type) {
	case nil:
		return ""
	case []byte:
		return string(v)
	default:
		return fmt.Sprint(v)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
