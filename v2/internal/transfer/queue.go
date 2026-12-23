// Package transfer coordinates bounded concurrent jobs with cancellation and explicit retry.
package transfer

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"nextshell.dev/v2/internal/sftpfs"
	"slices"
	"sync"
	"time"
)

type Job struct {
	ID, Label, State, Error string
	Bytes, Total            int64  // Total is 0 when unknown
	Items                   bool   // Bytes and Total count items (a deletion), not bytes
	Session, Target         string // the sessions it uses; Target only when it writes to another one
	Attempt                 int
	Started, Finished       time.Time
	Exists                  *sftpfs.Existing // it failed on this file, which Replace may let it replace
}
type Work func(context.Context, func(int64)) error

type totalKey struct{}

// SetTotal tells the job running with ctx how many bytes it will move, for a percentage.
func SetTotal(ctx context.Context, n int64) {
	if set, ok := ctx.Value(totalKey{}).(func(int64)); ok {
		set(n)
	}
}

type agreedKey struct{}

// Agreed is the file the user agreed that the job running with ctx may replace, nil for none.
func Agreed(ctx context.Context) *sftpfs.Existing {
	x, _ := ctx.Value(agreedKey{}).(*sftpfs.Existing)
	return x
}

type item struct {
	job    Job
	work   Work
	ctx    context.Context
	cancel context.CancelFunc
	agreed *sftpfs.Existing // see Agreed
}
type Queue struct {
	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	items  []*item
	slots  chan struct{}
	wg     sync.WaitGroup
	wake   func()
	closed bool
}

func New(concurrency int, wake func()) *Queue {
	if concurrency < 1 {
		concurrency = 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Queue{ctx: ctx, cancel: cancel, slots: make(chan struct{}, concurrency), wake: wake}
}
func (q *Queue) notify() {
	if q.wake != nil {
		q.wake()
	}
}
func (q *Queue) Add(label string, work Work) (string, error) {
	return q.AddJob(Job{Label: label}, work)
}

// AddJob is Add for a job that says more than its label: Items, Session and Target.
func (q *Queue) AddJob(job Job, work Work) (string, error) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return "", errors.New("queue closed")
	}
	ctx, cancel := context.WithCancel(q.ctx)
	it := &item{job: Job{ID: uuid.NewString(), Label: job.Label, State: "queued", Attempt: 1, Items: job.Items, Session: job.Session, Target: job.Target}, work: work, ctx: ctx, cancel: cancel}
	q.items = append(q.items, it)
	q.wg.Add(1)
	q.mu.Unlock()
	go q.run(it)
	q.notify()
	return it.job.ID, nil
}
func (q *Queue) run(it *item) {
	defer q.wg.Done()
	select {
	case q.slots <- struct{}{}:
	case <-it.ctx.Done():
		q.finish(it, it.ctx.Err())
		return
	}
	defer func() { <-q.slots }()
	q.mu.Lock()
	it.job.State = "running"
	it.job.Started = time.Now()
	q.mu.Unlock()
	q.notify()
	err := it.ctx.Err()
	if err == nil {
		ctx := context.WithValue(it.ctx, totalKey{}, func(n int64) { q.mu.Lock(); it.job.Total = n; q.mu.Unlock() })
		ctx = context.WithValue(ctx, agreedKey{}, it.agreed)
		err = it.work(ctx, func(n int64) { q.mu.Lock(); it.job.Bytes = n; q.mu.Unlock(); q.notify() })
	}
	if it.ctx.Err() != nil {
		err = it.ctx.Err()
	}
	q.finish(it, err)
}
func (q *Queue) finish(it *item, err error) {
	q.mu.Lock()
	it.job.State = "done"
	if err != nil {
		it.job.State = "failed"
		it.job.Error = err.Error()
		if errors.Is(err, context.Canceled) {
			it.job.State = "cancelled"
		}
		var exists *sftpfs.ExistsError
		if errors.As(err, &exists) {
			it.agreed = nil // not the file agreed on, or none was
			if exists.Replaceable {
				found := exists.Existing
				it.job.Exists = &found
			}
		}
	}
	it.job.Finished = time.Now()
	it.cancel()
	q.mu.Unlock()
	q.notify()
}
func (q *Queue) List() []Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]Job, len(q.items))
	for i, it := range q.items {
		out[i] = it.job
	}
	return out
}
func (q *Queue) Cancel(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, it := range q.items {
		if it.job.ID == id {
			it.cancel()
		}
	}
}

// Retry runs a failed or cancelled job again. It may still replace the file an earlier Replace agreed to,
// if that is unchanged, and no other.
func (q *Queue) Retry(id string) error { return q.again(id, nil) }

// Replace runs a job again that failed because of seen, the Exists of that very failure, and lets it
// replace that file as it was. A job that was run again since has another failure, and is left alone.
func (q *Queue) Replace(id string, seen *sftpfs.Existing) error {
	if seen == nil {
		return errors.New("no file to replace")
	}
	return q.again(id, seen)
}
func (q *Queue) again(id string, seen *sftpfs.Existing) error {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return errors.New("queue closed")
	}
	for i, it := range q.items {
		if it.job.ID != id {
			continue
		}
		if it.job.State != "failed" && it.job.State != "cancelled" {
			q.mu.Unlock()
			return errors.New("only failed/cancelled jobs may retry")
		}
		agreed := it.agreed
		if seen != nil {
			if it.job.Exists != seen {
				q.mu.Unlock()
				return errors.New("the job has changed since")
			}
			agreed = seen
		}
		ctx, cancel := context.WithCancel(q.ctx)
		next := &item{job: Job{ID: it.job.ID, Label: it.job.Label, State: "queued", Attempt: it.job.Attempt + 1, Items: it.job.Items, Session: it.job.Session, Target: it.job.Target}, ctx: ctx, cancel: cancel, work: it.work, agreed: agreed}
		q.items[i] = next
		q.wg.Add(1)
		q.mu.Unlock()
		go q.run(next)
		q.notify()
		return nil
	}
	q.mu.Unlock()
	return errors.New("unknown job")
}
func (q *Queue) Close() { q.mu.Lock(); q.closed = true; q.cancel(); q.mu.Unlock(); q.wg.Wait() }

// ClearCompleted removes only successful jobs, retaining failures for retry and active work.
func (q *Queue) ClearCompleted() int { return q.clear("done") }

// ClearFailed removes the failed and cancelled jobs, which were kept for a retry.
func (q *Queue) ClearFailed() int { return q.clear("failed", "cancelled") }
func (q *Queue) clear(states ...string) int {
	q.mu.Lock()
	original := q.items
	kept := original[:0]
	n := 0
	for _, it := range q.items {
		if slices.Contains(states, it.job.State) {
			n++
		} else {
			kept = append(kept, it)
		}
	}
	clear(original[len(kept):])
	q.items = kept
	q.mu.Unlock()
	if n > 0 {
		q.notify()
	}
	return n
}

// Dismiss drops one job that has ended (done, failed or cancelled) from the list; a job that is queued or
// running stays.
func (q *Queue) Dismiss(id string) {
	q.mu.Lock()
	n := len(q.items)
	q.items = slices.DeleteFunc(q.items, func(it *item) bool {
		return it.job.ID == id && it.job.State != "queued" && it.job.State != "running"
	})
	changed := len(q.items) != n
	q.mu.Unlock()
	if changed {
		q.notify()
	}
}
func (q *Queue) CancelAll() {
	q.mu.Lock()
	for _, it := range q.items {
		if it.job.State == "running" || it.job.State == "queued" {
			it.cancel()
		}
	}
	q.mu.Unlock()
	q.notify()
}
