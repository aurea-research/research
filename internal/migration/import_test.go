package migration

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"lacuna/internal/storage"
)

func TestImportPreservesUnknownAndWhitespace(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	line := `{"id":"legacy","lang":"go","prompt":"<|fim_prefix|>a<|fim_suffix|>b<|fim_middle|>","completion":"  x\n","teacher":"nv_direct:test"}`
	for i := 0; i < 2; i++ {
		result, err := importFile(ctx, db, "dataset_nvidia_distill.jsonl", strings.NewReader(line+"\n{"))
		if err != nil || result.Imported != 1-i || result.Existing != i || result.Invalid != 1 {
			t.Fatalf("result %+v / %v", result, err)
		}
	}
	var raw, completion, state string
	var missing bool
	if err := db.QueryRow("SELECT raw,completion,quality,finish_reason IS NULL AND ground_truth IS NULL FROM legacy").Scan(&raw, &completion, &state, &missing); err != nil {
		t.Fatal(err)
	}
	if raw != line || completion != "  x\n" || state != "unverifiable" || !missing {
		t.Fatal("legacy data changed")
	}
}

func FuzzRecord(f *testing.F) {
	f.Add(`{"id":"test","prompt":"<|fim_prefix|>a<|fim_suffix|>b<|fim_middle|>"}`)
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(f.TempDir(), "fuzz.db"))
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { db.Close() })
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 64*1024 {
			t.Skip()
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		insert, err := tx.PrepareContext(ctx, `INSERT INTO legacy VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`)
		if err != nil {
			t.Fatal(err)
		}
		found, err := tx.PrepareContext(ctx, "SELECT EXISTS(SELECT 1 FROM legacy WHERE source=? AND id=?)")
		if err != nil {
			t.Fatal(err)
		}
		var count Counts
		if err = consume(ctx, insert, found, "seeds.jsonl", []byte(input), &count); err != nil {
			t.Fatal(err)
		}
		if count.Found != 1 || count.Invalid+count.Imported != 1 {
			t.Fatalf("%+v", count)
		}
	})
}
