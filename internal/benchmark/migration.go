package benchmark

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"lacuna/internal/migration"
	"lacuna/internal/storage"
)

type Result struct {
	Kind          string  `json:"kind"`
	Records       int     `json:"records"`
	Imported      int     `json:"imported"`
	Seconds       float64 `json:"seconds"`
	CPUSeconds    float64 `json:"cpu_seconds"`
	MaxRSSBytes   int64   `json:"process_high_water_rss_bytes"`
	GoHeapBytes   uint64  `json:"go_heap_at_end_bytes"`
	DatabaseBytes int64   `json:"db_and_wal_bytes_at_end"`
}

func Migration(ctx context.Context, n int) (Result, error) {
	result := Result{Kind: "synthetic_sqlite_legacy_import", Records: n}
	dir, err := os.MkdirTemp("", "pipeline-benchmark-")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(dir)
	for _, name := range []string{"seeds.jsonl", "eval_holdout.jsonl", "dataset_nvidia_distill.jsonl"} {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			return result, err
		}
		if name == "seeds.jsonl" {
			writer := bufio.NewWriterSize(f, 128*1024)
			for i := range n {
				if i%1024 == 0 && ctx.Err() != nil {
					f.Close()
					return result, ctx.Err()
				}
				if _, err = fmt.Fprintf(writer, `{"id":"%016x","lang":"go","file":"main.go","prompt":"<|fim_prefix|>package main\nfunc main() {\n<|fim_suffix|>\n}<|fim_middle|>"}`+"\n", i); err != nil {
					f.Close()
					return result, err
				}
			}
			if err = writer.Flush(); err != nil {
				f.Close()
				return result, err
			}
		}
		if err = f.Close(); err != nil {
			return result, err
		}
	}
	path := filepath.Join(dir, "benchmark.db")
	var before, after syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &before)
	start := time.Now()
	db, err := storage.Open(ctx, path)
	if err != nil {
		return result, err
	}
	defer db.Close()
	counts, err := migration.Import(ctx, db, dir)
	if err != nil {
		return result, err
	}
	result.Seconds = time.Since(start).Seconds()
	result.Imported = counts["seeds.jsonl"].Imported
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &after)
	cpu := func(r syscall.Rusage) float64 {
		return float64(r.Utime.Sec+r.Stime.Sec) + float64(r.Utime.Usec+r.Stime.Usec)/1e6
	}
	result.CPUSeconds = cpu(after) - cpu(before)
	result.MaxRSSBytes = after.Maxrss * 1024
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	result.GoHeapBytes = mem.HeapAlloc
	for _, name := range []string{path, path + "-wal"} {
		if info, err := os.Stat(name); err == nil {
			result.DatabaseBytes += info.Size()
		}
	}
	return result, nil
}
