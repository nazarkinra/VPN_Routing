package app

import (
	"testing"
	"time"
)

// Автопроверка обновлений: не реже раза в 3 часа; без удачной проверки (нет сети при запуске) — сразу
// при следующем проходе цикла, то есть через 5 минут (issue #13).
func TestAutoCheckDue(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		last time.Time
		want bool
	}{
		{time.UnixMilli(0), true},          // ещё ни разу не проверялось
		{now.Add(-4 * time.Hour), true},    // давно
		{now.Add(-3 * time.Hour), true},    // ровно интервал
		{now.Add(-2 * time.Hour), false},   // недавно
		{now.Add(-1 * time.Minute), false}, // только что
		{now.Add(10 * time.Minute), true},  // часы переведены назад
	}
	for _, c := range cases {
		if got := autoCheckDue(c.last, now); got != c.want {
			t.Errorf("last=%v: %v, ждали %v", c.last, got, c.want)
		}
	}
	if autoCheckRetry > 10*time.Minute {
		t.Errorf("повтор после неудачи через %v — слишком редко", autoCheckRetry)
	}
}
