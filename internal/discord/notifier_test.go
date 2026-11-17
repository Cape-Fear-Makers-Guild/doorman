// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// fakeSend records posts and fails the first len(errs) of them with errs.
type fakeSend struct {
	mu    sync.Mutex
	errs  []error
	calls int
	sent  []*discordgo.MessageEmbed
}

func (f *fakeSend) send(_ context.Context, e *discordgo.MessageEmbed) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if len(f.errs) > 0 {
		err := f.errs[0]
		f.errs = f.errs[1:]
		return err
	}
	f.sent = append(f.sent, e)
	return nil
}

func (f *fakeSend) counts() (calls, sent int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, len(f.sent)
}

func testNotifier(f *fakeSend) *Notifier {
	n := newNotifier(f.send, NotifierConfig{}, nil)
	n.retryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	return n
}

func restErr(status int) error {
	return &discordgo.RESTError{Response: &http.Response{StatusCode: status}}
}

func report() reconcile.PassReport { return reconcile.PassReport{Recovered: true} }

func TestNotifier_RetriesTransientFailures(t *testing.T) {
	f := &fakeSend{errs: []error{errors.New("connection reset"), restErr(503)}}
	testNotifier(f).deliver(context.Background(), report())
	if calls, sent := f.counts(); calls != 3 || sent != 1 {
		t.Errorf("calls=%d sent=%d, want 3 attempts and the report sent", calls, sent)
	}
}

func TestNotifier_GivesUpAfterRetries(t *testing.T) {
	f := &fakeSend{errs: []error{restErr(500), restErr(500), restErr(500), restErr(500), restErr(500)}}
	testNotifier(f).deliver(context.Background(), report())
	if calls, sent := f.counts(); calls != 4 || sent != 0 {
		t.Errorf("calls=%d sent=%d, want 1 attempt + 3 retries, nothing sent", calls, sent)
	}
}

func TestNotifier_DoesNotRetryRejections(t *testing.T) {
	f := &fakeSend{errs: []error{restErr(403)}}
	testNotifier(f).deliver(context.Background(), report())
	if calls, _ := f.counts(); calls != 1 {
		t.Errorf("calls=%d, want a 403 tried once", calls)
	}
}

func TestNotifier_NotifyNeverBlocksAndDropsOldest(t *testing.T) {
	n := testNotifier(&fakeSend{}) // Run not started: nothing drains the queue
	done := make(chan struct{})
	go func() {
		for i := range queueSize + 5 {
			n.Notify(reconcile.PassReport{StartedAt: time.Unix(int64(i), 0)})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Notify blocked on a full queue")
	}
	if got := len(n.queue); got != queueSize {
		t.Fatalf("queue holds %d, want %d", got, queueSize)
	}
	if first := <-n.queue; first.StartedAt != time.Unix(5, 0) {
		t.Errorf("oldest kept = %v, want the first 5 dropped", first.StartedAt.Unix())
	}
}

func TestNotifier_RunDeliversInOrder(t *testing.T) {
	f := &fakeSend{}
	n := testNotifier(f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go n.Run(ctx)

	n.Notify(reconcile.PassReport{Recovered: true})
	n.Notify(reconcile.PassReport{Errors: []string{"boom"}})
	deadline := time.Now().Add(time.Second)
	for {
		if _, sent := f.counts(); sent == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("reports not delivered")
		}
		time.Sleep(time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sent[0].Color != goodColor || f.sent[1].Color != badColor {
		t.Errorf("delivered out of order")
	}
}
