package changes_test

import (
	"slices"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/changes"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

const (
	lock     = ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK
	pending  = ladulasv1.ObserveTopic_OBSERVE_TOPIC_PENDING
	grants   = ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANTS
	activity = ladulasv1.ObserveTopic_OBSERVE_TOPIC_ACTIVITY
)

func receive(t *testing.T, calls <-chan []ladulasv1.ObserveTopic, within time.Duration) []ladulasv1.ObserveTopic {
	t.Helper()

	select {
	case changed := <-calls:
		return changed
	case <-time.After(within):
		t.Fatalf("no call within %s", within)

		return nil
	}
}

func TestWatchSaysWhatMoved(t *testing.T) {
	var hub changes.Hub

	// A touch before the watcher exists is not news to it.
	hub.Touch(activity)

	calls := make(chan []ladulasv1.ObserveTopic, 8)
	stop := hub.Watch(func(changed []ladulasv1.ObserveTopic) {
		calls <- changed
	}, 0)

	defer stop()

	start := time.Now()

	hub.Touch(pending, lock)

	got := receive(t, calls, time.Second)
	if !slices.Equal(got, []ladulasv1.ObserveTopic{lock, pending}) {
		t.Fatalf("changed = %v, want lock and pending", got)
	}

	if took := time.Since(start); took > 50*time.Millisecond {
		t.Errorf("a touch took %s to be told", took)
	}

	hub.TouchStore()

	got = receive(t, calls, time.Second)
	if !slices.Equal(got, changes.StoreTopics) {
		t.Fatalf("changed = %v, want the store topics", got)
	}

	if slices.Contains(got, pending) || slices.Contains(got, activity) {
		t.Errorf("a store write told %v, which the store does not hold", got)
	}
}

func TestWatchGathersABurst(t *testing.T) {
	var hub changes.Hub

	calls := make(chan []ladulasv1.ObserveTopic, 64)
	stop := hub.Watch(func(changed []ladulasv1.ObserveTopic) {
		calls <- changed
	}, 100*time.Millisecond)

	defer stop()

	// The first change after a quiet spell goes at once.
	hub.Touch(lock)

	start := time.Now()

	receive(t, calls, time.Second)

	if took := time.Since(start); took > 50*time.Millisecond {
		t.Errorf("the first change took %s", took)
	}

	// A burst inside the spacing is one call, after it.
	for range 20 {
		hub.Touch(grants)
	}

	hub.Touch(activity)

	got := receive(t, calls, time.Second)
	if !slices.Equal(got, []ladulasv1.ObserveTopic{grants, activity}) {
		t.Fatalf("changed = %v, want grants and activity", got)
	}

	select {
	case extra := <-calls:
		t.Errorf("a burst made a second call: %v", extra)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestStopEndsTheWatch(t *testing.T) {
	var hub changes.Hub

	calls := make(chan []ladulasv1.ObserveTopic, 8)
	stop := hub.Watch(func(changed []ladulasv1.ObserveTopic) {
		calls <- changed
	}, 0)

	stop()
	stop()

	hub.Touch(lock)

	select {
	case got := <-calls:
		t.Errorf("a stopped watch was told %v", got)
	case <-time.After(50 * time.Millisecond):
	}

	deadline := time.Now().Add(time.Second)
	for hub.Subscribers() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("a stopped watch is still subscribed")
		}

		time.Sleep(time.Millisecond)
	}
}

func TestName(t *testing.T) {
	if got := changes.Name(ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANT_USES); got != "grant_uses" {
		t.Errorf("Name = %q", got)
	}

	if got := len(changes.AllTopics()); got != len(ladulasv1.ObserveTopic_name)-1 {
		t.Errorf("AllTopics has %d topics", got)
	}
}
