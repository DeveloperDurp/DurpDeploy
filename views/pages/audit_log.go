package pages

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"durpdeploy/internal/repository"
)

func auditLabel(value string) string {
	switch value {
	case "ip":
		return "IP address"
	case "user_agent":
		return "User agent"
	case "factor":
		return "Authentication method"
	}
	value = strings.ReplaceAll(value, "_", " ")
	first, size := utf8.DecodeRuneInString(value)
	if size == 0 {
		return value
	}
	return string(unicode.ToUpper(first)) + value[size:]
}

func auditActorEmail(entry repository.AuditLogEntry) string {
	if strings.EqualFold(
		strings.TrimSpace(entry.ActorName),
		strings.TrimSpace(entry.ActorEmail),
	) {
		return ""
	}
	return entry.ActorEmail
}

func auditOwnTarget(entry repository.AuditLogEntry) bool {
	return entry.EntityType == "user" && entry.UserID.Valid &&
		entry.EntityID.Valid && entry.EntityID.Int64 == entry.UserID.Int64
}

type auditDetailField struct {
	Label string
	Value string
}

func auditDetailFields(details string) []auditDetailField {
	var values map[string]json.RawMessage
	if json.Unmarshal([]byte(details), &values) != nil || values == nil {
		return nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	fields := make([]auditDetailField, 0, len(keys))
	for _, key := range keys {
		value := string(values[key])
		if strings.HasPrefix(value, `"`) {
			_ = json.Unmarshal(values[key], &value)
		}
		fields = append(fields, auditDetailField{auditLabel(key), value})
	}
	return fields
}
