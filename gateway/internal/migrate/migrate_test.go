package migrate

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/shivemn/piegen/gateway/db"
)

func TestParseRealMigrations(t *testing.T) {
	ms, err := ParseMigrations(db.Migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) == 0 || ms[0].Version != 1 || ms[0].Name != "core_schema" {
		t.Fatalf("got %+v", ms)
	}
	m := ms[0]
	if !strings.Contains(m.Up, "CREATE TABLE ledger") || strings.Contains(m.Up, "DROP TABLE") {
		t.Error("Up section is wrong")
	}
	if !strings.Contains(m.Down, "DROP TABLE ledger") || strings.Contains(m.Down, "CREATE TABLE") {
		t.Error("Down section is wrong")
	}
	if strings.Contains(m.Up, "+goose") {
		t.Error("goose markers must be stripped")
	}
}

func TestParseMigrationsOrderingAndErrors(t *testing.T) {
	ok := fstest.MapFS{
		"m/00002_second.sql": {Data: []byte("-- +goose Up\nSELECT 2;\n-- +goose Down\nSELECT -2;\n")},
		"m/00001_first.sql":  {Data: []byte("-- +goose Up\nSELECT 1;\n")},
		"m/README.md":        {Data: []byte("ignored")},
	}
	ms, err := ParseMigrations(ok, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 || ms[0].Name != "first" || ms[1].Name != "second" || strings.TrimSpace(ms[1].Down) != "SELECT -2;" {
		t.Fatalf("got %+v", ms)
	}

	bad := map[string]fstest.MapFS{
		"duplicate version": {
			"m/00001_a.sql": {Data: []byte("-- +goose Up\nSELECT 1;\n")},
			"m/1_b.sql":     {Data: []byte("-- +goose Up\nSELECT 1;\n")},
		},
		"no up section": {
			"m/00001_a.sql": {Data: []byte("-- +goose Down\nSELECT 1;\n")},
		},
		"empty up section": {
			"m/00001_a.sql": {Data: []byte("-- +goose Up\n\n-- +goose Down\nSELECT 1;\n")},
		},
	}
	for name, fsys := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseMigrations(fsys, "m"); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}
