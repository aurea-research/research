package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE legacy (
 source TEXT NOT NULL, id TEXT NOT NULL, digest TEXT NOT NULL, raw BLOB NOT NULL,
 lang TEXT, prompt TEXT NOT NULL, prefix TEXT, suffix TEXT, ground_truth TEXT, completion TEXT,
 teacher TEXT, provider TEXT, model TEXT, worker TEXT, finish_reason TEXT,
 split TEXT, quality TEXT NOT NULL, reason TEXT,
 PRIMARY KEY(source,id,digest)
) WITHOUT ROWID;
CREATE INDEX legacy_id ON legacy(id,source);
CREATE TABLE files (
 digest TEXT PRIMARY KEY, content TEXT NOT NULL
) WITHOUT ROWID;
CREATE TABLE origins (
 repo TEXT NOT NULL, revision TEXT NOT NULL, path TEXT NOT NULL, blob TEXT NOT NULL,
 digest TEXT NOT NULL REFERENCES files, license TEXT NOT NULL, collected TEXT NOT NULL,
 PRIMARY KEY(repo,revision,path,digest)
) WITHOUT ROWID;
CREATE INDEX origins_digest ON origins(digest);
CREATE INDEX origins_blob ON origins(blob);
CREATE TABLE extraction (
 digest TEXT PRIMARY KEY REFERENCES files, version TEXT NOT NULL
) WITHOUT ROWID;
CREATE TABLE samples (
 id TEXT PRIMARY KEY, digest TEXT NOT NULL REFERENCES files, lang TEXT NOT NULL,
 start INTEGER NOT NULL, stop INTEGER NOT NULL, category TEXT NOT NULL,
 prefix TEXT NOT NULL, suffix TEXT NOT NULL, truth TEXT NOT NULL,
 prompt TEXT NOT NULL, split TEXT NOT NULL, tokens INTEGER, budget INTEGER NOT NULL,
 tokenizer TEXT
) WITHOUT ROWID;
CREATE INDEX samples_split ON samples(split,id);
CREATE TABLE bands (band TEXT NOT NULL, id TEXT NOT NULL REFERENCES samples, PRIMARY KEY(band,id)) WITHOUT ROWID;
CREATE TABLE families (id TEXT PRIMARY KEY REFERENCES samples, parent TEXT NOT NULL REFERENCES samples) WITHOUT ROWID;
CREATE INDEX families_parent ON families(parent,id);
CREATE TABLE jobs (
 id TEXT PRIMARY KEY REFERENCES samples, state TEXT NOT NULL, deadline INTEGER NOT NULL DEFAULT 0,
 attempts INTEGER NOT NULL DEFAULT 0, owner TEXT, reason TEXT, model TEXT
) WITHOUT ROWID;
CREATE INDEX jobs_ready ON jobs(state,deadline,id);
CREATE TABLE results (
 id TEXT PRIMARY KEY REFERENCES jobs, model TEXT NOT NULL, completion TEXT NOT NULL,
 finish TEXT, quality TEXT NOT NULL, reason TEXT, request_id TEXT, created TEXT NOT NULL, latency_ns INTEGER,
 prompt_tokens INTEGER, output_tokens INTEGER, reasoning_tokens INTEGER
) WITHOUT ROWID;
CREATE TABLE attempts (
 seq INTEGER PRIMARY KEY, id TEXT NOT NULL, run TEXT NOT NULL, model TEXT NOT NULL,
 created TEXT NOT NULL, status INTEGER, reason TEXT, sent INTEGER NOT NULL, received INTEGER NOT NULL,
 latency_ns INTEGER NOT NULL, connect_ns INTEGER, tls_ns INTEGER, ttfb_ns INTEGER, headers_ns INTEGER,
 reused INTEGER
);
CREATE INDEX attempts_run ON attempts(run,seq);
CREATE TABLE provider_state (key TEXT PRIMARY KEY, until INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE github_cache (path TEXT PRIMARY KEY, etag TEXT, body BLOB NOT NULL) WITHOUT ROWID;
CREATE TABLE github_queue (
 repo TEXT NOT NULL, revision TEXT NOT NULL, path TEXT NOT NULL, blob TEXT NOT NULL, done INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(repo,revision,path)
) WITHOUT ROWID;
CREATE INDEX github_ready ON github_queue(repo,revision,done,path);
CREATE TABLE counters(stage TEXT NOT NULL, reason TEXT NOT NULL, n INTEGER NOT NULL, PRIMARY KEY(stage,reason)) WITHOUT ROWID;
CREATE TABLE runs (
 id TEXT PRIMARY KEY, command TEXT NOT NULL, started TEXT NOT NULL, heartbeat TEXT NOT NULL,
 closed TEXT, reason TEXT, config TEXT NOT NULL, system TEXT NOT NULL, version TEXT NOT NULL
) WITHOUT ROWID;
CREATE TABLE observations (
 run TEXT NOT NULL REFERENCES runs, at INTEGER NOT NULL, resolution INTEGER NOT NULL,
 cpu_user_us INTEGER, cpu_kernel_us INTEGER, cpu_core REAL, rss INTEGER, hwm INTEGER,
 heap INTEGER, goroutines INTEGER, wal INTEGER, database_size INTEGER,
 pss INTEGER, virtual INTEGER, threads INTEGER, child_cpu_us INTEGER, heap_used INTEGER, heap_reserved INTEGER,
 runtime_mem INTEGER, objects INTEGER, gc_count INTEGER, gc_pause_ns INTEGER,disk_free INTEGER,
 PRIMARY KEY(run,at)
) WITHOUT ROWID;
CREATE TABLE peaks (
 run TEXT NOT NULL REFERENCES runs, started INTEGER NOT NULL, ended INTEGER NOT NULL,
 metric TEXT NOT NULL, initial REAL NOT NULL, maximum REAL NOT NULL, baseline REAL NOT NULL,
 PRIMARY KEY(run,started,metric)
) WITHOUT ROWID;
PRAGMA user_version=1;
`

func Open(ctx context.Context, path string) (*sql.DB, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(absolute, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = file.Close(); err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: absolute, RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=synchronous(FULL)&_txlock=immediate"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err = initialize(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func initialize(ctx context.Context, db *sql.DB) error {
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return errors.New("SQLite WAL unavailable")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	switch version {
	case 0:
		if _, err = tx.ExecContext(ctx, schema); err != nil {
			return err
		}
	case 1, 2, 3, 4:
	default:
		return fmt.Errorf("unsupported database schema %d", version)
	}
	if version < 2 {
		if _, err = tx.ExecContext(ctx, `CREATE TABLE uploads (
            destination TEXT NOT NULL, dataset TEXT NOT NULL, name TEXT NOT NULL, sha256 TEXT NOT NULL,
            state TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, source_bytes INTEGER NOT NULL,
            transferred INTEGER, duration_ns INTEGER, updated TEXT NOT NULL, reason TEXT,
            PRIMARY KEY(destination,dataset,name)
        ) WITHOUT ROWID;
        CREATE TABLE upload_attempts (
           seq INTEGER PRIMARY KEY, dataset TEXT NOT NULL, name TEXT NOT NULL, at TEXT NOT NULL,
           state TEXT NOT NULL, duration_ns INTEGER NOT NULL, transferred INTEGER, reason TEXT
        );
        PRAGMA user_version=2;`); err != nil {
			return err
		}
	}
	if version < 3 {
		if _, err = tx.ExecContext(ctx, `CREATE TABLE rollups (
            run TEXT NOT NULL REFERENCES runs, bucket INTEGER NOT NULL, width INTEGER NOT NULL,
            metric TEXT NOT NULL, n INTEGER NOT NULL, total REAL NOT NULL, minimum REAL NOT NULL, maximum REAL NOT NULL,
            PRIMARY KEY(run,width,bucket,metric)
        ) WITHOUT ROWID;
        CREATE TABLE rollup_histograms (
            run TEXT NOT NULL, bucket INTEGER NOT NULL, width INTEGER NOT NULL,
            metric TEXT NOT NULL, bin INTEGER NOT NULL, n INTEGER NOT NULL,
            PRIMARY KEY(run,width,bucket,metric,bin)
        ) WITHOUT ROWID;
        CREATE INDEX observation_time ON observations(resolution,at);
        CREATE INDEX rollup_time ON rollups(width,bucket);
        CREATE INDEX rollup_histogram_time ON rollup_histograms(width,bucket);
        PRAGMA user_version=3;`); err != nil {
			return err
		}
	}
	if version < 4 {
		if _, err = tx.ExecContext(ctx, `CREATE TABLE repo_groups (
            repo TEXT PRIMARY KEY, family TEXT NOT NULL
        ) WITHOUT ROWID;
        PRAGMA user_version=4;`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func Count(ctx context.Context, db *sql.DB, stage, reason string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO counters VALUES(?,?,1)
		ON CONFLICT(stage,reason) DO UPDATE SET n=n+1`, stage, reason)
	return err
}

// Eligible suppresses known overlap without moving previously assigned holdout groups.
const Eligible = `NOT EXISTS (SELECT 1 FROM origins a JOIN origins b ON a.digest=b.digest AND a.repo<>b.repo WHERE a.digest=s.digest)
	AND EXISTS (SELECT 1 FROM families own WHERE own.id=s.id AND own.parent=s.id
		AND NOT EXISTS (SELECT 1 FROM families sibling JOIN samples other ON other.id=sibling.id
			WHERE sibling.parent=own.parent AND other.split<>s.split))`

func ReadOnly(ctx context.Context, path string) (*sql.DB, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: absolute, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err = db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
