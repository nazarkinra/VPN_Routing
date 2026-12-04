package bmstuvpn

import (
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	xcore "github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/dns"
	xserial "github.com/xtls/xray-core/infra/conf/serial"
	_ "github.com/xtls/xray-core/main/distro/all"
	"golang.zx2c4.com/wireguard/tun/netstack"

	"vpnrouting/desktop/core"
)

// serveFakeDNS — DNS по TCP, который на любой запрос A отвечает адресом ip.
func serveFakeDNS(ln net.Listener, ip net.IP) {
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

// Внутренние имена МГТУ (sup.bmstu.ru) ядро разрешает через DNS МГТУ в туннеле: DNS-модуль Xray → адрес
// core.BmstuDNSAddress → прокси туннеля → DNS, выданный сервером OpenVPN (issue #16).
func TestXrayResolvesBmstuViaTunnelDNS(t *testing.T) {
	if DNSAlias != core.BmstuDNSAddress {
		t.Fatalf("DNSAlias %s и core.BmstuDNSAddress %s различаются", DNSAlias, core.BmstuDNSAddress)
	}
	p, err := NewProxy()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	devA, netA, err := netstack.CreateNetTUN([]netip.Addr{netip.MustParseAddr("10.8.0.6")}, nil, 1400)
	if err != nil {
		t.Fatal(err)
	}
	defer devA.Close()
	devB, netB, err := netstack.CreateNetTUN([]netip.Addr{netip.MustParseAddr("10.1.1.1")}, nil, 1400)
	if err != nil {
		t.Fatal(err)
	}
	defer devB.Close()
	pipeStacks(t, devA, devB)
	ln, err := netB.ListenTCP(&net.TCPAddr{IP: net.ParseIP("10.1.1.1"), Port: 53})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go serveFakeDNS(ln, net.ParseIP("10.20.30.40"))
	p.s.attach(netA, []string{"10.1.1.1"})

	cfgJSON, err := core.BuildConfig(nil, "", "", nil, core.Builtins{},
		&core.BmstuRoute{Port: p.Port(), User: p.User(), Password: p.Password()}, core.AppRules{}, nil,
		core.TunOptions{Name: "test"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := xserial.LoadJSONConfig(strings.NewReader(cfgJSON))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Inbound = nil // TUN нужны права администратора
	inst, err := xcore.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	defer inst.Close()

	client := inst.GetFeature(dns.ClientType()).(dns.Client)
	start := time.Now()
	ips, _, err := client.LookupIP("sup.bmstu.ru", dns.IPOption{IPv4Enable: true})
	if err != nil {
		t.Fatalf("sup.bmstu.ru не разрешился через DNS МГТУ: %v", err)
	}
	if len(ips) != 1 || !ips[0].Equal(net.ParseIP("10.20.30.40")) {
		t.Fatalf("sup.bmstu.ru -> %v, ждали 10.20.30.40", ips)
	}
	t.Logf("sup.bmstu.ru -> %v за %v", ips, time.Since(start))
}

// Без VPN МГТУ запрос к его DNS отклоняется сразу (blackhole), а не ждёт тайм-аута: иначе каждое имя
// bmstu.ru разрешалось бы на 5 с дольше.
func TestBmstuDNSRejectedFastWhenOff(t *testing.T) {
	cfgJSON := `{"dns":{"tag":"dns-internal","servers":[{"address":"tcp://` + core.BmstuDNSAddress + `:53","timeoutMs":5000}]},
"outbounds":[{"tag":"direct","protocol":"freedom"},{"tag":"block","protocol":"blackhole"}],
"routing":{"rules":[{"type":"field","inboundTag":["dns-internal"],"ip":["` + core.BmstuDNSAddress + `"],"outboundTag":"block"}]}}`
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
	defer inst.Close()
	client := inst.GetFeature(dns.ClientType()).(dns.Client)
	start := time.Now()
	if _, _, err := client.LookupIP("sup.bmstu.ru", dns.IPOption{IPv4Enable: true}); err == nil {
		t.Fatal("без МГТУ ответа быть не должно")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("отказ занял %v", d)
	}
}
