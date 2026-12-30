package model

import "time"

// Lease is an actor's exclusive hold on a task, bound to a worktree.
type Lease struct {
	TaskID     string    `json:"task_id"`
	ActorID    string    `json:"actor_id"`
	Worktree   string    `json:"worktree"`
	AcquiredAt time.Time `json:"acquired_at"`
	RenewedAt  time.Time `json:"renewed_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	// Setup is what the work was meant to run on when it was claimed: the
	// recommendation of that moment, or what the claimer stated, which sets
	// SetupChosen. Absent when there was neither.
	Setup       *Setup `json:"setup,omitempty"`
	SetupChosen bool   `json:"setup_chosen,omitempty"`
}
