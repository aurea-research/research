package scheduler

import (
	"context"
	crypto "crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"lacuna/internal/distill/provider"
	"lacuna/internal/quality"
	"lacuna/internal/storage"
	"lacuna/internal/tokenizer"
)

type job struct {
	ID, Prompt, Prefix, Suffix, Language, Source string
	Start, End, Budget, Attempts                 int
}

type Settings struct {
	Database, Run                    string
	Models                           []string
	Workers, Limit, SelectionPercent int
	Lease                            time.Duration
}

func Run(ctx context.Context, db *sql.DB, client provider.Client, cfg Settings, ref *tokenizer.Reference) error {
	lock, err := os.OpenFile(cfg.Database+".distill.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("another scheduler owns this database")
	}
	// The per-database lock proves that leases from an earlier process have no local owner.
	if _, err = db.ExecContext(ctx, "UPDATE jobs SET state='retry_wait',owner=NULL,deadline=0 WHERE state IN ('leased','processing')"); err != nil {
		return err
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO jobs(id,state)
		SELECT id,'pending' FROM samples s WHERE split='train' AND tokens IS NOT NULL AND tokenizer=?
		AND `+storage.Eligible+`
        AND (instr('0123456789abcdef',substr(s.id,1,1))*16+instr('0123456789abcdef',substr(s.id,2,1))-17)*100 < 256*?
		ON CONFLICT DO NOTHING`, ref.Revision, cfg.SelectionPercent); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var group sync.WaitGroup
	var mu sync.Mutex
	var tokenizerMu sync.Mutex
	var runErr error
	remaining := cfg.Limit
	gate := &concurrency{limit: cfg.Workers, maximum: cfg.Workers, changed: make(chan struct{})}
	for i := range cfg.Workers {
		group.Go(func() {
			err := worker(ctx, db, client, cfg, i, ref, &tokenizerMu, gate, func(reserve bool) bool {
				mu.Lock()
				defer mu.Unlock()
				if remaining == 0 {
					return false
				}
				if reserve {
					remaining--
				}
				return true
			})
			if err != nil {
				mu.Lock()
				if runErr == nil {
					runErr = err
				}
				mu.Unlock()
				cancel()
			}
		})
	}
	group.Wait()
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	_, cleanupErr := db.ExecContext(cleanup, "UPDATE jobs SET state='retry_wait',owner=NULL,deadline=0 WHERE state IN ('leased','processing')")
	if errors.Is(runErr, context.Canceled) {
		runErr = nil
	}
	return errors.Join(runErr, cleanupErr)
}

func lease(ctx context.Context, db *sql.DB, duration time.Duration, revision string) (job, string, error) {
	now := time.Now()
	owner := fmt.Sprintf("%x", crypto.Text())
	var item job
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return item, "", err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT j.id,s.prompt,s.prefix,s.suffix,s.lang,f.content,s.start,s.stop,s.budget,j.attempts
		FROM jobs j JOIN samples s ON s.id=j.id JOIN files f ON f.digest=s.digest
		WHERE (j.state='pending' OR (j.state='retry_wait' AND j.deadline<=?)) AND s.split='train' AND s.tokenizer=?
		AND `+storage.Eligible+`
		ORDER BY j.attempts,j.id LIMIT 1`, now.UnixMilli(), revision).Scan(&item.ID, &item.Prompt, &item.Prefix, &item.Suffix, &item.Language, &item.Source, &item.Start, &item.End, &item.Budget, &item.Attempts)
	if err != nil {
		return item, "", err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE jobs SET state='leased',owner=?,deadline=? WHERE id=?", owner, now.Add(duration).UnixMilli(), item.ID); err != nil {
		return item, "", err
	}
	return item, owner, tx.Commit()
}

func worker(ctx context.Context, db *sql.DB, client provider.Client, cfg Settings, index int, ref *tokenizer.Reference, tokenizerMu *sync.Mutex, gate *concurrency, take func(bool) bool) error {
	for ctx.Err() == nil && take(false) {
		item, owner, err := lease(ctx, db, cfg.Lease, ref.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			var next *int64
			if err = db.QueryRowContext(ctx, `SELECT min(j.deadline) FROM jobs j JOIN samples s ON s.id=j.id
                WHERE j.state='retry_wait' AND j.deadline>?
                 AND s.tokenizer=? AND s.split='train' AND `+storage.Eligible, time.Now().UnixMilli(), ref.Revision).Scan(&next); err != nil {
				return err
			}
			if next == nil {
				return nil
			}
			if err = provider.Wait(ctx, min(5*time.Second, time.Until(time.UnixMilli(*next)))); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !take(true) {
			_, err = db.ExecContext(ctx, "UPDATE jobs SET state='retry_wait',deadline=0,owner=NULL WHERE id=? AND owner=?", item.ID, owner)
			return err
		}
		if err = gate.acquire(ctx); err != nil {
			return err
		}
		model, err := available(ctx, db, cfg.Models, index)
		if err != nil {
			gate.release(provider.Result{}, err)
			return err
		}
		if _, err = db.ExecContext(ctx, "UPDATE jobs SET state='processing',model=?,deadline=? WHERE id=? AND owner=?",
			model, time.Now().Add(cfg.Lease).UnixMilli(), item.ID, owner); err != nil {
			gate.release(provider.Result{}, err)
			return err
		}
		requestCtx, requestCancel := context.WithDeadline(ctx, time.Now().Add(cfg.Lease-2*time.Minute))
		reply, requestErr := client.Complete(requestCtx, model, item.Prompt, item.Budget)
		requestCancel()
		if reply.Status == 429 || reply.Status == 425 || reply.Status == 401 || reply.Status == 403 || reply.Status >= 500 || reply.Retry > 0 {
			delay := max(reply.Retry, 15*time.Second)
			if reply.Status == 425 {
				delay = max(delay, 30*time.Minute)
			}
			if reply.Status == 401 || reply.Status == 403 {
				delay = max(delay, 24*time.Hour)
			}
			gateCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_, gateErr := db.ExecContext(gateCtx, `INSERT INTO provider_state VALUES('nvidia',?)
                ON CONFLICT(key) DO UPDATE SET until=max(until,excluded.until)`, time.Now().Add(delay).UnixMilli())
			stop()
			if gateErr != nil {
				gate.release(reply, gateErr)
				return gateErr
			}
		}
		gate.release(reply, requestErr)
		state, reason, completion, qualityState := "completed", "", reply.Content, ""
		var wait time.Duration
		var key string
		switch {
		case ctx.Err() != nil:
			state, reason = "retry_wait", "cancelled"
		case reply.Status == 401 || reply.Status == 403:
			state, reason, key, wait = "retry_wait", "auth_suspended", "nvidia", 24*time.Hour
		case reply.Status == 404:
			state, reason, key, wait = "retry_wait", "model_unavailable", model, 10*time.Minute
			index++
		case reply.Status == 429 || reply.Status == 425 || reply.Status >= 500:
			state, reason, key = "retry_wait", fmt.Sprintf("http_%d", reply.Status), "nvidia"
			wait = (15 * time.Second << min(item.Attempts, 5)) + time.Duration(randv2())
			if reply.Status == 425 {
				wait = max(wait, 30*time.Minute)
			}
		case requestErr != nil || reply.Status == 202:
			state, reason, wait = "retry_wait", "transport_or_pending", 15*time.Second<<min(item.Attempts, 5)
			var netErr net.Error
			if errors.As(requestErr, &netErr) && netErr.Timeout() {
				reason = "timeout"
			}
		case reply.Status != 200:
			state, reason = "failed_permanent", fmt.Sprintf("http_%d", reply.Status)
		default:
			completion, reason = quality.Structural(reply.Content, item.Prefix, item.Suffix)
			switch {
			case reply.Finish != nil && *reply.Finish == "length":
				state, qualityState, reason = "rejected", "truncated", "generation_limit"
			case reason != "":
				state, qualityState = "rejected", "rejected"
			case reply.Finish == nil || *reply.Finish != "stop":
				state, qualityState, reason = "rejected", "unverifiable", "finish_unknown"
			default:
				tokenizerMu.Lock()
				window, validationErr := ref.Prepare(tokenizer.Request{Prefix: item.Prefix, Suffix: item.Suffix, Completion: completion, Budget: item.Budget})
				tokenizerMu.Unlock()
				if validationErr != nil {
					state, reason = "retry_wait", "tokenizer_unavailable"
				} else if window == nil || window.Prefix != item.Prefix || window.Suffix != item.Suffix {
					state, qualityState, reason = "rejected", "rejected", "completion_token_budget"
				} else {
					qualityState, reason = quality.Syntax(ctx, item.Language, item.Source, item.Start, item.End, completion)
					if qualityState == "rejected" {
						state = "rejected"
					}
				}
			}
		}
		if reply.Retry > 0 && key != "nvidia" && reply.Status != 404 {
			key = "nvidia"
		}
		wait = max(wait, reply.Retry)
		if state == "retry_wait" && item.Attempts >= 4 && reason != "cancelled" && reason != "auth_suspended" && reason != "model_unavailable" {
			state = "failed_permanent"
		}
		writeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		err = finish(writeCtx, db, cfg.Run, item, owner, model, state, reason, completion, qualityState, key, wait, reply)
		stop()
		if err != nil {
			return err
		}
		if reason == "auth_suspended" || reason == "tokenizer_unavailable" {
			return errors.New(reason)
		}
	}
	return nil
}

func randv2() int64 { return rand.Int64N(int64(2 * time.Second)) }

func available(ctx context.Context, db *sql.DB, models []string, index int) (string, error) {
	for {
		var global int64
		err := db.QueryRowContext(ctx, "SELECT coalesce(max(until),0) FROM provider_state WHERE key='nvidia'").Scan(&global)
		if err != nil {
			return "", err
		}
		now := time.Now()
		if sleep := time.UnixMilli(global).Sub(now); sleep > 0 {
			if err = provider.Wait(ctx, sleep); err != nil {
				return "", err
			}
			continue
		}
		var first int64
		for i := range models {
			model := models[(i+index)%len(models)]
			var until int64
			if err = db.QueryRowContext(ctx, "SELECT coalesce(max(until),0) FROM provider_state WHERE key=?", model).Scan(&until); err != nil {
				return "", err
			}
			if until <= now.UnixMilli() {
				return model, nil
			}
			if first == 0 || until < first {
				first = until
			}
		}
		if err = provider.Wait(ctx, time.Until(time.UnixMilli(first))); err != nil {
			return "", err
		}
	}
}

func finish(ctx context.Context, db *sql.DB, run string, item job, owner, model, state, reason, completion, grade, key string, delay time.Duration, r provider.Result) error {
	now := time.Now()
	created := now.UTC().Format(time.RFC3339Nano)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if key != "" && delay > 0 {
		if _, err = tx.ExecContext(ctx, `INSERT INTO provider_state VALUES(?,?)
			ON CONFLICT(key) DO UPDATE SET until=max(until,excluded.until)`, key, now.Add(delay).UnixMilli()); err != nil {
			return err
		}
	}
	deadline := now.Add(delay).UnixMilli()
	if reason == "model_unavailable" {
		deadline = now.UnixMilli()
	}
	increment := 1
	if reason == "cancelled" || reason == "auth_suspended" || reason == "model_unavailable" {
		increment = 0
	}
	update, err := tx.ExecContext(ctx, "UPDATE jobs SET state=?,owner=NULL,deadline=?,attempts=attempts+?,reason=?,model=? WHERE id=? AND owner=?",
		state, deadline, increment, reason, model, item.ID, owner)
	if err != nil {
		return err
	}
	if changed, err := update.RowsAffected(); err != nil || changed != 1 {
		return errors.New("lease lost before commit")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO attempts(id,run,model,created,status,reason,sent,received,latency_ns,connect_ns,tls_ns,ttfb_ns,headers_ns,reused)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, item.ID, run, model, created, r.Status, reason, r.Sent, r.Received, r.Elapsed, r.Connect, r.TLS, r.TTFB, r.Headers, r.Reused); err != nil {
		return err
	}
	if grade != "" {
		if _, err = tx.ExecContext(ctx, `INSERT INTO results VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`,
			item.ID, model, completion, r.Finish, grade, reason, r.RequestID, created, r.Elapsed, r.Input, r.Output, r.Reasoning); err != nil {
			return err
		}
	}
	return tx.Commit()
}
