package scheduler

import (
	"context"
	"sync"
	"time"

	"lacuna/internal/distill/provider"
)

type concurrency struct {
	mu                               sync.Mutex
	changed                          chan struct{}
	limit, maximum, inflight, stable int
	typical                          time.Duration
}

func (c *concurrency) acquire(ctx context.Context) error {
	for ctx.Err() == nil {
		c.mu.Lock()
		if c.inflight < c.limit {
			c.inflight++
			c.mu.Unlock()
			return nil
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
	return ctx.Err()
}

func (c *concurrency) release(reply provider.Result, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inflight--
	switch {
	case err != nil || reply.Status >= 500 || reply.Status == 429 || reply.Status == 425 || reply.Retry > 0:
		c.limit = max(1, c.limit/2)
		c.stable = 0
	case reply.Status != 200:
		c.stable = 0
	case c.typical > 0 && reply.Elapsed > 2*c.typical:
		c.stable = 0
	default:
		c.stable++
		if c.stable >= 12 {
			c.limit = min(c.maximum, c.limit+1)
			c.stable = 0
		}
	}
	if reply.Status == 200 {
		if c.typical <= 0 {
			c.typical = reply.Elapsed
		} else {
			c.typical = (c.typical*7 + reply.Elapsed) / 8
		}
	}
	close(c.changed)
	c.changed = make(chan struct{})
}
