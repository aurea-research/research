package scheduler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"lacuna/internal/distill/provider"
	"lacuna/internal/storage"
	"lacuna/internal/tokenizer"
)

func TestLimitTruncationAndLeaseRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "queue.sqlite")
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`INSERT INTO files VALUES('f','go source');
	INSERT INTO origins VALUES('r','rev','f.go','b','f','MIT','now');
	INSERT INTO samples VALUES('01','f','go',1,2,'short','p','s','m','prompt','train',8,128,'rev');
	INSERT INTO samples VALUES('02','f','go',1,2,'short','p','s','m','prompt','test',8,128,'rev');
	INSERT INTO families VALUES('01','01'),('02','02');
	INSERT INTO jobs(id,state,owner,deadline) VALUES('01','processing','dead-process',9223372036854775807);`)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"choices":[{"finish_reason":"length","message":{"content":"  x","reasoning_content":"discard"}}]}`))
	}))
	defer srv.Close()
	client := provider.Client{HTTP: srv.Client(), URL: srv.URL}
	cfg := Settings{Database: path, Run: "fixture", Models: []string{provider.Kimi}, Workers: 2, Limit: 1, SelectionPercent: 100, Lease: 3 * time.Minute}
	ref := &tokenizer.Reference{Revision: "rev"}
	for range 2 {
		if err = Run(ctx, db, client, cfg, ref); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var status, quality, completion string
	if err = db.QueryRow(`SELECT j.state,r.quality,r.completion,(SELECT count(*) FROM jobs)
	FROM jobs j JOIN results r ON r.id=j.id WHERE j.id='01'`).Scan(&status, &quality, &completion, &n); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || n != 1 || status != "rejected" || quality != "truncated" || completion != "  x" {
		t.Fatalf("calls=%d jobs=%d status=%s quality=%s", calls.Load(), n, status, quality)
	}
}
