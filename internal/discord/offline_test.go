// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/reconcile"
)

type offlineRunner struct{ done chan reconcile.Outcome }

func (r offlineRunner) Start(bool) (<-chan reconcile.Outcome, bool) { return r.done, true }

type sink struct {
	mu    sync.Mutex
	kinds []string
}

func (s *sink) post(kind string, _ *discordgo.MessageEmbed) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kinds = append(s.kinds, kind)
}

func (s *sink) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.kinds...)
}

// An offline bot answers commands without a gateway, and posts a started
// pass's outcome and its Notifier's reports to the sink.
func TestOfflineBot_SimulateAndPost(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &sink{}
	done := make(chan reconcile.Outcome, 1)
	bot, err := NewOffline(ctx, Config{}, stubReporter{}, &Sync{Runner: offlineRunner{done}}, s.post, nil)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := bot.Simulate("status", "tester")
	if err != nil || reply == nil {
		t.Fatalf("status: %v %v", reply, err)
	}
	if reply, err = bot.Simulate("check", "tester"); err != nil || reply == nil {
		t.Fatalf("check: %v", err)
	}
	done <- reconcile.Outcome{}
	deadline := time.Now().Add(2 * time.Second)
	for len(s.got()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := s.got(); len(got) != 1 || got[0] != "outcome" {
		t.Errorf("posted %v, want one outcome", got)
	}
	if err := bot.postEmbed(ctx, &discordgo.MessageEmbed{}); err != nil || len(s.got()) != 2 || s.got()[1] != "report" {
		t.Errorf("notifier post went %v (%v)", s.got(), err)
	}
	if _, err := bot.Simulate("nope", "tester"); err == nil {
		t.Error("unknown command simulated")
	}
}
