package monitor

import (
	"testing"
	"time"
)

func TestTrackerSingleMissDoesNotFlip(t *testing.T) {
	tr := NewTracker(TrackerConfig{OfflineThreshold: 2, Grace: 3 * time.Minute})
	now := time.Now()
	tr.Sync(1, true, now)
	if !tr.Confirm(1, now) {
		// Confirm on an already-online device returns false (no transition).
	}
	time.Sleep(time.Millisecond)
	if flipped, _ := tr.Miss(1, now.Add(45*time.Second)); flipped {
		t.Fatal("single miss must not flip an online device offline")
	}
	if online, _ := tr.Online(1); !online {
		t.Fatal("device should still be online after one miss")
	}
}

func TestTrackerTwoMissesFlip(t *testing.T) {
	tr := NewTracker(TrackerConfig{OfflineThreshold: 2, Grace: time.Hour})
	now := time.Now()
	tr.Sync(1, true, now)
	tr.Confirm(1, now)
	if flipped, _ := tr.Miss(1, now.Add(time.Minute)); flipped {
		t.Fatal("first miss should not flip")
	}
	flipped, reason := tr.Miss(1, now.Add(2*time.Minute))
	if !flipped {
		t.Fatal("second consecutive miss should flip offline")
	}
	if reason == "" {
		t.Error("expected a human-readable reason")
	}
	if online, _ := tr.Online(1); online {
		t.Fatal("device should be offline now")
	}
	// Further misses are no-ops.
	if flipped, _ := tr.Miss(1, now.Add(3*time.Minute)); flipped {
		t.Fatal("already offline should not flip again")
	}
}

func TestTrackerConfirmResetsMissesAndFlipsBack(t *testing.T) {
	tr := NewTracker(TrackerConfig{OfflineThreshold: 2, Grace: time.Hour})
	now := time.Now()
	tr.Sync(1, true, now)
	tr.Confirm(1, now)
	_, _ = tr.Miss(1, now.Add(time.Minute))
	// Confirmation in the second round resets the miss counter.
	if tr.Confirm(1, now.Add(90*time.Second)) {
		t.Fatal("already online confirm should not report a transition")
	}
	if tr.Misses(1) != 0 {
		t.Fatalf("misses = %d, want 0 after confirm", tr.Misses(1))
	}
	if flipped, _ := tr.Miss(1, now.Add(2*time.Minute)); flipped {
		t.Fatal("miss count was reset by confirm; first miss must not flip")
	}
	if flipped, _ := tr.Miss(1, now.Add(3*time.Minute)); !flipped {
		t.Fatal("second miss after reset should flip")
	}
	// Confirm flips offline -> online.
	if !tr.Confirm(1, now.Add(4*time.Minute)) {
		t.Fatal("Confirm on offline device should report offline -> online")
	}
	if online, _ := tr.Online(1); !online {
		t.Fatal("device should be online again")
	}
}

func TestTrackerGraceExpiryFlips(t *testing.T) {
	// Even a single miss flips when the last confirmation is older than Grace.
	tr := NewTracker(TrackerConfig{OfflineThreshold: 5, Grace: 2 * time.Minute})
	now := time.Now()
	tr.Sync(1, true, now)
	tr.Confirm(1, now)
	flipped, reason := tr.Miss(1, now.Add(3*time.Minute))
	if !flipped {
		t.Fatal("grace expiry should flip the device offline")
	}
	if reason == "" {
		t.Error("expected reason")
	}
}

func TestTrackerMaybeDoesNotConfirm(t *testing.T) {
	tr := NewTracker(TrackerConfig{OfflineThreshold: 2, Grace: 3 * time.Minute})
	now := time.Now()
	tr.Sync(1, true, now)
	tr.Confirm(1, now)
	tr.Maybe(1, now.Add(time.Minute))
	if tr.Misses(1) != 0 {
		t.Error("Maybe must not touch misses")
	}
	if flipped, _ := tr.Miss(1, now.Add(2*time.Minute)); flipped {
		t.Error("Maybe must not reset misses (first miss after Maybe still only 1)")
	}
	if flipped, _ := tr.Miss(1, now.Add(3*time.Minute)); !flipped {
		t.Error("second miss should flip")
	}
}

func TestTrackerSyncReconcilesPersistedState(t *testing.T) {
	tr := NewTracker(TrackerConfig{OfflineThreshold: 2, Grace: time.Hour})
	now := time.Now()
	// Persisted online after restart (tracker empty).
	tr.Sync(7, true, now)
	tr.Confirm(7, now)
	if flipped, _ := tr.Miss(7, now.Add(time.Minute)); flipped {
		t.Fatal("first miss after sync must not flip")
	}
	// Persisted state says offline (changed elsewhere): tracker resets.
	tr.Sync(7, false, now)
	if online, _ := tr.Online(7); online {
		t.Fatal("Sync should adopt persisted offline state")
	}
	if tr.Misses(7) != 0 {
		t.Fatal("Sync state change should reset misses")
	}
}

func TestTrackerPrune(t *testing.T) {
	tr := NewTracker(TrackerConfig{})
	tr.Sync(1, true, time.Now())
	tr.Sync(2, true, time.Now())
	tr.Prune(map[int64]bool{1: true})
	if _, known := tr.Online(2); known {
		t.Error("device 2 should be pruned")
	}
	if _, known := tr.Online(1); !known {
		t.Error("device 1 should be kept")
	}
	tr.Remove(1)
	if _, known := tr.Online(1); known {
		t.Error("device 1 should be removed")
	}
}

func TestAlertPolicyBaseline(t *testing.T) {
	p := NewAlertPolicy()
	// Normal operation: an unknown MAC alerts once.
	if !p.ShouldAlert("aa:bb:cc:dd:ee:01", false) {
		t.Fatal("unknown MAC should alert outside baseline")
	}
	if p.ShouldAlert("aa:bb:cc:dd:ee:01", false) {
		t.Fatal("same MAC should not alert twice")
	}
	// Known MAC never alerts.
	if p.ShouldAlert("aa:bb:cc:dd:ee:02", true) {
		t.Fatal("known MAC must not alert")
	}
	// During baseline, nothing alerts (startup scan / restart).
	p.BeginBaseline()
	if !p.InBaseline() {
		t.Fatal("expected baseline active")
	}
	if p.ShouldAlert("aa:bb:cc:dd:ee:03", false) {
		t.Fatal("baseline discovery must not alert")
	}
	p.EndBaseline()
	// After baseline, new MACs alert again.
	if !p.ShouldAlert("aa:bb:cc:dd:ee:04", false) {
		t.Fatal("new MAC after baseline should alert")
	}
	// A MAC first seen during baseline should still be able to alert later
	// only if it is treated as unknown again — but our policy doesn't remember
	// baseline MACs, so the persistence layer (DB) is the guard: once inserted
	// during baseline, it is "known" via the DB check. Verify the DB-check
	// path: known=true never alerts even after baseline.
	if p.ShouldAlert("aa:bb:cc:dd:ee:03", true) {
		t.Fatal("device created during baseline is known in DB; must not alert")
	}
}

func TestAlertPolicyForget(t *testing.T) {
	p := NewAlertPolicy()
	p.ShouldAlert("aa:bb:cc:dd:ee:01", false)
	p.Forget("aa:bb:cc:dd:ee:01")
	if !p.ShouldAlert("aa:bb:cc:dd:ee:01", false) {
		t.Fatal("after Forget the MAC should alert again")
	}
}
