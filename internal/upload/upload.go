package upload

import (
	"bufio"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"lacuna/internal/distill/provider"
	"lacuna/internal/export"
)

type Settings struct {
	Database, Source, Remote, Executable, Bandwidth string
	Watch                                           bool
	Interval                                        time.Duration
}

type file struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"bytes"`
}

type manifest struct {
	Schema              int
	Format, Compression string
	Target              int64 `json:"target_shard_bytes"`
	Shards              []file
}

var shaPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var shardPattern = regexp.MustCompile(`^(train|validation|test)-[0-9]+\.parquet$`)
var remotePattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_. -]*:[^\x00\r\n]*$`)
var bandwidthPattern = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?[kKMGT]?(?::[0-9]+(?:\.[0-9]+)?[kKMGT]?)?$`)

func Run(ctx context.Context, db *sql.DB, cfg Settings) error {
	if !remotePattern.MatchString(cfg.Remote) || !bandwidthPattern.MatchString(cfg.Bandwidth) || cfg.Interval < time.Second {
		return errors.New("invalid Rclone remote, bandwidth or watch interval")
	}
	if _, err := exec.LookPath(cfg.Executable); err != nil {
		return errors.New("Rclone executable unavailable")
	}
	lock, err := os.OpenFile(cfg.Database+".upload.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("another upload process owns this database")
	}
	if _, err = db.ExecContext(ctx, "UPDATE uploads SET state='retry_wait',reason='interrupted' WHERE state='uploading'"); err != nil {
		return err
	}
	for {
		err = scan(ctx, db, cfg)
		if !cfg.Watch || ctx.Err() != nil {
			return err
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "upload scan failed; see pipeline upload --status")
		}
		if err = provider.Wait(ctx, cfg.Interval); err != nil {
			return nil
		}
	}
}

func scan(ctx context.Context, db *sql.DB, cfg Settings) error {
	if info, err := os.Lstat(filepath.Join(cfg.Source, "manifest.json")); err == nil && info.Mode().IsRegular() {
		return Publish(ctx, db, cfg, cfg.Source)
	}
	dir, err := os.Open(cfg.Source)
	if err != nil {
		return err
	}
	defer dir.Close()
	var retry error
	for {
		entries, err := dir.ReadDir(64)
		if err != nil && err != io.EOF {
			return err
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			path := filepath.Join(cfg.Source, entry.Name())
			if info, e := os.Lstat(filepath.Join(path, "manifest.json")); e == nil && info.Mode().IsRegular() {
				if e = Publish(ctx, db, cfg, path); e != nil {
					retry = errors.New("one or more versions could not be published")
				}
			}
		}
		if err == io.EOF {
			return retry
		}
	}
}

func Publish(ctx context.Context, db *sql.DB, cfg Settings, dir string) error {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	dir = absolute
	if strings.HasPrefix(filepath.Base(dir), ".") {
		return errors.New("hidden staging directories cannot be uploaded")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	mf, err := open(root, "manifest.json")
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(mf, 16*1024*1024+1))
	mf.Close()
	if err != nil || len(raw) > 16*1024*1024 {
		return errors.New("cannot read finalized manifest")
	}
	var metadata manifest
	if err = json.Unmarshal(raw, &metadata); err != nil || metadata.Schema != 1 || metadata.Format != "parquet" ||
		metadata.Compression != "zstd" || metadata.Target != export.TargetShardBytes || len(metadata.Shards) == 0 {
		return errors.New("upload requires a finalized ZSTD Parquet manifest")
	}
	version := fmt.Sprintf("%x", sha256.Sum256(raw))
	target := strings.TrimSuffix(cfg.Remote, "/") + "/"
	if strings.HasSuffix(cfg.Remote, ":") {
		target = cfg.Remote
	}
	manifestTarget := target + version + "/manifest.json"
	var already bool
	if err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM uploads WHERE destination=? AND dataset=? AND name='manifest.json' AND state='verified')`, cfg.Remote, version).Scan(&already); err != nil || already {
		return err
	}
	names := map[string]bool{}
	for _, item := range metadata.Shards {
		if !shardPattern.MatchString(item.Name) || !shaPattern.MatchString(item.SHA256) || names[item.Name] || item.Size < 1 {
			return errors.New("invalid manifest shard")
		}
		names[item.Name] = true
	}
	for _, item := range metadata.Shards {
		if err = transfer(ctx, db, cfg, root, dir, version, target+"objects/"+item.SHA256+".parquet", item); err != nil {
			return err
		}
	}
	return transfer(ctx, db, cfg, root, dir, version, manifestTarget, file{"manifest.json", version, int64(len(raw))})
}

func open(root *os.Root, name string) (*os.File, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("upload file is not regular")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		f.Close()
		return nil, errors.New("upload source changed")
	}
	return f, nil
}

func transfer(ctx context.Context, db *sql.DB, cfg Settings, root *os.Root, dir, version, dst string, item file) error {
	var state string
	err := db.QueryRowContext(ctx, "SELECT state FROM uploads WHERE destination=? AND dataset=? AND name=?", cfg.Remote, version, item.Name).Scan(&state)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	local, err := open(root, item.Name)
	if err != nil {
		return err
	}
	defer local.Close()
	sha, md := sha256.New(), md5.New()
	size, err := io.Copy(io.MultiWriter(sha, md), io.LimitReader(local, item.Size+1))
	if err != nil || size != item.Size || hex.EncodeToString(sha.Sum(nil)) != item.SHA256 {
		return errors.New("local shard or manifest checksum mismatch")
	}
	expected := hex.EncodeToString(md.Sum(nil))
	remotelyVerified := verifyRemote(ctx, cfg.Executable, dst, expected)
	if state == "verified" && remotelyVerified {
		return nil
	}
	start := time.Now()
	_, err = db.ExecContext(ctx, `INSERT INTO uploads(destination,dataset,name,sha256,state,attempts,source_bytes,updated)
	VALUES(?,?,?,?,'uploading',1,?,?) ON CONFLICT(destination,dataset,name)
	DO UPDATE SET state='uploading',attempts=attempts+1,updated=excluded.updated,reason=NULL`, cfg.Remote, version, item.Name, item.SHA256, size, start.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	var transferred *int64
	state = "verified"
	reason := ""
	if !remotelyVerified {
		transferred, err = copyFile(ctx, cfg, filepath.Join(dir, item.Name), dst)
		if err != nil {
			state, reason = "retry_wait", "copy_failed"
		} else if !verifyRemote(ctx, cfg.Executable, dst, expected) {
			state, reason = "retry_wait", "remote_checksum_mismatch"
		}
	} else {
		zero := int64(0)
		transferred = &zero
	}
	if ctx.Err() != nil {
		state, reason = "retry_wait", "interrupted"
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	txn, err := db.BeginTx(writeCtx, nil)
	if err != nil {
		return err
	}
	defer txn.Rollback()
	now := time.Now()
	if _, err = txn.ExecContext(writeCtx, `UPDATE uploads SET state=?,transferred=?,duration_ns=?,updated=?,reason=?
	WHERE destination=? AND dataset=? AND name=?`, state, transferred, now.Sub(start), now.UTC().Format(time.RFC3339Nano), reason, cfg.Remote, version, item.Name); err != nil {
		return err
	}
	if _, err = txn.ExecContext(writeCtx, `INSERT INTO upload_attempts(dataset,name,at,state,duration_ns,transferred,reason) VALUES(?,?,?,?,?,?,?)`,
		version, item.Name, start.UTC().Format(time.RFC3339Nano), state, now.Sub(start), transferred, reason); err != nil {
		return err
	}
	if err = txn.Commit(); err != nil {
		return err
	}
	if state != "verified" {
		return errors.New(reason)
	}
	return nil
}

func copyFile(ctx context.Context, cfg Settings, local, dst string) (*int64, error) {
	cmd := exec.CommandContext(ctx, cfg.Executable, "copyto", local, dst, "--immutable", "--checksum", "--bwlimit", cfg.Bandwidth,
		"--transfers", "1", "--checkers", "1", "--retries", "1", "--low-level-retries", "3", "--stats", "1s", "--stats-log-level", "NOTICE", "--use-json-log")
	cmd.WaitDelay = 5 * time.Second
	log, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	var observed *int64
	scanner := bufio.NewScanner(log)
	scanner.Buffer(make([]byte, 8*1024), 256*1024)
	for scanner.Scan() {
		var event struct{ Stats *struct{ Bytes int64 } }
		if json.Unmarshal(scanner.Bytes(), &event) == nil && event.Stats != nil {
			n := event.Stats.Bytes
			observed = &n
		}
	}
	if scanner.Err() != nil {
		_, _ = io.Copy(io.Discard, log)
	}
	err = cmd.Wait()
	return observed, err
}

func verifyRemote(ctx context.Context, executable, path, expected string) bool {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "md5sum", path, "--retries", "1", "--low-level-retries", "2")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return false
	}
	if err = cmd.Start(); err != nil {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(stdout, 4096))
	if len(data) == 4096 {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	fields := strings.Fields(string(data))
	return err == nil && waitErr == nil && len(fields) >= 2 && strings.EqualFold(fields[0], expected)
}

func Status(ctx context.Context, db *sql.DB, w io.Writer) error {
	rows, err := db.QueryContext(ctx, `SELECT dataset,state,count(*),coalesce(sum(source_bytes),0),sum(transferred),sum(attempts),coalesce(sum(duration_ns),0)
	FROM uploads GROUP BY dataset,state ORDER BY dataset,state`)
	if err != nil {
		return err
	}
	defer rows.Close()
	encode := json.NewEncoder(w)
	for rows.Next() {
		var dataset, state string
		var objects, source, attempts, duration int64
		var transferred *int64
		if err = rows.Scan(&dataset, &state, &objects, &source, &transferred, &attempts, &duration); err != nil {
			return err
		}
		if err = encode.Encode(map[string]any{"dataset": dataset, "state": state, "objects": objects, "source_bytes": source, "last_attempt_transferred_bytes": transferred, "attempts": attempts, "last_attempt_total_duration_ns": duration}); err != nil {
			return err
		}
	}
	return rows.Err()
}
