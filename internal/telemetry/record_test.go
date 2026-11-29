package telemetry

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"lacuna/internal/storage"
)

func TestDetectorAndMergeableRollup(t *testing.T) {
	cfg := Default()
	now := time.Now().Truncate(time.Minute)
	event := detector{name: "fixture", minimum: 10, values: make([]float64, 0, 5)}
	for i, value := range []float64{3, 3, 3, 11, 12, 13, 3} {
		if closed := event.observe(now.Add(time.Duration(i)*time.Second), value, cfg.Tail, true); closed {
			t.Fatal("closed before hysteresis finished")
		}
	}
	if !event.active || event.maximum != 13 || event.baseline != 3 {
		t.Fatalf("unexpected state %+v", event)
	}
	if !event.observe(now.Add(time.Minute), 3, cfg.Tail, true) {
		t.Fatal("did not close after tail")
	}
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("INSERT INTO runs VALUES('r','fixture','s','h',NULL,NULL,'{}','{}','v')"); err != nil {
		t.Fatal(err)
	}
	r := Run{ID: "r", db: db}
	for i := 1; i <= 2; i++ {
		if err = r.flush(ctx, []sample{{point{at: now.Add(time.Duration(i) * time.Second), cpu: float64(i), rss: 100}, 1}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var total, lo, hi float64
	err = db.QueryRow("SELECT n,total,minimum,maximum FROM rollups WHERE width=10 AND metric='cpu_one_core_percent'").Scan(&n, &total, &lo, &hi)
	if err != nil || n != 2 || total != 3 || lo != 1 || hi != 2 {
		t.Fatalf("%d %f %f %f %v", n, total, lo, hi, err)
	}
}
