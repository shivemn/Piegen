package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadiness(t *testing.T) {
	for _, tc := range []struct {
		check func(context.Context) error
		want  int
	}{
		{nil, 503}, {func(context.Context) error { return errors.New("private") }, 503},
		{func(ctx context.Context) error {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("no timeout")
			}
			return nil
		}, 200},
	} {
		w := httptest.NewRecorder()
		WithReadiness(http.NotFoundHandler(), tc.check).ServeHTTP(w, httptest.NewRequest("GET", "/readyz", nil))
		if w.Code != tc.want || strings.Contains(w.Body.String(), "private") {
			t.Fatal(w)
		}
	}
}
