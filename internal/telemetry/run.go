package telemetry

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type Settings struct {
	Normal, High, Tail     time.Duration
	Window                 time.Duration
	MinimumCPU, MinimumRSS float64
	RawDays, HighDays      int
}

func Default() Settings {
	return Settings{time.Second, 100 * time.Millisecond, 30 * time.Second, 5 * time.Minute, 10, 64 * 1024 * 1024, 7, 30}
}

type point struct {
	at                                                                                              time.Time
	cpuUser, cpuKernel, cpuChild, rss, hwm, pss, virtual, threads, goroutines, wal, size, available int64
	memory                                                                                          runtime.MemStats
	cpu                                                                                             float64
}

type Run struct {
	ID   string
	done chan error
	stop context.CancelFunc
	db   *sql.DB
}

func Start(ctx context.Context, db *sql.DB, path, command string, config any, cfg Settings) (*Run, error) {
	id := rand.Text()
	version := runtime.Version()
	if info, ok := debug.ReadBuildInfo(); ok {
		version += " " + info.Main.Version
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				version += " " + setting.Value
			}
		}
	}
	now := time.Now().UTC()
	snapshot, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	system, _ := json.Marshal(map[string]any{"os": runtime.GOOS, "arch": runtime.GOARCH, "cpus": runtime.NumCPU(), "gomaxprocs": runtime.GOMAXPROCS(0)})
	if _, err = db.ExecContext(ctx, `INSERT INTO runs VALUES(?,?,?,?,NULL,NULL,?,?,?)`, id, command, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), string(snapshot), string(system), version); err != nil {
		return nil, err
	}
	recordCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	run := &Run{id, make(chan error, 1), stop, db}
	go func() { run.done <- run.record(recordCtx, path, cfg) }()
	return run, nil
}

func (r *Run) Close(reason string) error {
	r.stop()
	err := <-r.done
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err != nil {
		reason = "telemetry_failed"
	}
	_, closeErr := r.db.ExecContext(ctx, "UPDATE runs SET closed=?,reason=? WHERE id=?", time.Now().UTC().Format(time.RFC3339Nano), reason, r.ID)
	if err != nil {
		return err
	}
	return closeErr
}

func measure(path string, previous point) point {
	p := point{at: time.Now(), rss: -1, hwm: -1, pss: -1, virtual: -1, threads: -1}
	var self, children syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &self) == nil {
		p.cpuUser = self.Utime.Sec*1e6 + self.Utime.Usec
		p.cpuKernel = self.Stime.Sec*1e6 + self.Stime.Usec
		if !previous.at.IsZero() {
			p.cpu = float64(p.cpuUser+p.cpuKernel-previous.cpuUser-previous.cpuKernel) / float64(p.at.Sub(previous.at).Microseconds()) * 100
		}
	}
	if syscall.Getrusage(syscall.RUSAGE_CHILDREN, &children) == nil {
		p.cpuChild = children.Utime.Sec*1e6 + children.Utime.Usec + children.Stime.Sec*1e6 + children.Stime.Usec
	}
	proc("/proc/self/status", map[string]*int64{"VmRSS:": &p.rss, "VmHWM:": &p.hwm, "VmSize:": &p.virtual, "Threads:": &p.threads})
	proc("/proc/self/smaps_rollup", map[string]*int64{"Pss:": &p.pss})
	p.goroutines = int64(runtime.NumGoroutine())
	runtime.ReadMemStats(&p.memory)
	if info, err := os.Stat(path); err == nil {
		p.size = info.Size()
	}
	if info, err := os.Stat(path + "-wal"); err == nil {
		p.wal = info.Size()
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(path, &fs) == nil {
		p.available = int64(fs.Bavail) * int64(fs.Bsize)
	}
	return p
}

func proc(name string, fields map[string]*int64) {
	f, err := os.Open(name)
	if err != nil {
		return
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		parts := strings.Fields(s.Text())
		if len(parts) < 2 {
			continue
		}
		if target, ok := fields[parts[0]]; ok {
			if n, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
				if len(parts) > 2 && parts[2] == "kB" {
					n *= 1024
				}
				*target = n
			}
		}
	}
}

func known(value int64) any {
	if value < 0 {
		return nil
	}
	return value
}

type detector struct {
	name                       string
	minimum                    float64
	values                     []float64
	cursor, over               int
	active                     bool
	start, last                time.Time
	initial, maximum, baseline float64
}

func (d *detector) observe(at time.Time, value float64, tail time.Duration, normal bool) bool {
	baseline := median(d.values)
	threshold := max(d.minimum, 2*baseline)
	if value >= threshold {
		d.over++
	} else {
		d.over = 0
	}
	if !d.active && d.over >= 3 {
		d.active = true
		d.start, d.initial, d.maximum, d.baseline = at, value, value, baseline
	}
	if d.active {
		d.maximum = max(d.maximum, value)
		if value >= threshold*0.8 || d.last.Before(d.start) {
			d.last = at
		}
		return at.Sub(d.last) >= tail
	}
	if normal && value >= 0 {
		if len(d.values) < cap(d.values) {
			d.values = append(d.values, value)
		} else {
			d.values[d.cursor] = value
		}
		d.cursor = (d.cursor + 1) % cap(d.values)
	}
	return false
}
