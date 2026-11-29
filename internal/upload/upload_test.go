package upload

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"lacuna/internal/export"
	"lacuna/internal/storage"
)

func TestPublishFinalizedRclone(t *testing.T) {
	rclone := os.Getenv("LACUNA_RCLONE_TEST")
	if rclone == "" {
		t.Skip("set LACUNA_RCLONE_TEST to a real Rclone binary")
	}
	root := t.TempDir()
	stage := filepath.Join(root, "final")
	remote := filepath.Join(root, "remote")
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(root, "rclone.conf")
	if err := os.WriteFile(config, []byte("[fixture]\ntype = local\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RCLONE_CONFIG", config)
	dbPath := filepath.Join(root, "pipeline.sqlite")
	ctx, stop := context.WithTimeout(context.Background(), time.Minute)
	defer stop()
	db, err := storage.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	data := []byte("synthetic file contents")
	shard := file{"train-000001.parquet", fmt.Sprintf("%x", sha256.Sum256(data)), int64(len(data))}
	m := manifest{1, "parquet", "zstd", export.TargetShardBytes, []file{shard}}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(stage, "manifest.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Settings{Database: dbPath, Source: stage, Remote: "fixture:" + remote, Executable: rclone, Bandwidth: "4M", Interval: time.Second}
	if err = Run(ctx, db, cfg); err == nil {
		t.Fatal("published missing shard")
	}
	version := fmt.Sprintf("%x", sha256.Sum256(raw))
	dst := filepath.Join(remote, version)
	if _, err = os.Stat(filepath.Join(dst, "manifest.json")); !os.IsNotExist(err) {
		t.Fatal("manifest was published before the shard")
	}
	if err = os.WriteFile(filepath.Join(stage, shard.Name), data, 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = Run(ctx, db, cfg); err != nil {
			t.Fatal(err)
		}
	}
	for name, expected := range map[string][]byte{filepath.Join(dst, "manifest.json"): raw, filepath.Join(remote, "objects", shard.SHA256+".parquet"): data} {
		got, err := os.ReadFile(name)
		if err != nil || string(got) != string(expected) {
			t.Fatalf("unexpected remote contents for %s, %v", name, err)
		}
	}
	revision := append(append([]byte(nil), raw...), '\n')
	if err = os.WriteFile(filepath.Join(stage, "manifest.json"), revision, 0600); err != nil {
		t.Fatal(err)
	}
	if err = Run(ctx, db, cfg); err != nil {
		t.Fatal(err)
	}
	var reused *int64
	revisionHash := fmt.Sprintf("%x", sha256.Sum256(revision))
	if err = db.QueryRow("SELECT transferred FROM uploads WHERE dataset=? AND name=?", revisionHash, shard.Name).Scan(&reused); err != nil || reused == nil || *reused != 0 {
		t.Fatalf("expected an existing shard to be reused: %v / %v", reused, err)
	}
	var counts int
	if err = db.QueryRow("SELECT sum(attempts) FROM uploads WHERE state='verified'").Scan(&counts); err != nil || counts != 4 {
		t.Fatalf("expected four verified rows across two manifests, got %d, %v", counts, err)
	}
}

func TestRefusesChangedShard(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "pipeline.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	body := []byte(`{"Schema":1,"Format":"parquet","Compression":"zstd","target_shard_bytes":67108864,"Shards":[{"name":"train-000001.parquet","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","bytes":4}]}`)
	if err = os.WriteFile(filepath.Join(dir, "manifest.json"), body, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "train-000001.parquet"), []byte("oops"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = Publish(ctx, db, Settings{}, dir); err == nil || err.Error() != "local shard or manifest checksum mismatch" {
		t.Fatalf("unexpected error: %v", err)
	}
}
