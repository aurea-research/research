package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"lacuna/internal/benchmark"
	"lacuna/internal/collector/github"
	"lacuna/internal/collector/local"
	"lacuna/internal/config"
	"lacuna/internal/distill/provider"
	"lacuna/internal/distill/scheduler"
	"lacuna/internal/export"
	"lacuna/internal/extractor"
	"lacuna/internal/migration"
	"lacuna/internal/storage"
	"lacuna/internal/telemetry"
	"lacuna/internal/tokenizer"
	"lacuna/internal/upload"
)

const usage = "Aurea Research\n\nUsage: pipeline <collect|extract|distill|validate|migrate|export|stats|status|report|benchmark|doctor|upload> [options]"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, errout io.Writer) (runErr error) {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(out, usage)
		return err
	}
	command := args[0]
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(errout)
	dbPath := fs.String("db", "pipeline.sqlite", "SQLite database path")
	configPath := fs.String("config", "", "TOML configuration path")
	interval := time.Second
	tel := telemetry.Default()
	profilePath, profileKind := "", ""
	isWriter := command != "doctor" && command != "status" && command != "stats" && command != "report" && command != "validate" && command != "benchmark"
	if isWriter {
		fs.DurationVar(&tel.Normal, "sample-interval", tel.Normal, "normal metrics interval")
		fs.DurationVar(&tel.High, "peak-interval", tel.High, "high-resolution metrics interval")
		fs.IntVar(&tel.RawDays, "raw-days", tel.RawDays, "raw observation retention")
		fs.IntVar(&tel.HighDays, "peak-days", tel.HighDays, "high resolution retention")
		fs.StringVar(&profilePath, "profile-file", "", "optional profile output path")
		fs.StringVar(&profileKind, "profile-kind", "", "cpu, heap, goroutine, block, mutex or trace")
	}
	var uploadOptions upload.Settings
	var uploadStatus bool
	var (
		localPath, repo, license, revision, licenses, extensions, group                        string
		dir, output, format, strategy, model, python, script, tokenizerRevision                string
		dry, allowTeacher, once                                                                bool
		fileLimit, perFile, shardSize, distilledPct, workers, requestLimit, records, selection int
		byteLimit                                                                              int64
		total, connect, headers, period                                                        time.Duration
		filter                                                                                 telemetry.Filter
		since, until                                                                           string
	)
	switch command {
	case "collect":
		fs.StringVar(&localPath, "local", "", "authorized Git working tree")
		fs.StringVar(&repo, "repo", "", "repository identity, or GitHub owner/repo")
		fs.StringVar(&group, "group", "", "explicit immutable provenance family for related repositories")
		fs.StringVar(&revision, "revision", "", "full GitHub commit SHA")
		fs.StringVar(&license, "license", "", "confirmed license for local collection")
		fs.StringVar(&licenses, "allowed-licenses", "", "explicit comma-separated GitHub license allowlist")
		fs.StringVar(&extensions, "extra-extensions", "", "explicit comma-separated .rs,.zig")
		fs.IntVar(&fileLimit, "max-files", 500, "maximum eligible GitHub paths")
		fs.Int64Var(&byteLimit, "max-bytes", 64*1024*1024, "maximum observed GitHub response body bytes")
	case "extract", "distill":
		fs.StringVar(&python, "python", "python3", "Python tokenizer runtime")
		fs.StringVar(&script, "tokenizer-script", "training/tokenize_fim.py", "isolated official reference tokenizer")
		fs.StringVar(&tokenizerRevision, "tokenizer-revision", "df3ce67c0e24480f20468b6ef2894622d69eb73b", "full Qwen tokenizer/model commit SHA")
		if command == "extract" {
			fs.IntVar(&perFile, "samples-per-file", 2, "maximum candidate cuts per file")
		} else {
			fs.BoolVar(&allowTeacher, "allow-teacher-source", false, "confirm authorization to send source context")
			fs.StringVar(&model, "models", provider.Kimi+","+provider.Minimax, "NVIDIA teachers")
			fs.IntVar(&workers, "workers", 2, "maximum workers, within your provider allowance")
			fs.IntVar(&requestLimit, "max-requests", 100, "maximum HTTP attempts in this process")
			fs.IntVar(&selection, "selection-percent", 30, "deterministic train subset percentage for teacher candidates")
			fs.DurationVar(&total, "timeout", 300*time.Second, "whole request deadline")
			fs.DurationVar(&connect, "connect-timeout", 30*time.Second, "connection and TLS timeout")
			fs.DurationVar(&headers, "headers-timeout", 300*time.Second, "response-header timeout")
		}
	case "migrate":
		fs.StringVar(&dir, "input-dir", ".", "directory containing the three legacy JSONL files")
		fs.BoolVar(&dry, "dry-run", false, "simulate in an empty temporary database")
	case "export":
		fs.StringVar(&output, "output", "", "new output directory")
		fs.StringVar(&format, "format", "parquet", "jsonl or parquet")
		fs.StringVar(&strategy, "strategy", "original", "original, distilled or hybrid")
		fs.IntVar(&shardSize, "shard-rows", 0, "optional rows per shard cap")
		fs.IntVar(&distilledPct, "distilled-percent", 30, "hybrid distilled percentage")
	case "status", "stats", "report":
		fs.StringVar(&filter.Run, "run", "", "run ID, default latest")
		fs.StringVar(&filter.Teacher, "teacher", "", "teacher model filter")
		fs.StringVar(&filter.Language, "language", "", "language filter")
		fs.StringVar(&filter.Repo, "repo", "", "repository filter")
		fs.StringVar(&filter.Category, "category", "", "sample category filter")
		fs.StringVar(&since, "since", "", "RFC3339 lower bound")
		fs.StringVar(&until, "until", "", "RFC3339 upper bound")
		fs.DurationVar(&period, "last", 0, "relative time window, e.g. 1h, 24h, 168h")
		fs.DurationVar(&interval, "interval", time.Second, "status refresh interval")
		fs.BoolVar(&once, "once", false, "display status once")
		fs.StringVar(&format, "format", "json", "json, csv, markdown or html")
	case "benchmark":
		fs.IntVar(&records, "records", 14218, "synthetic records for the SQLite migration benchmark")
	case "upload":
		fs.StringVar(&uploadOptions.Source, "source", "data/exports", "finalized version or parent directory")
		fs.StringVar(&uploadOptions.Remote, "remote", "", "configured Google Drive Rclone remote and root")
		fs.StringVar(&uploadOptions.Executable, "rclone", "rclone", "Rclone executable")
		fs.StringVar(&uploadOptions.Bandwidth, "bwlimit", "4M", "Rclone bandwidth cap")
		fs.BoolVar(&uploadOptions.Watch, "watch", false, "watch for new finalized versions")
		fs.BoolVar(&uploadStatus, "status", false, "report transfer status without contacting Drive")
		fs.DurationVar(&uploadOptions.Interval, "watch-interval", 30*time.Second, "watch scan interval")
	case "validate", "doctor":
	default:
		return errors.New(usage)
	}
	if err := config.Parse(fs, args[1:], configPath); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if command == "upload" && uploadStatus {
		if uploadOptions.Watch {
			return errors.New("choose watch or status")
		}
		db, err := storage.ReadOnly(ctx, *dbPath)
		if err != nil {
			return err
		}
		defer db.Close()
		return upload.Status(ctx, db, out)
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if command == "benchmark" {
		if records < 1 || records > 10_000_000 {
			return errors.New("records must be between 1 and 10000000")
		}
		result, err := benchmark.Migration(ctx, records)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(result)
	}
	if command == "doctor" {
		return doctor(ctx, out, *dbPath)
	}
	if command == "migrate" && dry {
		tmp, err := os.MkdirTemp("", "pipeline-migrate-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		*dbPath = filepath.Join(tmp, "dry-run.sqlite")
	}
	if tel.High < 25*time.Millisecond || tel.Normal < tel.High || tel.Normal > 30*time.Second || tel.RawDays < 1 || tel.HighDays < 1 {
		return errors.New("invalid telemetry interval or retention")
	}
	if command == "collect" && (fileLimit < 1 || byteLimit < 1 || licenses == "" && localPath == "" || repo == "" || localPath != "" && license == "") {
		return errors.New("collect requires a repository and an explicit license policy")
	}
	if command == "export" && (output == "" || shardSize < 0 || distilledPct < 1 || distilledPct > 99 || (format != "parquet" && format != "jsonl")) {
		return errors.New("invalid export options")
	}
	if command == "extract" && (perFile < 1 || perFile > 64) {
		return errors.New("samples per file must be in [1,64]")
	}
	if command == "distill" && (!allowTeacher || os.Getenv("NVIDIA_API_KEY") == "" || workers < 1 || workers > 2 || requestLimit < 1 || selection < 1 || selection > 100 || total <= 0 || total > time.Hour || connect <= 0 || headers <= 0) {
		return errors.New("distill requires NVIDIA_API_KEY, source-upload authorization, 1–2 workers and positive limits")
	}
	for _, ext := range list(extensions) {
		if ext != ".rs" && ext != ".zig" {
			return errors.New("unsupported extra extension")
		}
	}
	for _, name := range list(model) {
		if name != provider.Kimi && name != provider.Minimax {
			return errors.New("unknown NVIDIA teacher")
		}
	}
	if command == "distill" && len(list(model)) == 0 {
		return errors.New("at least one teacher required")
	}
	absolute, err := filepath.Abs(*dbPath)
	if err != nil {
		return err
	}
	*dbPath = absolute
	if !isWriter {
		db, err := storage.ReadOnly(ctx, *dbPath)
		if err != nil {
			return err
		}
		defer db.Close()
		if command == "validate" {
			return audit(ctx, db, out)
		}
		if since != "" {
			filter.Since, err = time.Parse(time.RFC3339, since)
			if err != nil {
				return errors.New("invalid since timestamp")
			}
		}
		if until != "" {
			filter.Until, err = time.Parse(time.RFC3339, until)
			if err != nil {
				return errors.New("invalid until timestamp")
			}
		}
		if period < 0 || interval < 100*time.Millisecond || since != "" && period > 0 {
			return errors.New("invalid report period or refresh interval")
		}
		for {
			if period > 0 {
				filter.Since = time.Now().Add(-period)
			}
			report, err := telemetry.Report(ctx, db, filter)
			if err != nil {
				return err
			}
			if err = telemetry.Render(out, report, format); err != nil {
				return err
			}
			if command != "status" || once {
				return nil
			}
			if provider.Wait(ctx, interval) != nil {
				return nil
			}
		}
	}
	db, err := storage.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	closeProfile, err := profile(profilePath, profileKind)
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, closeProfile()) }()
	snapshot := map[string]string{}
	fs.VisitAll(func(f *flag.Flag) {
		switch f.Name {
		case "db", "config", "input-dir", "local", "output", "tokenizer-script", "python", "profile-file", "remote", "source", "rclone":
		default:
			snapshot[f.Name] = f.Value.String()
		}
	})
	var monitored *telemetry.Run
	if !dry {
		monitored, err = telemetry.Start(ctx, db, *dbPath, command, snapshot, tel)
		if err != nil {
			return err
		}
		defer func() {
			reason := "completed"
			if ctx.Err() != nil {
				reason = "cancelled"
			} else if runErr != nil {
				reason = "failed"
			}
			runErr = errors.Join(runErr, monitored.Close(reason))
		}()
	}
	switch command {
	case "upload":
		uploadOptions.Database = *dbPath
		return upload.Run(ctx, db, uploadOptions)
	case "collect":
		if localPath != "" {
			return local.Collect(ctx, db, localPath, repo, license, group, list(extensions))
		}
		c := github.Client{DB: db, HTTP: provider.HTTP(60*time.Second, 15*time.Second, 45*time.Second, 1), BaseURL: "https://api.github.com", Token: os.Getenv("GITHUB_TOKEN"), Remaining: byteLimit}
		defer c.HTTP.CloseIdleConnections()
		return c.Collect(ctx, repo, revision, group, list(licenses), list(extensions), fileLimit)
	case "extract", "distill":
		ref, err := tokenizer.Start(ctx, python, script, tokenizerRevision)
		if err != nil {
			return err
		}
		defer func() { runErr = errors.Join(runErr, ref.Close()) }()
		if command == "extract" {
			return extractor.Run(ctx, db, perFile, ref)
		}
		httpClient := provider.HTTP(total, connect, headers, workers)
		defer httpClient.CloseIdleConnections()
		c := provider.Client{HTTP: httpClient, URL: "https://integrate.api.nvidia.com/v1/chat/completions", Key: os.Getenv("NVIDIA_API_KEY")}
		return scheduler.Run(ctx, db, c, scheduler.Settings{Database: *dbPath, Run: monitored.ID, Models: list(model), Workers: workers, Limit: requestLimit, SelectionPercent: selection, Lease: total + 2*time.Minute}, ref)
	case "migrate":
		result, err := migration.Import(ctx, db, dir)
		if encodeErr := json.NewEncoder(out).Encode(result); encodeErr != nil {
			return errors.Join(err, encodeErr)
		}
		return err
	case "export":
		ro, err := storage.ReadOnly(ctx, *dbPath)
		if err != nil {
			return err
		}
		defer ro.Close()
		manifest, err := export.Run(ctx, ro, output, format, strategy, shardSize, distilledPct)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(manifest)
	}
	return nil
}

func list(raw string) []string {
	var values []string
	for _, item := range strings.Split(raw, ",") {
		if v := strings.TrimSpace(item); v != "" {
			values = append(values, v)
		}
	}
	return values
}

func doctor(ctx context.Context, out io.Writer, path string) error {
	var check = "unavailable"
	if db, err := storage.ReadOnly(ctx, path); err == nil {
		defer db.Close()
		if err = db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&check); err != nil {
			check = "check_failed"
		}
	}
	return json.NewEncoder(out).Encode(map[string]any{"sqlite": check, "nvidia_key_present": os.Getenv("NVIDIA_API_KEY") != "", "github_token_present": os.Getenv("GITHUB_TOKEN") != ""})
}

func audit(ctx context.Context, db *sql.DB, out io.Writer) error {
	counts := map[string]int64{}
	for name, query := range map[string]string{
		"samples":              "SELECT count(*) FROM samples",
		"legacy_rows":          "SELECT count(*) FROM legacy",
		"legacy_needs_review":  "SELECT count(*) FROM legacy WHERE quality!='accepted_functional'",
		"holdout_jobs":         "SELECT count(*) FROM jobs j JOIN samples s ON s.id=j.id WHERE s.split!='train'",
		"cross_split_families": "SELECT count(*) FROM (SELECT f.parent FROM families f JOIN samples s ON f.id=s.id GROUP BY f.parent HAVING count(DISTINCT s.split)>1)",
		"excluded_samples":     "SELECT count(*) FROM samples s WHERE NOT (" + storage.Eligible + ")",
		"unknown_legacy_end":   "SELECT count(*) FROM legacy WHERE source='dataset_nvidia_distill.jsonl' AND finish_reason IS NULL",
	} {
		var n int64
		if err := db.QueryRowContext(ctx, query).Scan(&n); err != nil {
			return err
		}
		counts[name] = n
	}
	if err := json.NewEncoder(out).Encode(counts); err != nil {
		return err
	}
	if counts["holdout_jobs"] > 0 {
		return errors.New("holdout leakage into teacher queue")
	}
	return nil
}
