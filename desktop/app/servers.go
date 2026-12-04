package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"vpnrouting/desktop/core"
	"vpnrouting/desktop/netenv"
)

// Пинг серверов и обновление подписок (аналог Pinger.java и обновления в VpnFragment.java).

// Servers — действия со списком серверов.
type Servers struct {
	store *Store
	sem   chan struct{}
	// OnKeyRotated — ключ выбранного сервера сменился на сервере; true — VPN включён и переходит
	// на новый ключ сам (backend.go), false — ключ просто запоминается
	OnKeyRotated func(url string) bool
	// MeasureActive — задержка сервера url через работающий VPN; ok=false — сервер не тот, что подключён
	// (тогда он меряется отдельным экземпляром ядра)
	MeasureActive func(url string) (ms int64, ok bool)

	mu         sync.Mutex
	pinging    map[string]bool
	refreshing map[string]bool
	// Неудачные обновления подписок: сколько подряд и когда последнее (повтор — refreshBackoff)
	fails   map[string]int
	lastTry map[string]time.Time
}

func NewServers(store *Store) *Servers {
	return &Servers{store: store, sem: make(chan struct{}, 6),
		pinging: map[string]bool{}, refreshing: map[string]bool{},
		fails: map[string]int{}, lastTry: map[string]time.Time{}}
}

// SubscriptionRetryTick — как часто проверяется, не пора ли обновить подписки (RefreshDueLoop).
const SubscriptionRetryTick = time.Minute

// refreshBackoff — пауза перед повтором после fails неудач подряд: 1, 2, 4… минуты, не больше 30.
// Раньше неудачное обновление (например, при запуске, пока сети ещё нет) повторялось только через
// полчаса, и всё это время у подписки висела ошибка (issue #14).
func refreshBackoff(fails int) time.Duration {
	if fails <= 0 {
		return 0
	}
	d := time.Minute
	for i := 1; i < fails && d < 30*time.Minute; i++ {
		d *= 2
	}
	if d > 30*time.Minute {
		d = 30 * time.Minute
	}
	return d
}

// refreshDue — подписку пора обновить: устарела и пауза после прошлой неудачи прошла.
func (s *Servers) refreshDue(sub *Subscription, now time.Time) bool {
	if !sub.IsStale() && sub.Error == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return now.Sub(s.lastTry[sub.ID]) >= refreshBackoff(s.fails[sub.ID])
}

// RefreshDue обновляет в фоне подписки, которые пора обновить (устаревшие и с ошибкой — с паузой
// после неудач). Возвращает их число.
func (s *Servers) RefreshDue() int {
	n := 0
	now := time.Now()
	for _, sub := range s.store.Subscriptions() {
		if s.refreshDue(&sub, now) {
			n++
			go func(id string) { _, _ = s.Refresh(id) }(sub.ID)
		}
	}
	return n
}

// RetryFailed — появилась связь (VPN подключился): подписки с ошибкой обновляются сразу, без паузы.
func (s *Servers) RetryFailed() {
	for _, sub := range s.store.Subscriptions() {
		if sub.Error != "" {
			go func(id string) { _, _ = s.Refresh(id) }(sub.ID)
		}
	}
}

// RefreshDueLoop — обновление подписок при запуске и затем по мере надобности, пока не закрыт stop.
func (s *Servers) RefreshDueLoop(stop <-chan struct{}) {
	s.RefreshDue()
	t := time.NewTicker(SubscriptionRetryTick)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			s.RefreshDue()
		}
	}
}

// IsPinging / IsRefreshing — для индикаторов в интерфейсе.
func (s *Servers) IsPinging(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pinging[id]
}

func (s *Servers) IsRefreshing(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshing[id]
}

// AnyPinging — идёт замер.
func (s *Servers) AnyPinging() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pinging) > 0
}

// Ping замеряет задержку серверов (реальный запрос через сервер, как «пинг» в клиентах Xray).
func (s *Servers) Ping(servers []*Server) {
	for _, srv := range servers {
		s.mu.Lock()
		if s.pinging[srv.ID] {
			s.mu.Unlock()
			continue
		}
		s.pinging[srv.ID] = true
		s.mu.Unlock()
		go func(srv *Server) {
			var ms int64
			if v, ok := s.measureActive(srv); ok {
				// Выбранный сервер при подключённом VPN меряется через работающий туннель — тем же
				// замером, что показан у кнопки (отдельный экземпляр ядра давал другое число, issue #10)
				ms = v
			} else {
				s.sem <- struct{}{}
				ms = measureServer(srv)
				<-s.sem
			}
			s.store.SetPing(srv.ID, ms)
			s.mu.Lock()
			delete(s.pinging, srv.ID)
			s.mu.Unlock()
		}(srv)
	}
}

func (s *Servers) measureActive(srv *Server) (int64, bool) {
	if s.MeasureActive == nil {
		return 0, false
	}
	return s.MeasureActive(srv.URL)
}

// measureServer — задержка в мс или -1.
func measureServer(srv *Server) int64 {
	if netenv.Current() == nil {
		_, _ = netenv.Refresh()
	}
	ip, err := netenv.LookupIP(context.Background(), srv.link.Server)
	if err != nil {
		logf("ping %s: %v", srv.link.Title(), err)
		return -1
	}
	cfg, err := core.BuildPingConfig(srv.link, ip)
	if err != nil {
		return -1
	}
	ms, err := measureOutboundDelay(cfg, core.DelayTestURL)
	if err != nil || ms <= 0 {
		logf("ping %s: %v", srv.link.Title(), err)
		return -1
	}
	return ms
}

// Refresh обновляет подписку. Возвращает число серверов или ошибку.
func (s *Servers) Refresh(id string) (int, error) {
	sub, ok := s.store.Subscription(id)
	if !ok {
		return 0, fmt.Errorf("подписка не найдена")
	}
	s.mu.Lock()
	if s.refreshing[id] {
		s.mu.Unlock()
		return 0, fmt.Errorf("подписка уже обновляется")
	}
	s.refreshing[id] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.refreshing, id)
		s.mu.Unlock()
	}()
	if netenv.Current() == nil {
		_, _ = netenv.Refresh()
	}
	hwid := ""
	if sub.Locked() {
		hwid = s.store.DeviceID()
	}
	r, err := core.FetchStoredSubscription(context.Background(), netenv.HTTPClient(), sub.URL, hwid)
	s.mu.Lock()
	s.lastTry[id] = time.Now()
	if err != nil {
		s.fails[id]++
	} else {
		delete(s.fails, id)
	}
	s.mu.Unlock()
	if err != nil {
		s.store.SetSubscriptionError(id, err.Error())
		logf("subscription %s: %v", sub.Title(), err)
		return 0, err
	}
	n := s.store.ApplySubscription(id, r)
	s.followKeyRotation()
	s.store.SelectFirstIfNone()
	return n, nil
}

// RefreshAll обновляет подписки в фоне; onlyStale — только устаревшие.
func (s *Servers) RefreshAll(onlyStale bool) int {
	n := 0
	for _, sub := range s.store.Subscriptions() {
		if !onlyStale || sub.IsStale() {
			n++
			go func(id string) { _, _ = s.Refresh(id) }(sub.ID)
		}
	}
	return n
}

// AddResult — итог добавления ссылок.
type AddResult struct {
	Added         int      `json:"added"`
	Subscriptions []string `json:"subscriptions"`
	Errors        []string `json:"errors"`
}

// AddInput — ссылки vless:// и hysteria2:// и адреса подписок — по одной на строке.
func (s *Servers) AddInput(input string) AddResult {
	var r AddResult
	var subs []string
	for _, line := range strings.Fields(input) {
		switch {
		case core.IsCryptLink(line):
			// Хранится зашифрованной; расшифровка здесь — только проверка, что ссылка цела и подходит
			// к этой сборке, иначе подписка висела бы в списке с вечной ошибкой
			if _, err := core.DecryptLink(line); err != nil {
				r.Errors = append(r.Errors, "Зашифрованная ссылка: "+err.Error())
				continue
			}
			sub := s.store.AddSubscription(line)
			subs = append(subs, sub.ID)
			r.Subscriptions = append(r.Subscriptions, sub.Title())
		case core.IsSubscriptionURL(line):
			sub := s.store.AddSubscription(line)
			subs = append(subs, sub.ID)
			r.Subscriptions = append(r.Subscriptions, sub.Title())
		case core.IsSupportedScheme(line):
			if _, err := s.store.AddServer(line); err != nil {
				r.Errors = append(r.Errors, err.Error())
			} else {
				r.Added++
			}
		case strings.Contains(line, "://"):
			r.Errors = append(r.Errors, "Протокол "+line[:strings.Index(line, "://")]+" пока не поддерживается.")
		default:
			short := line
			if len([]rune(short)) > 40 {
				short = string([]rune(short)[:40]) + "…"
			}
			r.Errors = append(r.Errors, "Не похоже на ссылку: "+short)
		}
	}
	s.store.SelectFirstIfNone()
	for _, id := range subs {
		go func(id string) { _, _ = s.Refresh(id) }(id)
	}
	return r
}
