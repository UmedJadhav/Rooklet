package abi

import (
	"net/http"
	"sort"
)

// FromHTTP bounds map cardinality, pair count and byte size before copying.
// Concurrent mutation is unsupported, as with net/http headers themselves.
func FromHTTP(h http.Header) ([]Header, error) {
	if len(h) > MaxHeaders {
		return nil, ErrLimit
	}
	count, total := 0, 4
	for name, values := range h {
		if len(name) > MaxNameBytes || !token(name) {
			return nil, ErrMalformed
		}
		if len(values) > MaxHeaders-count {
			return nil, ErrLimit
		}
		count += len(values)
		for _, v := range values {
			if len(v) > MaxValueBytes {
				return nil, ErrLimit
			}
			total += 8 + len(name) + len(v)
			if total > MaxHeaderBytes {
				return nil, ErrLimit
			}
		}
	}
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := make([]Header, 0, count)
	for _, k := range keys {
		for _, v := range h[k] {
			pairs = append(pairs, Header{k, v})
		}
	}
	return CleanHeaders(pairs)
}
func ToHTTP(h []Header) (http.Header, error) {
	clean, e := CleanHeaders(h)
	if e != nil {
		return nil, e
	}
	out := make(http.Header, len(clean))
	for _, p := range clean {
		out.Add(p.Name, p.Value)
	}
	return out, nil
}
