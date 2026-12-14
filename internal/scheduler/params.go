package scheduler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// decodeObject parses raw as a JSON object with numbers kept as
// json.Number. Empty input and null yield an empty object.
func decodeObject(raw json.RawMessage) (map[string]any, error) {
	vals := map[string]any{}
	trim := bytes.TrimSpace(raw)
	if len(trim) == 0 || bytes.Equal(trim, []byte("null")) {
		return vals, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trim))
	dec.UseNumber()
	if err := dec.Decode(&vals); err != nil {
		return nil, fmt.Errorf("%w: params must be a JSON object", ErrInvalidParams)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("%w: unexpected data after params object", ErrInvalidParams)
	}
	return vals, nil
}

// normalizeObject only checks that raw is a JSON object and re-encodes it
// with sorted keys (used for orphaned schedules whose specs are unknown).
func normalizeObject(raw json.RawMessage) (json.RawMessage, error) {
	vals, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(vals)
}

// normalizeParams validates raw against specs and returns the canonical
// params document: unknown keys rejected, required keys present, values
// type-checked, missing optional keys filled with their default, keys
// sorted. Errors wrap ErrInvalidParams.
func normalizeParams(raw json.RawMessage, specs []ParamSpec) (json.RawMessage, error) {
	vals, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]ParamSpec, len(specs))
	for _, ps := range specs {
		byKey[ps.Key] = ps
	}
	for k := range vals {
		if _, ok := byKey[k]; !ok {
			return nil, fmt.Errorf("%w: unknown parameter %q", ErrInvalidParams, k)
		}
	}
	for _, ps := range specs {
		v, present := vals[ps.Key]
		if !present || v == nil {
			switch {
			case ps.Default != nil:
				v = toJSONValue(ps.Default)
				vals[ps.Key] = v
			case ps.Required:
				return nil, fmt.Errorf("%w: missing required parameter %q", ErrInvalidParams, ps.Key)
			default:
				delete(vals, ps.Key)
				continue
			}
		}
		nv, err := checkParam(ps, v)
		if err != nil {
			return nil, fmt.Errorf("%w: parameter %q %v", ErrInvalidParams, ps.Key, err)
		}
		vals[ps.Key] = nv
	}
	out, err := json.Marshal(vals)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidParams, err)
	}
	return out, nil
}

// toJSONValue converts a Go default value into the representation the
// decoder produces (json.Number for numbers) so it can be validated like
// user input.
func toJSONValue(d any) any {
	b, err := json.Marshal(d)
	if err != nil {
		return d
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return d
	}
	return v
}

// checkParam validates one value against its spec and returns the value
// to store (integral floats are normalized to integers).
func checkParam(ps ParamSpec, v any) (any, error) {
	switch ps.Type {
	case ParamString, ParamPath, ParamText, ParamShare, ParamMount:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("must be a string")
		}
		if ps.Required && strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("must not be empty")
		}
		return s, nil
	case ParamInt:
		n, ok := v.(json.Number)
		if !ok {
			return nil, fmt.Errorf("must be a number")
		}
		i, err := n.Int64()
		if err != nil {
			f, ferr := n.Float64()
			if ferr != nil || f != math.Trunc(f) || math.Abs(f) > 1<<53 {
				return nil, fmt.Errorf("must be an integer")
			}
			i = int64(f)
		}
		if ps.Min != nil && i < int64(*ps.Min) {
			return nil, fmt.Errorf("must be at least %d", *ps.Min)
		}
		if ps.Max != nil && i > int64(*ps.Max) {
			return nil, fmt.Errorf("must be at most %d", *ps.Max)
		}
		return json.Number(strconv.FormatInt(i, 10)), nil
	case ParamBool:
		if _, ok := v.(bool); !ok {
			return nil, fmt.Errorf("must be a boolean")
		}
		return v, nil
	case ParamSelect:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("must be a string")
		}
		values := make([]string, 0, len(ps.Options))
		for _, o := range ps.Options {
			if o.Value == s {
				return s, nil
			}
			values = append(values, o.Value)
		}
		return nil, fmt.Errorf("must be one of %s", strings.Join(values, ", "))
	default:
		return nil, fmt.Errorf("has unsupported type %q", ps.Type)
	}
}
