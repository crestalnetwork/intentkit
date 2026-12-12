// Package models defines the persisted entities and their queries.
//
// Structs map the tables one-to-one (GORM, no foreign keys by design). JSON
// tags define the API shape: optional columns are pointers so they render
// as null, matching the Python service.
package models

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// JSONB stores any JSON-serializable value in a jsonb column. A nil Data
// is stored as SQL NULL.
type JSONB[T any] struct {
	Data  T
	Valid bool
}

// NewJSONB wraps v as a valid value.
func NewJSONB[T any](v T) JSONB[T] {
	return JSONB[T]{Data: v, Valid: true}
}

// Scan implements sql.Scanner.
func (j *JSONB[T]) Scan(src any) error {
	var zero T
	j.Data, j.Valid = zero, false
	var b []byte
	switch v := src.(type) {
	case nil:
		return nil
	case []byte:
		b = v
	case string:
		b = []byte(v)
	default:
		return fmt.Errorf("JSONB: unsupported source %T", src)
	}
	if err := json.Unmarshal(b, &j.Data); err != nil {
		return err
	}
	j.Valid = true
	return nil
}

// Value implements driver.Valuer.
func (j JSONB[T]) Value() (driver.Value, error) {
	if !j.Valid {
		return nil, nil
	}
	b, err := json.Marshal(j.Data)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

// MarshalJSON renders the value, or null.
func (j JSONB[T]) MarshalJSON() ([]byte, error) {
	if !j.Valid {
		return []byte("null"), nil
	}
	return json.Marshal(j.Data)
}

// UnmarshalJSON accepts the value or null.
func (j *JSONB[T]) UnmarshalJSON(b []byte) error {
	var zero T
	j.Data, j.Valid = zero, false
	if string(b) == "null" {
		return nil
	}
	if err := json.Unmarshal(b, &j.Data); err != nil {
		return err
	}
	j.Valid = true
	return nil
}

// GormDataType tells GORM the column type.
func (JSONB[T]) GormDataType() string { return "jsonb" }

// StringArray maps a PostgreSQL varchar[] column. Nil is NULL.
type StringArray []string

// Scan implements sql.Scanner for the array text format.
func (a *StringArray) Scan(src any) error {
	var s string
	switch v := src.(type) {
	case nil:
		*a = nil
		return nil
	case []byte:
		s = string(v)
	case string:
		s = v
	default:
		return fmt.Errorf("StringArray: unsupported source %T", src)
	}
	out, err := parsePGArray(s)
	if err != nil {
		return err
	}
	*a = out
	return nil
}

// Value implements driver.Valuer.
func (a StringArray) Value() (driver.Value, error) {
	if a == nil {
		return nil, nil
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, s := range a {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		b.WriteString(strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String(), nil
}

// GormDataType tells GORM the column type.
func (StringArray) GormDataType() string { return "varchar[]" }

// parsePGArray parses a one-dimensional PostgreSQL array literal.
func parsePGArray(s string) ([]string, error) {
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return nil, errors.New("invalid array literal")
	}
	s = s[1 : len(s)-1]
	out := []string{}
	if s == "" {
		return out, nil
	}
	var cur strings.Builder
	quoted, inQuotes, escaped := false, false, false
	flush := func() {
		v := cur.String()
		if !quoted && v == "NULL" {
			v = ""
		}
		out = append(out, v)
		cur.Reset()
		quoted = false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			cur.WriteByte(c)
			escaped = false
		case c == '\\':
			escaped = true
		case c == '"':
			inQuotes = !inQuotes
			quoted = true
		case c == ',' && !inQuotes:
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return out, nil
}
