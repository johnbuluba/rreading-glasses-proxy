package proxy

import (
	"testing"
	"time"
)

func TestCooldown(t *testing.T) {
	now := time.Unix(1000, 0)
	var changes []bool
	c := newCooldown(3, time.Minute, func(open bool) { changes = append(changes, open) })
	c.now = func() time.Time { return now }

	for range 2 {
		c.failure()
	}
	if !c.allow() {
		t.Fatal("opened before threshold")
	}
	c.failure()
	if c.allow() || !c.open() {
		t.Fatal("not open after 3 failures")
	}

	now = now.Add(61 * time.Second)
	if !c.allow() {
		t.Fatal("no probe after cooldown")
	}
	if c.allow() {
		t.Fatal("second concurrent probe allowed")
	}
	c.failure() // probe failed: open again
	if c.allow() {
		t.Fatal("not re-opened after failed probe")
	}

	now = now.Add(61 * time.Second)
	if !c.allow() {
		t.Fatal("no probe")
	}
	c.abort() // client went away: slot released
	if !c.allow() {
		t.Fatal("probe slot not released by abort")
	}
	c.success()
	if !c.allow() || c.open() {
		t.Fatal("not closed after success")
	}
	if len(changes) != 2 || !changes[0] || changes[1] {
		t.Fatalf("changes = %v", changes)
	}
}

func TestCooldownDisabled(t *testing.T) {
	c := newCooldown(0, time.Minute, nil)
	for range 10 {
		c.failure()
	}
	if !c.allow() {
		t.Fatal("disabled cooldown skipped")
	}
}
