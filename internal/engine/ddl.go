package engine

import (
	"regexp"
	"strings"
)

// DDL detection for the Flyway-style migration log. Only schema-changing statements are
// captured; DML (INSERT/UPDATE/DELETE) and grants are not.

var ddlKeywords = map[string]bool{"CREATE": true, "ALTER": true, "DROP": true, "TRUNCATE": true, "RENAME": true, "COMMENT": true}

// IsDDL reports whether the first statement of sqlText changes schema.
func IsDDL(sqlText string) bool {
	kw := firstKeyword(sqlText)
	return ddlKeywords[kw]
}

// Splits leading words for description derivation.
var ddlWordRE = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_$.]*|\S`)

// DDLDescription derives a Flyway-friendly description from the first DDL statement,
// e.g. "CREATE TABLE IF NOT EXISTS app.users (...)" -> "create_table_users",
// "ALTER TABLE users ADD COLUMN email TEXT" -> "alter_table_users_add_column_email".
func DDLDescription(sqlText string) string {
	stmt := firstStatement(sqlText)
	words := ddlWordRE.FindAllString(stmt, 12)
	if len(words) == 0 {
		return "migration"
	}
	verb := strings.ToUpper(words[0])
	if !ddlKeywords[verb] {
		return "migration"
	}
	var parts []string
	skip := map[string]bool{"IF": true, "NOT": true, "EXISTS": true, "OR": true, "REPLACE": true, "TEMPORARY": true, "TEMP": true, "UNIQUE": true, "ONLY": true, "ON": true}
	stopAt := map[string]bool{"(": true, "AS": true, "SELECT": true, "TO": true, "SET": true, "TYPE": true, "DEFAULT": true}
	objectSeen := false
	for i, w := range words {
		uw := strings.ToUpper(w)
		if i == 0 {
			parts = append(parts, strings.ToLower(w))
			continue
		}
		if stopAt[uw] && objectSeen {
			// keep "ADD COLUMN x" / "DROP COLUMN x" / "RENAME COLUMN a" tails
			if uw == "TO" || uw == "SET" || uw == "TYPE" || uw == "DEFAULT" {
				break
			}
			break
		}
		if uw == "(" {
			break
		}
		if skip[uw] {
			continue
		}
		clean := strings.Trim(w, "`\"[]")
		if i := strings.LastIndex(clean, "."); i >= 0 && i < len(clean)-1 {
			clean = clean[i+1:] // drop schema qualifier
		}
		if clean == "" {
			continue
		}
		parts = append(parts, strings.ToLower(clean))
		// After the object kind + name we have "create_table_users"; for ALTER continue for the action.
		if verb != "ALTER" && len(parts) >= 3 {
			objectSeen = true
			break
		}
		if len(parts) >= 3 {
			objectSeen = true
		}
		if len(parts) >= 6 {
			break
		}
	}
	return strings.Join(parts, "_")
}
