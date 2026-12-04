package app

import (
	"testing"
	"time"
)

func TestRefreshBackoff(t *testing.T) {
	want := map[int]time.Duration{0: 0, 1: time.Minute, 2: 2 * time.Minute, 3: 4 * time.Minute,
		5: 16 * time.Minute, 6: 30 * time.Minute, 50: 30 * time.Minute}
	for fails, d := range want {
		if got := refreshBackoff(fails); got != d {
			t.Errorf("refreshBackoff(%d) = %v, ждали %v", fails, got, d)
		}
	}
}

// Подписка с ошибкой (не обновилась при запуске без сети) повторяется через минуту, а не через полчаса
// (issue #14); свежая без ошибки не трогается.
func TestRefreshDueRetriesFailed(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := NewServers(store)
	now := time.Now()
	fresh := &Subscription{ID: "fresh", UpdatedAt: now.UnixMilli()}
	failed := &Subscription{ID: "failed", UpdatedAt: now.UnixMilli(), Error: "dial tcp: unreachable network"}
	stale := &Subscription{ID: "stale"}

	if s.refreshDue(fresh, now) {
		t.Error("свежая подписка без ошибки не должна обновляться")
	}
	if !s.refreshDue(stale, now) {
		t.Error("устаревшая подписка должна обновляться")
	}
	if !s.refreshDue(failed, now) {
		t.Error("подписка с ошибкой должна обновляться")
	}
	// Только что не удалось: ждём минуту, после второй неудачи — две
	s.fails["failed"], s.lastTry["failed"] = 1, now
	if s.refreshDue(failed, now.Add(30*time.Second)) {
		t.Error("повтор раньше чем через минуту")
	}
	if !s.refreshDue(failed, now.Add(61*time.Second)) {
		t.Error("через минуту повтор нужен")
	}
	s.fails["failed"] = 2
	if s.refreshDue(failed, now.Add(90*time.Second)) || !s.refreshDue(failed, now.Add(121*time.Second)) {
		t.Error("после двух неудач — пауза две минуты")
	}
}
