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
