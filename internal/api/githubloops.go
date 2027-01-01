package api

import (
	"cmp"
	"context"
	"fmt"

	"github.com/sunstoneinstitute/worklode/internal/store"
)

// GitHubLoops is one pass of each loop that writes to GitHub or repairs what
// Worklode knows of it, for a test with a clock of its own (Config.LoopsForTest).
// startGitHubLoops runs the same functions on real tickers.
type GitHubLoops struct {
	// MergeStatus posts the deploy-order statuses that are due (WL-REQ-1901),
	// every mergeStatusEvery.
	MergeStatus func(ctx context.Context)
	// ReviewGate opens reviews, posts the review statuses and lands what the gate
	// approved (WL-REQ-1777), every reviewGateEvery. more asks for another pass
	// after reviewGateSoon.
	ReviewGate func(ctx context.Context) (more bool)
	// ReviewSync looks for deliveries that were lost, every reviewSyncEvery.
	ReviewSync func(ctx context.Context)
	// LostPushes lands the merges whose push never came, every lostPushEvery. It
	// asks GitHub for nothing, so NewServer starts it by itself, also without an App.
	LostPushes func(ctx context.Context)
	// ReviewKick has an entry when ReviewGate should not wait for its next turn.
	ReviewKick <-chan struct{}
}

// startGitHubLoops starts the loops with cfg.BackgroundCtx, or hands them to
// cfg.LoopsForTest. Without a GitHub App there is nothing they could do.
func (s *server) startGitHubLoops() error {
	ctx, test := s.cfg.BackgroundCtx, s.cfg.LoopsForTest
	if s.appAuth == nil || ctx == nil && test == nil {
		return nil
	}
	// The review gate opens reviews as its own actor.
	if err := s.st.EnsureServiceActor(context.Background(), store.GateActorID, "Worklode"); err != nil {
		return fmt.Errorf("ensure %s actor: %w", store.GateActorID, err)
	}
	s.reviewGateKick = make(chan struct{}, 1)
	poster := &mergeStatusPoster{s: s, retries: map[string]mergeStatusRetry{}}
	gate := newReviewGateLoop(s, cmp.Or(s.cfg.EventPoll, reviewGateEvery))
	if test != nil {
		*test = GitHubLoops{MergeStatus: poster.post, ReviewGate: gate.pass, ReviewSync: s.syncGatedRepos, LostPushes: s.takeLostPushes, ReviewKick: s.reviewGateKick}
		return nil
	}
	go lockSweepLoop(ctx, cmp.Or(s.cfg.EventPoll, mergeStatusEvery), poster.post)
	go gate.run(ctx)
	go lockSweepLoop(ctx, cmp.Or(s.cfg.EventPoll, reviewSyncEvery), s.syncGatedRepos)
	return nil
}
