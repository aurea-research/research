package export

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/format"

	"lacuna/internal/storage"
)

func TestImmutableShardsWithCompression(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "pipeline.sqlite")
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	steps := []string{
		"INSERT INTO files VALUES('f','package p')",
		"INSERT INTO origins VALUES('r','rev','f.go','b','f','MIT','2026-01-01T00:00:00Z')",
		"INSERT INTO extraction VALUES('f','fim-v1')",
		"INSERT INTO samples VALUES('s','f','go',1,2,'short','p','s','m','prompt','train',8,128,'revision')",
		"INSERT INTO families VALUES('s','s')",
	}
	for _, query := range steps {
		if _, err = db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	ro, err := storage.ReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	output := filepath.Join(dir, "v1")
	m, err := Run(ctx, ro, output, "parquet", "original", 0, 30)
	if err != nil || m.Count != 1 || m.Compression != "zstd" || len(m.Shards) != 1 {
		t.Fatalf("manifest %+v / %v", m, err)
	}
	file := filepath.Join(output, m.Shards[0].Name)
	raw, err := os.ReadFile(file)
	if err != nil || m.Shards[0].SHA256 != fmt.Sprintf("%x", sha256.Sum256(raw)) || int64(len(raw)) != m.Shards[0].Bytes {
		t.Fatal("bad shard checksum or size")
	}
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	pq, err := parquet.OpenFile(f, int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for _, rowGroup := range pq.Metadata().RowGroups {
		for _, column := range rowGroup.Columns {
			if column.MetaData.Codec != format.Zstd {
				t.Fatalf("unexpected codec: %v", column.MetaData.Codec)
			}
		}
	}
	rows, err := parquet.ReadFile[Row](file)
	if err != nil || len(rows) != 1 || rows[0].GroundTruth != "m" {
		t.Fatalf("unexpected data / %v", err)
	}
	if _, err = Run(ctx, ro, output, "parquet", "original", 0, 30); err == nil {
		t.Fatal("overwrote immutable export")
	}
}
