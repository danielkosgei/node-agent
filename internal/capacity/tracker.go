// Package capacity provides capacity tracking for the node agent.
// It tracks active deployments and available slots for scheduling.
package capacity

import (
	"errors"
	"sync"
)

// Common errors returned by capacity operations.
var (
	// ErrCapacityExhausted is returned when the node has no available deployment slots.
	ErrCapacityExhausted = errors.New("capacity exhausted: no available deployment slots")
)

// Tracker tracks the capacity of a node agent.
// It maintains the count of active deployments and calculates available slots.
type Tracker interface {
	// MaxSlots returns the maximum number of concurrent deployments.
	MaxSlots() int32
	// ActiveDeployments returns the current number of active deployments.
	ActiveDeployments() int32
	// AvailableSlots returns the number of available deployment slots.
	AvailableSlots() int32
	// Reserve attempts to reserve a deployment slot.
	// Returns ErrCapacityExhausted if no slots are available.
	Reserve() error
	// Release releases a deployment slot.
	Release()
	// HasCapacity returns true if there is at least one available slot.
	HasCapacity() bool
}

// tracker implements the Tracker interface.
type tracker struct {
	maxSlots          int32
	activeDeployments int32
	mu                sync.RWMutex
}

// NewTracker creates a new capacity tracker with the specified maximum slots.
func NewTracker(maxSlots int32) Tracker {
	if maxSlots <= 0 {
		maxSlots = 10 // Default to 10 if invalid
	}
	return &tracker{
		maxSlots:          maxSlots,
		activeDeployments: 0,
	}
}

// MaxSlots returns the maximum number of concurrent deployments.
func (t *tracker) MaxSlots() int32 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.maxSlots
}

// ActiveDeployments returns the current number of active deployments.
func (t *tracker) ActiveDeployments() int32 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.activeDeployments
}

// AvailableSlots returns the number of available deployment slots.
// This equals MaxSlots - ActiveDeployments.
func (t *tracker) AvailableSlots() int32 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.maxSlots - t.activeDeployments
}

// Reserve attempts to reserve a deployment slot.
// Returns ErrCapacityExhausted if no slots are available.
func (t *tracker) Reserve() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.activeDeployments >= t.maxSlots {
		return ErrCapacityExhausted
	}

	t.activeDeployments++
	return nil
}

// Release releases a deployment slot.
// It decrements the active deployment count, but never below zero.
func (t *tracker) Release() {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.activeDeployments > 0 {
		t.activeDeployments--
	}
}

// HasCapacity returns true if there is at least one available slot.
func (t *tracker) HasCapacity() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.activeDeployments < t.maxSlots
}

// SetActiveDeployments sets the active deployment count.
// This is useful for reconciliation on startup.
func (t *tracker) SetActiveDeployments(count int32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if count < 0 {
		count = 0
	}
	if count > t.maxSlots {
		count = t.maxSlots
	}
	t.activeDeployments = count
}
