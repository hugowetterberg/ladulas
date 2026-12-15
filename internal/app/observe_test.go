package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hugowetterberg/ladulas/internal/app"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// The Observe stream (decision CE): told, not asking. What is worth proving
// is the budget — a seal reaches a client well inside the 300 ms a person
// notices — and the shape of the conversation: a topic that joins the set is
// answered at once, sending the set again sends nothing, a topic nothing
// touches yet still arrives by the slow tick, and a client that hangs up
// leaves nothing behind in the daemon.

// observation is one open stream and the events arriving on it.
type observation struct {
	stream *connect.BidiStreamForClient[ladulasv1.ObserveRequest, ladulasv1.ObserveEvent]
	events chan *ladulasv1.ObserveEvent
	cancel context.CancelFunc
}

func observe(t *testing.T, inst *instance) *observation {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	client := localapi.NewStreamingControlClient(inst.Config.ControlSocket)
	stream := client.Observe(ctx)

	// Hanging up is closing the stream; see localapi.Observer.
	context.AfterFunc(ctx, func() {
		_ = stream.CloseRequest()
		_ = stream.CloseResponse()
	})

	o := &observation{
		stream: stream,
		events: make(chan *ladulasv1.ObserveEvent, 64),
		cancel: cancel,
	}

	go func() {
		defer close(o.events)

		for {
			event, err := stream.Receive()
			if err != nil {
				if ctx.Err() == nil {
					t.Errorf("receive: %v", err)
				}

				return
			}

			o.events <- event
		}
	}()

	return o
}

func (o *observation) want(t *testing.T, topics ...ladulasv1.ObserveTopic) {
	t.Helper()

	if err := o.stream.Send(&ladulasv1.ObserveRequest{Topics: topics}); err != nil {
		t.Fatalf("send the set: %v", err)
	}
}

// next is the next event, failing the test if none arrives within limit.
func (o *observation) next(t *testing.T, limit time.Duration) *ladulasv1.ObserveEvent {
	t.Helper()

	select {
	case event, ok := <-o.events:
		if !ok {
			t.Fatal("the stream ended")
		}

		return event
	case <-time.After(limit):
		t.Fatalf("no event within %v", limit)
	}

	return nil
}

// quiet fails the test if an event arrives within limit.
func (o *observation) quiet(t *testing.T, limit time.Duration) {
	t.Helper()

	select {
	case event := <-o.events:
		t.Fatalf("an event arrived when nothing had changed: %v", event)
	case <-time.After(limit):
	}
}

// slowTickNever keeps the slow tick out of a test that is about something
// else.
func slowTickNever(cfg *app.Config) {
	cfg.ObserveSlowTick = time.Hour
}

func TestObserveSealReachesTheClientAtOnce(t *testing.T) {
	inst := startWith(t, slowTickNever)
	o := observe(t, inst)

	o.want(t, ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK)

	first := o.next(t, 5*time.Second)
	if first.GetLock().GetState() != ladulasv1.LockState_LOCK_STATE_UNLOCKED {
		t.Fatalf("the first lock event says %v", first.GetLock())
	}

	sealed := time.Now()

	inst.lock(t, true)

	event := o.next(t, time.Second)
	elapsed := time.Since(sealed)

	if event.GetLock().GetState() != ladulasv1.LockState_LOCK_STATE_SEALED {
		t.Fatalf("the lock event after sealing says %v", event.GetLock())
	}

	// The seal call itself is inside the measurement, and it is what takes
	// the time; the event follows it.
	if elapsed > 50*time.Millisecond {
		t.Errorf("the seal took %v to reach the client", elapsed)
	}

	if event.GetSeq() <= first.GetSeq() {
		t.Errorf("seq went from %d to %d", first.GetSeq(), event.GetSeq())
	}
}

func TestObserveSendsATopicThatJoinsTheSetAtOnce(t *testing.T) {
	inst := startWith(t, slowTickNever)
	o := observe(t, inst)

	o.want(t, ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK)
	o.next(t, 5*time.Second)

	o.want(t,
		ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK,
		ladulasv1.ObserveTopic_OBSERVE_TOPIC_SETTINGS)

	event := o.next(t, time.Second)
	if event.GetTopic() != ladulasv1.ObserveTopic_OBSERVE_TOPIC_SETTINGS ||
		event.GetSettings().GetPolicy() == nil {
		t.Fatalf("the topic that joined was answered with %v", event)
	}

	// The lock was already in the set, so it is not sent again.
	o.quiet(t, 200*time.Millisecond)
}

func TestObserveSendingTheSetAgainSendsNothing(t *testing.T) {
	inst := startWith(t, slowTickNever)
	o := observe(t, inst)

	set := []ladulasv1.ObserveTopic{
		ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK,
		ladulasv1.ObserveTopic_OBSERVE_TOPIC_KEYS,
	}

	o.want(t, set...)
	o.next(t, 5*time.Second)
	o.next(t, 5*time.Second)

	o.want(t, set...)
	o.quiet(t, 300*time.Millisecond)
}

func TestObserveSlowTickSendsAChange(t *testing.T) {
	inst := startWith(t, func(cfg *app.Config) {
		cfg.ObserveSlowTick = 50 * time.Millisecond
	})
	o := observe(t, inst)

	o.want(t, ladulasv1.ObserveTopic_OBSERVE_TOPIC_SETTINGS)

	first := o.next(t, 5*time.Second)
	before := first.GetSettings().GetPolicy().GetSignTimeout().AsDuration()

	// Unchanged, the tick sends nothing.
	o.quiet(t, 200*time.Millisecond)

	changed := before + time.Minute

	_, err := inst.client.Control().SetSignTimeout(context.Background(),
		connect.NewRequest(&ladulasv1.SetSignTimeoutRequest{
			SignTimeout: durationpb.New(changed),
		}))
	if err != nil {
		t.Fatalf("set the signing timeout: %v", err)
	}

	event := o.next(t, 2*time.Second)
	if got := event.GetSettings().GetPolicy().GetSignTimeout().AsDuration(); got != changed {
		t.Errorf("the settings event says %v, want %v", got, changed)
	}
}

// A topic that needs the store says sealed rather than ending the stream, and
// unlocking puts the real state on the same stream at once.
func TestObserveSealedTopicsComeBackOnUnlock(t *testing.T) {
	inst := startWith(t, slowTickNever)
	o := observe(t, inst)

	o.want(t, ladulasv1.ObserveTopic_OBSERVE_TOPIC_KEYS)

	if keys := o.next(t, 5*time.Second).GetKeys(); keys.GetSealed() || len(keys.GetStored()) != 1 {
		t.Fatalf("the unlocked keys are %v", keys)
	}

	inst.lock(t, true)

	if keys := o.next(t, time.Second).GetKeys(); !keys.GetSealed() {
		t.Fatalf("the sealed keys are %v", keys)
	}

	if err := inst.unlock(t, testPassphrase); err != nil {
		t.Fatalf("unlock: %v", err)
	}

	if keys := o.next(t, time.Second).GetKeys(); keys.GetSealed() || len(keys.GetStored()) != 1 {
		t.Fatalf("the keys after unlocking are %v", keys)
	}
}

func TestObserveHangingUpLeavesNoWaiter(t *testing.T) {
	inst := startWith(t, slowTickNever)
	o := observe(t, inst)

	o.want(t, ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK)
	o.next(t, 5*time.Second)

	if got := inst.Observers(); got != 1 {
		t.Fatalf("%d streams open with one client", got)
	}

	o.cancel()

	deadline := time.Now().Add(5 * time.Second)

	for inst.Observers() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d streams still open after the client hung up", inst.Observers())
		}

		time.Sleep(5 * time.Millisecond)
	}
}

// The client helper reconnects on its own and sends the set again.
func TestObserverDeliversAndFollowsTheSet(t *testing.T) {
	inst := startWith(t, slowTickNever)

	events := make(chan *ladulasv1.ObserveEvent, 16)

	observer := localapi.NewObserver(
		localapi.NewStreamingControlClient(inst.Config.ControlSocket),
		func(event *ladulasv1.ObserveEvent) {
			events <- event
		})

	observer.SetTopics([]ladulasv1.ObserveTopic{
		ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK,
	}, "")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ran := make(chan error, 1)

	go func() {
		ran <- observer.Run(ctx)
	}()

	receive := func() *ladulasv1.ObserveEvent {
		t.Helper()

		select {
		case event := <-events:
			return event
		case <-time.After(5 * time.Second):
			t.Fatal("no event")
		}

		return nil
	}

	if event := receive(); event.GetTopic() != ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK {
		t.Fatalf("the first event is %v", event)
	}

	observer.SetTopics([]ladulasv1.ObserveTopic{
		ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK,
		ladulasv1.ObserveTopic_OBSERVE_TOPIC_CHILDREN,
	}, "")

	if event := receive(); event.GetTopic() != ladulasv1.ObserveTopic_OBSERVE_TOPIC_CHILDREN {
		t.Fatalf("the topic that joined was answered with %v", event)
	}

	cancel()

	select {
	case err := <-ran:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("run ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not end")
	}
}
