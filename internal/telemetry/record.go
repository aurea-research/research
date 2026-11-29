package telemetry

import (
	"context"
	"database/sql"
	"math"
	"slices"
	"time"
)

func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	return (sorted[(len(sorted)-1)/2] + sorted[len(sorted)/2]) / 2
}

type sample struct {
	point
	resolution int
}

func (r *Run) record(ctx context.Context, path string, cfg Settings) error {
	capacity := max(1, int(cfg.Window/cfg.Normal))
	cpu := detector{name: "cpu_one_core_percent", minimum: cfg.MinimumCPU, values: make([]float64, 0, capacity)}
	rss := detector{name: "rss_bytes", minimum: cfg.MinimumRSS, values: make([]float64, 0, capacity)}
	detectors := []*detector{&cpu, &rss}
	var previous point
	var lastFlush, lastPrune time.Time
	var pending []sample
	var closed []detector
	resolution := 1
	tick := time.NewTimer(cfg.Normal)
	defer tick.Stop()
	for {
		shutdown := false
		select {
		case <-ctx.Done():
			shutdown = true
		case <-tick.C:
		}
		p := measure(path, previous)
		previous = p
		pending = append(pending, sample{p, resolution})
		values := []float64{p.cpu, float64(p.rss)}
		for i, d := range detectors {
			if d.observe(p.at, values[i], cfg.Tail, resolution == 1) || (shutdown && d.active) {
				closed = append(closed, *d)
				d.active, d.over = false, 0
			}
		}
		if shutdown || p.at.Sub(lastFlush) >= 10*time.Second || len(pending) >= 128 {
			writeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := r.flush(writeCtx, pending, closed)
			cancel()
			if err != nil {
				return err
			}
			pending, closed = pending[:0], closed[:0]
			lastFlush = p.at
		}
		if shutdown {
			return nil
		}
		if p.at.Sub(lastPrune) >= time.Hour {
			if err := r.prune(ctx, p.at, cfg); err != nil && ctx.Err() == nil {
				return err
			}
			lastPrune = p.at
		}
		if cpu.active || rss.active {
			resolution = 100
			tick.Reset(cfg.High)
		} else {
			resolution = 1
			tick.Reset(cfg.Normal)
		}
	}
}

func (r *Run) flush(ctx context.Context, batch []sample, peaks []detector) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO observations(run,at,resolution,cpu_user_us,cpu_kernel_us,cpu_core,rss,hwm,heap,goroutines,wal,database_size,pss,virtual,threads,child_cpu_us,heap_used,heap_reserved,runtime_mem,objects,gc_count,gc_pause_ns,disk_free)
	VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, s := range batch {
		_, err = stmt.ExecContext(ctx, r.ID, s.at.UnixNano(), s.resolution, s.cpuUser, s.cpuKernel, s.cpu, known(s.rss), known(s.hwm), s.memory.HeapAlloc, s.goroutines, s.wal, s.size, known(s.pss), known(s.virtual), known(s.threads), s.cpuChild, s.memory.HeapInuse, s.memory.HeapSys, s.memory.Sys, s.memory.HeapObjects, s.memory.NumGC, s.memory.PauseTotalNs, s.available)
		if err != nil {
			return err
		}
	}
	if err = r.rollup(ctx, tx, batch); err != nil {
		return err
	}
	last := batch[len(batch)-1].at
	for _, p := range peaks {
		if _, err = tx.ExecContext(ctx, "INSERT INTO peaks VALUES(?,?,?,?,?,?,?)", r.ID, p.start.UnixNano(), last.UnixNano(), p.name, p.initial, p.maximum, p.baseline); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE runs SET heartbeat=? WHERE id=?", last.UTC().Format(time.RFC3339Nano), r.ID); err != nil {
		return err
	}
	return tx.Commit()
}

type aggregateKey struct {
	width  int64
	bucket int64
	metric string
}
type aggregate struct {
	count                   int64
	total, minimum, maximum float64
	bins                    map[int64]int64
}

func (r *Run) rollup(ctx context.Context, tx *sql.Tx, batch []sample) error {
	values := map[aggregateKey]*aggregate{}
	for _, s := range batch {
		// High-resolution samples stay available separately to avoid weighting peaks more heavily.
		if s.resolution != 1 {
			continue
		}
		for _, width := range []int64{10, 60} {
			for _, m := range []struct {
				name        string
				value, unit float64
			}{
				{"cpu_one_core_percent", s.cpu, 0.1}, {"rss_bytes", float64(s.rss), 1024},
				{"heap_bytes", float64(s.memory.HeapAlloc), 1024}, {"goroutines", float64(s.goroutines), 1},
			} {
				if m.value < 0 {
					continue
				}
				key := aggregateKey{width, s.at.Unix() / width * width, m.name}
				a := values[key]
				if a == nil {
					a = &aggregate{minimum: m.value, maximum: m.value, bins: map[int64]int64{}}
					values[key] = a
				}
				a.count++
				a.total += m.value
				a.minimum = min(a.minimum, m.value)
				a.maximum = max(a.maximum, m.value)
				// Bins are logarithmic with relative width at most 5% above one unit.
				bin := int64(math.Floor(math.Log1p(m.value/m.unit) / math.Log(1.05)))
				a.bins[bin]++
			}
		}
	}
	for k, a := range values {
		if _, err := tx.ExecContext(ctx, `INSERT INTO rollups VALUES(?,?,?,?,?,?,?,?)
            ON CONFLICT(run,width,bucket,metric) DO UPDATE
            SET n=n+excluded.n,total=total+excluded.total,minimum=min(minimum,excluded.minimum),maximum=max(maximum,excluded.maximum)`,
			r.ID, k.bucket, k.width, k.metric, a.count, a.total, a.minimum, a.maximum); err != nil {
			return err
		}
		for bin, n := range a.bins {
			if _, err := tx.ExecContext(ctx, `INSERT INTO rollup_histograms VALUES(?,?,?,?,?,?)
                ON CONFLICT(run,width,bucket,metric,bin) DO UPDATE SET n=n+excluded.n`, r.ID, k.bucket, k.width, k.metric, bin, n); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Run) prune(ctx context.Context, now time.Time, cfg Settings) error {
	for _, item := range []struct {
		query string
		args  []any
	}{
		{`DELETE FROM observations WHERE (run,at) IN (
            SELECT run,at FROM observations WHERE (resolution=1 AND at<?) OR (resolution=100 AND at<?) LIMIT 2048)`,
			[]any{now.AddDate(0, 0, -cfg.RawDays).UnixNano(), now.AddDate(0, 0, -cfg.HighDays).UnixNano()}},
		{`DELETE FROM rollups WHERE (run,bucket,width,metric) IN
            (SELECT run,bucket,width,metric FROM rollups WHERE (width=10 AND bucket<?) OR (width=60 AND bucket<?) LIMIT 2048)`,
			[]any{now.AddDate(0, 0, -30).Unix(), now.AddDate(0, 0, -365).Unix()}},
		{`DELETE FROM rollup_histograms WHERE (run,bucket,width,metric,bin) IN
            (SELECT run,bucket,width,metric,bin FROM rollup_histograms WHERE (width=10 AND bucket<?) OR (width=60 AND bucket<?) LIMIT 2048)`,
			[]any{now.AddDate(0, 0, -30).Unix(), now.AddDate(0, 0, -365).Unix()}},
	} {
		if _, err := r.db.ExecContext(ctx, item.query, item.args...); err != nil {
			return err
		}
	}
	return nil
}
