package handler

import (
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"unicode/utf8"

	"durpdeploy/internal/db"
)

func ParseListQuery(values url.Values) (string, error) {
	query := strings.TrimSpace(values.Get("q"))
	if len(query) > 1000 {
		return "", errors.New("search must not exceed 1000 bytes")
	}
	if !utf8.ValidString(query) || strings.ContainsRune(query, 0) {
		return "", errors.New(
			"search must contain valid text without NUL bytes",
		)
	}
	return query, nil
}

func ListSearchPattern(query string) sql.NullString {
	if query == "" {
		return sql.NullString{}
	}
	escaped := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_", "[", "![").
		Replace(query)
	return sql.NullString{String: "%" + escaped + "%", Valid: true}
}

func FilterEnvironmentNames(
	rows []db.Environment,
	query string,
) []db.Environment {
	if query == "" {
		return rows
	}
	result := make([]db.Environment, 0, len(rows))
	query = strings.ToLower(query)
	for _, row := range rows {
		if strings.Contains(strings.ToLower(row.Name), query) {
			result = append(result, row)
		}
	}
	return result
}
