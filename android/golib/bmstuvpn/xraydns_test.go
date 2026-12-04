package bmstuvpn

import (
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	xcore "github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/dns"
	xserial "github.com/xtls/xray-core/infra/conf/serial"
	_ "github.com/xtls/xray-core/main/distro/all"
)

// serveFakeDNS — DNS по TCP, который на любой запрос A отвечает адресом ip; queries считает запросы.
func serveFakeDNS(ln net.Listener, ip net.IP, queries *atomic.Int32) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			for {
				var l [2]byte
				if _, err := io.ReadFull(c, l[:]); err != nil {
					return
				}
				q := make([]byte, binary.BigEndian.Uint16(l[:]))
				if _, err := io.ReadFull(c, q); err != nil || len(q) < 12 {
					return
				}
				queries.Add(1)
				// Заголовок: тот же ID, ответ, 1 вопрос, 1 ответ; вопрос — как в запросе
				resp := append([]byte{}, q[0:2]...)
				resp = append(resp, 0x81, 0x80, 0, 1, 0, 1, 0, 0, 0, 0)
				end := 12
				for end < len(q) && q[end] != 0 {
					end += int(q[end]) + 1
				}
				end += 5 // нулевая метка, тип и класс
				if end > len(q) {
					return
				}
				resp = append(resp, q[12:end]...)
				qtype := binary.BigEndian.Uint16(q[end-4 : end-2])
				if qtype != 1 { // не A — пустой ответ
					resp[7] = 0
				} else {
					resp = append(resp, 0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4)
					resp = append(resp, ip.To4()...)
				}
				out := make([]byte, 2, 2+len(resp))
				binary.BigEndian.PutUint16(out, uint16(len(resp)))
				if _, err := c.Write(append(out, resp...)); err != nil {
					return
				}
			}
		}()
	}
}

// bmstuDNSConfig — DNS МГТУ и его правило в том виде, в каком их собирает XrayConfig.java (сервер
// tcp://DNSAlias:53 для domain:bmstu.ru с тайм-аутом 5 с и skipFallback; запросы DNS-модуля к нему — в
// выход out). next — следующие DNS-серверы (через запятую в начале), их запросы идут напрямую.
func bmstuDNSConfig(out, bmstuOutbound, next string) string {
	return `{"dns":{"tag":"dns-internal","queryStrategy":"UseIPv4","servers":[
  {"address":"tcp://` + DNSAlias + `:53","timeoutMs":5000,"domains":["domain:bmstu.ru"],"skipFallback":true}` + next + `]},
"outbounds":[{"tag":"direct","protocol":"freedom"},{"tag":"block","protocol":"blackhole"}` + bmstuOutbound + `],
"routing":{"domainStrategy":"AsIs","rules":[
  {"type":"field","inboundTag":["dns-internal"],"ip":["` + DNSAlias + `"],"outboundTag":"` + out + `"}]}}`
}

func startXray(t *testing.T, cfgJSON string) dns.Client {
	t.Helper()
	cfg, err := xserial.LoadJSONConfig(strings.NewReader(cfgJSON))
	if err != nil {
		t.Fatal(err)
	}
	inst, err := xcore.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close() })
	return inst.GetFeature(dns.ClientType()).(dns.Client)
}

// Внутренние имена МГТУ (sup.bmstu.ru) ядро разрешает через DNS МГТУ в туннеле: DNS-модуль Xray → адрес
// DNSAlias → SOCKS-прокси туннеля → DNS, выданный сервером OpenVPN (issue #16).
func TestXrayResolvesBmstuViaTunnelDNS(t *testing.T) {
	p, err := NewProxy()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	netA, netB := fakeTunnel(t)
	ln, err := netB.ListenTCP(&net.TCPAddr{IP: net.ParseIP("10.1.1.1"), Port: 53})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var bmstuQueries atomic.Int32
	go serveFakeDNS(ln, net.ParseIP("10.20.30.40"), &bmstuQueries)
	p.s.attach(netA, []string{"10.1.1.1"})
	netDNS, netQueries := localFakeDNS(t, "203.0.113.7")

	socks := `,{"tag":"bmstu","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":` +
		strconv.Itoa(p.Port()) + `,"users":[{"user":"` + p.User() + `","pass":"` + p.Password() + `"}]}]}}`
	client := startXray(t, bmstuDNSConfig("bmstu", socks, netDNS))
	start := time.Now()
	ips, _, err := client.LookupIP("sup.bmstu.ru", dns.IPOption{IPv4Enable: true})
	if err != nil {
		t.Fatalf("sup.bmstu.ru не разрешился через DNS МГТУ: %v", err)
	}
	if len(ips) != 1 || !ips[0].Equal(net.ParseIP("10.20.30.40")) {
		t.Fatalf("sup.bmstu.ru -> %v, ждали 10.20.30.40", ips)
	}
	t.Logf("sup.bmstu.ru -> %v за %v", ips, time.Since(start))
	if netQueries.Load() != 0 {
		t.Fatal("имя bmstu.ru не должно уходить в другие DNS, когда DNS МГТУ ответил")
	}

	// Остальные имена DNS МГТУ не спрашиваются (skipFallback)
	before := bmstuQueries.Load()
	ips, _, err = client.LookupIP("example.com", dns.IPOption{IPv4Enable: true})
	if err != nil || len(ips) != 1 || !ips[0].Equal(net.ParseIP("203.0.113.7")) {
		t.Fatalf("example.com -> %v %v, ждали 203.0.113.7", ips, err)
	}
	if bmstuQueries.Load() != before {
		t.Fatal("example.com не должен уходить в DNS МГТУ")
	}
}

// localFakeDNS — DNS по TCP на 127.0.0.1 (как DNS сети); возвращает запись сервера для bmstuDNSConfig.
func localFakeDNS(t *testing.T, answer string) (string, *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	queries := &atomic.Int32{}
	go serveFakeDNS(ln, net.ParseIP(answer), queries)
	return `,{"address":"tcp://` + ln.Addr().String() + `","timeoutMs":2500}`, queries
}

// Без VPN МГТУ запрос к его DNS отклоняется сразу (blackhole), а не ждёт тайм-аута: иначе каждое имя
// bmstu.ru разрешалось бы на 5 с дольше.
func TestBmstuDNSRejectedFastWhenOff(t *testing.T) {
	client := startXray(t, bmstuDNSConfig("block", "", ""))
	start := time.Now()
	if _, _, err := client.LookupIP("sup.bmstu.ru", dns.IPOption{IPv4Enable: true}); err == nil {
		t.Fatal("без МГТУ ответа быть не должно")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("отказ занял %v", d)
	}
}

// Несмотря на skipFallback, имена bmstu.ru без МГТУ разрешают следующие DNS (публичные сайты университета).
func TestBmstuNamesFallBackWhenBmstuDNSOff(t *testing.T) {
	netDNS, netQueries := localFakeDNS(t, "195.19.40.1")
	client := startXray(t, bmstuDNSConfig("block", "", netDNS))
	start := time.Now()
	ips, _, err := client.LookupIP("bmstu.ru", dns.IPOption{IPv4Enable: true})
	if err != nil || len(ips) != 1 || !ips[0].Equal(net.ParseIP("195.19.40.1")) {
		t.Fatalf("bmstu.ru -> %v %v, ждали ответ DNS сети", ips, err)
	}
	if netQueries.Load() == 0 {
		t.Fatal("DNS сети не спрашивался")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("переход к DNS сети занял %v", d)
	}
}
