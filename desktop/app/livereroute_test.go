package app

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/session"
	xcore "github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/outbound"
	"github.com/xtls/xray-core/features/routing"
	routingsession "github.com/xtls/xray-core/features/routing/session"
	xserial "github.com/xtls/xray-core/infra/conf/serial"

	"vpnrouting/desktop/core"
)

// acceptor — TCP-порт, который только считает входящие соединения.
func acceptor(t *testing.T) (port int, hits chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	hits = make(chan struct{}, 16)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			hits <- struct{}{}
			_ = c.Close()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, hits
}

func buildTestConfig(t *testing.T, proxyPort, bmstuPort int) string {
	t.Helper()
	link, err := core.ParseLink(fmt.Sprintf("vless://11111111-1111-4111-8111-111111111111@127.0.0.1:%d?type=tcp&security=none#t", proxyPort))
	if err != nil {
		t.Fatal(err)
	}
	var route *core.BmstuRoute
	if bmstuPort > 0 {
		route = &core.BmstuRoute{Port: bmstuPort, User: "u", Password: "p"}
	}
	cfg, err := core.BuildConfig(link, "127.0.0.1", "", nil, core.Builtins{}, route, core.AppRules{}, nil,
		core.TunOptions{Name: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// startWithoutTun — ядро из нашего конфига, но без входа TUN (ему нужны права администратора).
func startWithoutTun(t *testing.T, config string) *xcore.Instance {
	t.Helper()
	cfg, err := xserial.LoadJSONConfig(strings.NewReader(config))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Inbound = nil
	inst, err := xcore.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close() })
	return inst
}

// dialBmstu открывает соединение к bmstu.ru через ядро и говорит, на какой порт оно пришло.
func dialBmstu(t *testing.T, inst *xcore.Instance, proxyHits, bmstuHits chan struct{}) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := xcore.Dial(ctx, inst, xnet.TCPDestination(xnet.DomainAddress("www.bmstu.ru"), 443))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("hello"))
	select {
	case <-proxyHits:
		return "proxy"
	case <-bmstuHits:
		return "bmstu"
	case <-ctx.Done():
		return "none"
	}
}

// Включение и выключение VPN МГТУ меняет маршрут bmstu.ru в работающем ядре, без его перезапуска (issue #11).
func TestLiveRerouteBmstu(t *testing.T) {
	proxyPort, proxyHits := acceptor(t)
	bmstuPort, bmstuHits := acceptor(t)
	inst := startWithoutTun(t, buildTestConfig(t, proxyPort, 0))
	om := inst.GetFeature(outbound.ManagerType()).(outbound.Manager)

	if got := dialBmstu(t, inst, proxyHits, bmstuHits); got != "proxy" {
		t.Fatalf("без МГТУ bmstu.ru ушёл в %s, ждали основной сервер", got)
	}

	if err := liveReroute(inst, buildTestConfig(t, proxyPort, bmstuPort), "bmstu", true); err != nil {
		t.Fatal(err)
	}
	if om.GetHandler("bmstu") == nil {
		t.Fatal("выход bmstu не добавлен")
	}
	if got := dialBmstu(t, inst, proxyHits, bmstuHits); got != "bmstu" {
		t.Fatalf("с МГТУ bmstu.ru ушёл в %s, ждали туннель МГТУ", got)
	}

	// Повторное включение (новый порт прокси МГТУ) заменяет выход, а не падает на дубликате
	bmstuPort2, bmstuHits2 := acceptor(t)
	if err := liveReroute(inst, buildTestConfig(t, proxyPort, bmstuPort2), "bmstu", true); err != nil {
		t.Fatal(err)
	}
	if got := dialBmstu(t, inst, proxyHits, bmstuHits2); got != "bmstu" {
		t.Fatalf("после смены порта bmstu.ru ушёл в %s, ждали новый прокси МГТУ", got)
	}

	if err := liveReroute(inst, buildTestConfig(t, proxyPort, 0), "bmstu", false); err != nil {
		t.Fatal(err)
	}
	if om.GetHandler("bmstu") != nil {
		t.Fatal("выход bmstu не убран")
	}
	if got := dialBmstu(t, inst, proxyHits, bmstuHits2); got != "proxy" {
		t.Fatalf("после выключения МГТУ bmstu.ru ушёл в %s, ждали основной сервер", got)
	}
	// Остальной трафик ни при включённом, ни при выключенном МГТУ в его туннель не попадает. Через
	// соединение это не проверить: выход VLESS мультиплексирует (mux) и нового подключения не открывает,
	// поэтому спрашиваем маршрутизатор ядра
	if err := liveReroute(inst, buildTestConfig(t, proxyPort, bmstuPort), "bmstu", true); err != nil {
		t.Fatal(err)
	}
	if tag := routeTag(t, inst, "www.bmstu.ru"); tag != "bmstu" {
		t.Fatalf("маршрутизатор отправляет bmstu.ru в %q", tag)
	}
	if tag := routeTag(t, inst, "api.anthropic.com"); tag == "bmstu" {
		t.Fatal("api.anthropic.com уходит в туннель МГТУ")
	}
}

// Смена сервера (ключа) при подключённом VPN заменяет только выход proxy: новый выход сразу работает и
// остаётся выходом по умолчанию, а DNS сети и маршрут МГТУ не трогаются (issue #14).
func TestLiveReplaceProxy(t *testing.T) {
	portA, hitsA := acceptor(t)
	portB, hitsB := acceptor(t)
	bmstuPort, bmstuHits := acceptor(t)
	inst := startWithoutTun(t, buildTestConfig(t, portA, bmstuPort))
	om := inst.GetFeature(outbound.ManagerType()).(outbound.Manager)

	if err := liveReplaceOutbound(inst, buildTestConfig(t, portB, bmstuPort), "proxy"); err != nil {
		t.Fatal(err)
	}
	if h := om.GetDefaultHandler(); h == nil || h.Tag() != "proxy" {
		t.Fatalf("выход по умолчанию после замены: %v", h)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := xcore.Dial(ctx, inst, xnet.TCPDestination(xnet.DomainAddress("api.anthropic.com"), 443))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("hello"))
	select {
	case <-hitsB:
	case <-hitsA:
		t.Fatal("соединение ушло на прежний сервер")
	case <-ctx.Done():
		t.Fatal("соединение никуда не ушло")
	}
	// Маршрут МГТУ остался на месте
	if got := dialBmstu(t, inst, hitsB, bmstuHits); got != "bmstu" {
		t.Fatalf("после смены сервера bmstu.ru ушёл в %s", got)
	}
	if err := liveReplaceOutbound(inst, buildTestConfig(t, portB, 0), "нет-такого"); err == nil {
		t.Fatal("замена несуществующего выхода должна давать ошибку")
	}
}

// Выход к DNS сети заменяется на ходу: в ядре оказывается выход с новым адресом сети.
func TestLiveReplaceNetDNS(t *testing.T) {
	proxyPort, _ := acceptor(t)
	link, err := core.ParseLink(fmt.Sprintf("vless://11111111-1111-4111-8111-111111111111@127.0.0.1:%d?type=tcp&security=none#t", proxyPort))
	if err != nil {
		t.Fatal(err)
	}
	build := func(dns string) string {
		cfg, err := core.BuildConfig(link, "127.0.0.1", dns, nil, core.AllBuiltins(), nil, core.AppRules{}, nil,
			core.TunOptions{Name: "test"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	inst := startWithoutTun(t, build("192.168.1.1"))
	om := inst.GetFeature(outbound.ManagerType()).(outbound.Manager)
	before := om.GetHandler(core.NetDNSTag)
	if before == nil {
		t.Fatal("нет выхода к DNS сети")
	}
	if err := liveReplaceOutbound(inst, build("10.0.0.1"), core.NetDNSTag); err != nil {
		t.Fatal(err)
	}
	after := om.GetHandler(core.NetDNSTag)
	if after == nil || after == before {
		t.Fatal("выход к DNS сети не заменён")
	}
	if h := om.GetDefaultHandler(); h == nil || h.Tag() != "proxy" {
		t.Fatalf("выход по умолчанию сменился: %v", h)
	}
}

// routeTag — выход, который маршрутизатор ядра выбирает для TCP-соединения к host:443
// ("" — ни одно правило не подошло, то есть первый выход, основной сервер).
func routeTag(t *testing.T, inst *xcore.Instance, host string) string {
	t.Helper()
	router := inst.GetFeature(routing.RouterType()).(routing.Router)
	ctx := session.ContextWithOutbounds(context.Background(),
		[]*session.Outbound{{Target: xnet.TCPDestination(xnet.DomainAddress(host), 443)}})
	route, err := router.PickRoute(routingsession.AsRoutingContext(ctx))
	if err != nil {
		return ""
	}
	return route.GetOutboundTag()
}

// После сна выход на сервер пересоздаётся в работающем ядре (мёртвое мультиплексированное соединение
// уходит вместе со старым выходом), выход по умолчанию остаётся proxy (issue #17).
func TestRefreshOutboundsAfterSleep(t *testing.T) {
	proxyPort, _ := acceptor(t)
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link, err := core.ParseLink(fmt.Sprintf("vless://11111111-1111-4111-8111-111111111111@127.0.0.1:%d?type=tcp&security=none#t", proxyPort))
	if err != nil {
		t.Fatal(err)
	}
	inst := startWithoutTun(t, buildTestConfig(t, proxyPort, 0))
	v := &VPN{store: store, dataDir: t.TempDir(), inst: inst, mainOn: true, diagLink: link, diagIP: "127.0.0.1"}
	om := inst.GetFeature(outbound.ManagerType()).(outbound.Manager)
	before := om.GetHandler("proxy")
	if err := v.refreshOutboundsLive(); err != nil {
		t.Fatal(err)
	}
	after := om.GetHandler("proxy")
	if after == nil || after == before {
		t.Fatal("выход proxy не пересоздан")
	}
	if h := om.GetDefaultHandler(); h == nil || h.Tag() != "proxy" {
		t.Fatalf("выход по умолчанию после сна: %v", h)
	}
}
