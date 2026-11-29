package admit

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Exploded-views/bitc/internal/config"
)

// A ticket is stamped with the request's clock, not the wall clock: its WaitStarted and the stamp
// in its name are the injected time.
func TestTicketIsStampedWithTheRequestClock(t *testing.T) {
	fake := time.Unix(1_000_000_000, 0)
	lint := &config.Pool{Name: "lint", Slots: 1}
	l, e := setup(t, map[string]*config.Pool{"lint": lint}, nil)
	r := req(l, e, lint)
	r.Now = func() time.Time { return fake }
	h, err := Acquire(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	var found bool
	for _, tf := range ReadTickets(l, "lint") {
		if tf.Name != h.Ticket {
			continue
		}
		found = true
		if tf.T.WaitStarted != fake.UnixNano() {
			t.Fatalf("WaitStarted = %d, want %d", tf.T.WaitStarted, fake.UnixNano())
		}
		want := fmt.Sprintf("%d-%019d-", tf.T.Class, fake.UnixNano())
		if len(tf.Name) < len(want) || tf.Name[:len(want)] != want {
			t.Fatalf("ticket name %q does not start with %q", tf.Name, want)
		}
	}
	if !found {
		t.Fatalf("ticket %q not found", h.Ticket)
	}
}
