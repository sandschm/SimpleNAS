// Package httpx holds the JSON helpers shared by every HTTP handler of the
// daemon (core API, scheduler, update, plugins).
package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// MaxBody bounds JSON request bodies.
const MaxBody = 1 << 20

// APIError is the error envelope every endpoint returns.
type APIError struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
}

// JSON writes v as JSON with the given status.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

// Error writes an APIError.
func Error(w http.ResponseWriter, status int, code, msg string) {
	JSON(w, status, APIError{Error: msg, Code: code})
}

// BadRequest writes a 400 with code bad_request.
func BadRequest(w http.ResponseWriter, msg string) {
	Error(w, http.StatusBadRequest, "bad_request", msg)
}

// Decode reads a JSON body into v (unknown fields rejected). It writes the
// error response itself and returns false when the body is unusable.
func Decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, MaxBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			BadRequest(w, "empty request body")
			return false
		}
		BadRequest(w, "invalid JSON: "+err.Error())
		return false
	}
	return true
}
