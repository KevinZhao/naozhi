package textutil

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// ErrNoJSON is a reply with no JSON object in it.
var ErrNoJSON = errors.New("reply holds no JSON object")

// LastJSON is the last JSON object of a model's reply that has key and parse
// takes: a session may draft one, notice a mistake and give it again, or add
// a remark after it. Only an object with the key counts: with unknown fields
// dropped, any other (an item out of a broken reply) would pass for a run
// that found nothing.
func LastJSON[T any](reply, key string, parse func([]byte) (T, error)) (T, error) {
	var none T
	objs, err := jsonObjects(reply, key)
	if err != nil {
		return none, err
	}
	for _, obj := range slices.Backward(objs) {
		v, perr := parse(obj)
		if perr == nil {
			return v, nil
		}
		if err == nil {
			err = perr
		}
	}
	return none, err
}

// jsonObjects is reply's outermost JSON objects that have key, in order; with
// none, the error is the first object's.
func jsonObjects(reply, key string) ([][]byte, error) {
	var objs [][]byte
	err := ErrNoJSON
	for rest := reply; ; {
		i := strings.IndexByte(rest, '{')
		if i < 0 {
			break
		}
		rest = rest[i:]
		dec := json.NewDecoder(strings.NewReader(rest))
		var raw json.RawMessage
		derr := dec.Decode(&raw)
		if derr == nil {
			rest = rest[dec.InputOffset():]
			var fields map[string]json.RawMessage
			if derr = json.Unmarshal(raw, &fields); derr == nil {
				if _, ok := fields[key]; ok {
					objs = append(objs, raw)
					continue
				}
				derr = fmt.Errorf("the JSON object has no %q", key)
			}
		} else {
			rest = rest[1:]
		}
		if errors.Is(err, ErrNoJSON) {
			err = derr
		}
		if errors.Is(derr, io.ErrUnexpectedEOF) {
			// Cut off: what is left is inside this object, and an item with
			// a key of the same name is no reply.
			break
		}
	}
	if len(objs) > 0 {
		return objs, nil
	}
	return nil, err
}
