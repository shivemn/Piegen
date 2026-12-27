package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeOne(t *testing.T) {
	for _, s := range []string{`{}{}`, `{"extra":true}`, `{} trailing`, ``} {
		if decodeOne(json.NewDecoder(strings.NewReader(s)), &struct{}{}) == nil {
			t.Fatal(s)
		}
	}
	if err := decodeOne(json.NewDecoder(strings.NewReader("{}  ")), &struct{}{}); err != nil {
		t.Fatal(err)
	}
}

func TestOptionalPINBody(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{"", true}, {`{}`, true}, {`{"pin":"1234"}`, true}, {`null`, false}, {`{"pin":42}`, false}, {`{}{}`, false}, {strings.Repeat(" ", 1025), false},
	} {
		w := httptest.NewRecorder()
		_, ok := pinFrom(w, httptest.NewRequest("POST", "/", strings.NewReader(tc.raw)))
		if ok != tc.valid || !ok && w.Code != 400 {
			t.Fatal(tc.raw, w.Code)
		}
	}
}
