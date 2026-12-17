package main

import (
	"context"
	"sync"
	"time"

	sandbox "github.com/docker/sandbox-sdk/go"
)

const concurrentCreates = 5

func checkConcurrency(ctx context.Context, rep *Report) error {
	rec := newRecorder()
	c, err := newClient(rec, sandbox.WithClientRetryPolicy(sandbox.RetryPolicy{MaxAttempts: 1}))
	if err != nil {
		return err
	}
	type result struct {
		Suffix string           `json:"suffix"`
		Timing createTiming     `json:"timing"`
		Box    *sandbox.Sandbox `json:"-"`
	}
	results := make([]result, concurrentCreates)
	var wg sync.WaitGroup
	start := time.Now()
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			suffix := "conc-" + string(rune('a'+i))
			box, timing, _ := createBox(ctx, c, suffix, probeSpecOptions(sandbox.SizeMicro, 10*time.Minute))
			results[i] = result{Suffix: suffix, Timing: timing, Box: box}
		}()
	}
	wg.Wait()
	rep.Set("total_create_ms", time.Since(start).Milliseconds())

	deleteStart := time.Now()
	for i := range results {
		if results[i].Box == nil {
			continue
		}
		wg.Add(1)
		go func(box *sandbox.Sandbox) {
			defer wg.Done()
			_ = box.Delete(ctx)
		}(results[i].Box)
	}
	wg.Wait()
	rep.Set("total_delete_ms", time.Since(deleteStart).Milliseconds())
	rep.Set("results", results)
	rep.Set("wire", rec.Snapshot())
	return nil
}
