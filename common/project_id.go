package common

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

const ProjectIDHeader = "X-Project-Id"
const MaxProjectIDLength = 128

type projectIDContextKey struct{}

// ValidProjectID validates an optional, case-preserving attribution label.
func ValidProjectID(id string) bool {
	if len(id) > MaxProjectIDLength {
		return false
	}
	for i := range len(id) {
		b := id[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '_' || b == '.' || b == ':') {
			return false
		}
	}
	return true
}

// ConsumeProjectIDHeader removes gateway attribution before any relay code can
// forward the request. The context survives request copies and protocol handoffs.
func ConsumeProjectIDHeader(r *http.Request) (*http.Request, error) {
	var id string
	count := 0
	for name, values := range r.Header {
		if strings.EqualFold(name, ProjectIDHeader) {
			delete(r.Header, name)
			count += len(values)
			if len(values) > 0 {
				id = values[0]
			}
		}
	}
	if count > 1 || !ValidProjectID(id) {
		return r, errors.New("X-Project-Id must be a single value of at most 128 ASCII letters, digits, or . _ : -")
	}
	if id == "" {
		return r, nil
	}
	return r.WithContext(context.WithValue(r.Context(), projectIDContextKey{}, id)), nil
}

// RequestProjectID returns the attribution captured at the relay boundary.
func RequestProjectID(r *http.Request) string {
	if r == nil {
		return ""
	}
	id, _ := r.Context().Value(projectIDContextKey{}).(string)
	return id
}
