package telemetry

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Filter struct {
	Run, Teacher, Language, Repo, Category string
	Since, Until                           time.Time
}

type Summary struct {
	Run                                                   string   `json:"run"`
	Started                                               string   `json:"started,omitempty"`
	Heartbeat                                             string   `json:"heartbeat,omitempty"`
	End                                                   string   `json:"end,omitempty"`
	EndKind                                               string   `json:"end_kind,omitempty"`
	Command                                               string   `json:"command,omitempty"`
	CPUCore                                               *float64 `json:"cpu_one_core_percent,omitempty"`
	CPUUS                                                 *int64   `json:"cpu_us,omitempty"`
	RSS                                                   *int64   `json:"rss_bytes,omitempty"`
	HWM                                                   *int64   `json:"rss_kernel_high_water_bytes,omitempty"`
	Attempts, Sent, Received, Timeouts, RateLimited       int64
	P50Millis, P90Millis, P95Millis, P99Millis, MaxMillis *float64
	Pending, Processing, Completed, Rejected              int64
	CooldownUntil                                         *int64
	Models                                                []Model
	Peaks                                                 []Peak
}

type Model struct {
	Model                         string
	Attempts, Completed, Rejected int64
}
type Peak struct {
	Metric            string
	Start, End        int64
	Maximum, Baseline float64
}

func Report(ctx context.Context, db *sql.DB, filter Filter) (Summary, error) {
	var s Summary
	s.Run = filter.Run
	if s.Run == "" {
		if err := db.QueryRowContext(ctx, "SELECT coalesce((SELECT id FROM runs ORDER BY started DESC LIMIT 1),'')").Scan(&s.Run); err != nil {
			return s, err
		}
	}
	var closed, reason *string
	if s.Run != "" {
		if err := db.QueryRowContext(ctx, "SELECT command,started,heartbeat,closed,reason FROM runs WHERE id=?", s.Run).Scan(&s.Command, &s.Started, &s.Heartbeat, &closed, &reason); err != nil {
			return s, err
		}
		if closed != nil {
			s.End, s.EndKind = *closed, "measured"
		} else if beat, e := time.Parse(time.RFC3339Nano, s.Heartbeat); e == nil && time.Since(beat) > 30*time.Second {
			s.End, s.EndKind = s.Heartbeat, "estimated_last_heartbeat"
		}
	}
	nsFrom, nsTo := int64(0), time.Now().Add(time.Minute).UnixNano()
	if !filter.Since.IsZero() {
		nsFrom = filter.Since.UnixNano()
	}
	if !filter.Until.IsZero() {
		nsTo = filter.Until.UnixNano()
	}
	err := db.QueryRowContext(ctx, "SELECT cpu_core,cpu_user_us+cpu_kernel_us,rss,hwm FROM observations WHERE run=? AND at BETWEEN ? AND ? ORDER BY at DESC LIMIT 1", s.Run, nsFrom, nsTo).Scan(&s.CPUCore, &s.CPUUS, &s.RSS, &s.HWM)
	if err != nil && err != sql.ErrNoRows {
		return s, err
	}
	var conditions []string
	var args []any
	for _, f := range [][2]string{{"a.model", filter.Teacher}, {"s.lang", filter.Language}, {"s.category", filter.Category}} {
		if f[1] != "" {
			conditions = append(conditions, f[0]+"=?")
			args = append(args, f[1])
		}
	}
	if filter.Repo != "" {
		conditions = append(conditions, "EXISTS(SELECT 1 FROM origins o WHERE o.digest=s.digest AND o.repo=?)")
		args = append(args, filter.Repo)
	}
	if filter.Run != "" || filter.Since.IsZero() && filter.Until.IsZero() {
		conditions = append(conditions, "a.run=?")
		args = append(args, s.Run)
	}
	if !filter.Since.IsZero() {
		conditions = append(conditions, "julianday(a.created)>=julianday(?)")
		args = append(args, filter.Since.UTC().Format(time.RFC3339Nano))
	}
	if !filter.Until.IsZero() {
		conditions = append(conditions, "julianday(a.created)<=julianday(?)")
		args = append(args, filter.Until.UTC().Format(time.RFC3339Nano))
	}
	from := ` FROM attempts a LEFT JOIN samples s ON s.id=a.id JOIN jobs j ON j.id=a.id`
	if len(conditions) > 0 {
		from += " WHERE " + strings.Join(conditions, " AND ")
	}
	err = db.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(sent),0),coalesce(sum(received),0),
	coalesce(sum(a.reason='timeout'),0),coalesce(sum(a.status=429),0)`+from, args...).Scan(&s.Attempts, &s.Sent, &s.Received, &s.Timeouts, &s.RateLimited)
	if err != nil {
		return s, err
	}
	if s.Attempts > 0 {
		for _, target := range []struct {
			q    int64
			dest **float64
		}{{50, &s.P50Millis}, {90, &s.P90Millis}, {95, &s.P95Millis}, {99, &s.P99Millis}, {100, &s.MaxMillis}} {
			var value float64
			query := "SELECT a.latency_ns/1000000.0" + from + " ORDER BY a.latency_ns LIMIT 1 OFFSET ?"
			if err = db.QueryRowContext(ctx, query, append(slices.Clone(args), (target.q*s.Attempts+99)/100-1)...).Scan(&value); err != nil {
				return s, err
			}
			*target.dest = &value
		}
	}
	err = db.QueryRowContext(ctx, `SELECT coalesce(sum(state IN ('pending','retry_wait')),0),coalesce(sum(state IN ('leased','processing')),0),
	coalesce(sum(state='completed'),0),coalesce(sum(state='rejected'),0) FROM jobs`).Scan(&s.Pending, &s.Processing, &s.Completed, &s.Rejected)
	if err != nil {
		return s, err
	}
	if err = db.QueryRowContext(ctx, "SELECT max(until) FROM provider_state WHERE key='nvidia' AND until>?", time.Now().UnixMilli()).Scan(&s.CooldownUntil); err != nil {
		return s, err
	}
	rows, err := db.QueryContext(ctx, `SELECT a.model,count(*),count(DISTINCT CASE WHEN j.model=a.model AND j.state='completed' THEN j.id END),
	count(DISTINCT CASE WHEN j.model=a.model AND j.state='rejected' THEN j.id END)`+from+" GROUP BY a.model ORDER BY a.model", args...)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var m Model
		if err = rows.Scan(&m.Model, &m.Attempts, &m.Completed, &m.Rejected); err != nil {
			rows.Close()
			return s, err
		}
		s.Models = append(s.Models, m)
	}
	if err = rows.Err(); err != nil {
		return s, err
	}
	rows, err = db.QueryContext(ctx, "SELECT metric,started,ended,maximum,baseline FROM peaks WHERE run=? AND started BETWEEN ? AND ? ORDER BY started DESC LIMIT 20", s.Run, nsFrom, nsTo)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var p Peak
		if err = rows.Scan(&p.Metric, &p.Start, &p.End, &p.Maximum, &p.Baseline); err != nil {
			return s, err
		}
		s.Peaks = append(s.Peaks, p)
	}
	return s, rows.Err()
}

func Render(w io.Writer, s Summary, format string) error {
	switch format {
	case "json":
		return json.NewEncoder(w).Encode(s)
	case "csv", "markdown", "html":
		data, err := json.Marshal(s)
		if err != nil {
			return err
		}
		var fields map[string]json.RawMessage
		if err = json.Unmarshal(data, &fields); err != nil {
			return err
		}
		keys := make([]string, 0, len(fields))
		for key := range fields {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		grid := [][]string{{"metric", "value"}}
		for _, key := range keys {
			grid = append(grid, []string{key, string(fields[key])})
		}
		if format == "csv" {
			out := csv.NewWriter(w)
			return out.WriteAll(grid)
		}
		if format == "markdown" {
			if _, err = fmt.Fprintln(w, "# Pipeline report\n\nWall end can be estimated from the last heartbeat. Missing process observations are unavailable. Bytes count observed HTTP bodies.\n\n| Metric | Value |\n| --- | --- |"); err != nil {
				return err
			}
			for _, line := range grid[1:] {
				if _, err = fmt.Fprintf(w, "| %s | %s |\n", line[0], strings.ReplaceAll(line[1], "|", "\\|")); err != nil {
					return err
				}
			}
			return nil
		}
		maximum := max(1, s.Completed, s.Pending, s.Processing, s.Rejected)
		type bar struct {
			Name string
			N    int64
		}
		view := struct {
			Rows [][]string
			Bars []bar
			Max  string
		}{grid, []bar{{"Completed", s.Completed}, {"Pending", s.Pending}, {"Processing", s.Processing}, {"Rejected", s.Rejected}}, strconv.FormatInt(maximum, 10)}
		page := template.Must(template.New("report").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><title>Pipeline report</title>
		<style>body{font:16px system-ui;max-width:1000px;margin:2rem auto;padding:0 1rem}table{border-collapse:collapse;width:100%}td,th{padding:.5rem;text-align:left;border-bottom:1px solid #aaa;overflow-wrap:anywhere}meter{width:16rem}</style>
		<h1>Pipeline report</h1><p>Missing observations are unavailable. A stale heartbeat estimates the end of a run. HTTP byte counts cover bodies.</p>
		<h2>Current queue</h2>{{range .Bars}}<div>{{.Name}} <meter max="{{$.Max}}" value="{{.N}}">{{.N}}</meter> {{.N}}</div>{{end}}
		<h2>Observations</h2><table>{{range .Rows}}<tr>{{range .}}<td>{{.}}</td>{{end}}</tr>{{end}}</table></html>`))
		return page.Execute(w, view)
	default:
		return fmt.Errorf("unsupported report format")
	}
}
