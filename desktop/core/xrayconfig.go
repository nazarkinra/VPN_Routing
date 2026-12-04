package core

import (
	"encoding/json"
	"net"
	"strings"
)

// Конфиг Xray для ПК. Как и на Android, одно ядро Xray принимает трафик из TUN, определяет домен
// по TLS/HTTP (sniffing) и раскладывает его по правилам sing-box с Raspberry Pi. Отличие от Android:
// TUN создаёт само ядро (Wintun на Windows, /dev/net/tun на Linux) и само прописывает системные
// маршруты, а собственные соединения ядра привязываются к физическому интерфейсу
// (autoOutboundsInterface) — аналог исключения приложения из своего VPN.

const (
	// TunAddress — адрес интерфейса TUN, TunDNS — DNS внутри туннеля (запросы к нему перехватываются).
	TunAddress  = "172.19.0.1"
	TunDNS      = "172.19.0.2"
	TunAddress6 = "fdfe:dcba:9876::1"
	// MTU 1400 — с запасом для корпоративных сетей и туннелей поверх них (как в Android 1.4)
	MTU = 1400
	// BmstuDomain — домены, которые идут через VPN МГТУ.
	BmstuDomain = "bmstu.ru"
	// DelayTestURL — адрес проверки задержки (как в клиентах Xray).
	DelayTestURL = "https://www.gstatic.com/generate_204"
	// NetDNSAddress — адрес, под которым в конфиге (при основном VPN) значится DNS текущей сети: настоящий
	// адрес подставляет выход NetDNSTag (redirect). При смене сети меняется только этот выход, а ядро вместе
	// с TUN не перезапускается — иначе на время перезапуска трафик уходил мимо VPN (issue #14).
	// 192.0.2.0/24 — адреса для документации (RFC 5737), в сетях их не бывает.
	NetDNSAddress = "192.0.2.53"
	NetDNSTag     = "net-dns"
)

// BmstuDNSAddress — адрес, под которым в конфиге значится DNS МГТУ: запросы к нему по TCP идут в прокси
// туннеля МГТУ, а тот подставляет настоящий DNS, выданный сервером OpenVPN (bmstuvpn.DNSAlias). Внутренние
// имена (sup.bmstu.ru, skv.bmstu.ru) есть только в нём (issue #16). Сервер в конфиге есть всегда, чтобы
// VPN МГТУ включался на ходу; без МГТУ запросы к нему сразу отклоняются, и Xray спрашивает следующий DNS.
const BmstuDNSAddress = "192.0.2.54"

// bmstuDNSServer — DNS МГТУ для домена bmstu.ru (без skipFallback: если он недоступен, спрашиваются другие).
func bmstuDNSServer() obj {
	s := dnsServer("tcp://" + BmstuDNSAddress + ":53")
	// Дольше обычного: запрос идёт через туннель, а прокси перебирает DNS МГТУ по 2 с на каждый
	s["domains"], s["timeoutMs"] = arr{"domain:" + BmstuDomain}, 5000
	return s
}

// NetDNSOutbound — выход к DNS текущей сети localDNS (UDP/TCP 53) напрямую.
func NetDNSOutbound(localDNS string) obj {
	return obj{"tag": NetDNSTag, "protocol": "freedom",
		"settings": obj{"redirect": net.JoinHostPort(localDNS, "53")}}
}

// Builtins — встроенные домены напрямую без отключённых пользователем на вкладке «Напрямую».
type Builtins struct {
	Direct []string
	Tunnel []string
}

// AllBuiltins — все встроенные правила.
func AllBuiltins() Builtins { return Builtins{Direct: DirectDomains, Tunnel: DirectTunnelDomains} }

// Режимы маршрутизации по приложениям.
const (
	// AppsAll — все приложения идут по правилам (по умолчанию).
	AppsAll = ""
	// AppsInclude — по правилам идут только выбранные приложения, остальные — напрямую.
	AppsInclude = "include"
	// AppsExclude — выбранные приложения идут напрямую, остальные — по правилам.
	AppsExclude = "exclude"
)

// AppRules — маршрутизация по приложениям: режим и имена процессов (telegram.exe, firefox).
type AppRules struct {
	Mode  string
	Names []string
}

// TunnelRoute — дополнительный туннель (как в Android 2.1): свой сервер, параллельный основному. В него
// идут программы (по имени процесса) и домены или подсети. Работает только вместе с основным VPN.
type TunnelRoute struct {
	// Tag — тег выхода в конфиге: tunnel-1, tunnel-2, …
	Tag      string
	Link     *ProxyLink
	ServerIP string
	// Processes — имена программ (telegram.exe, firefox), которые целиком идут через туннель.
	Processes []string
	// Domains — домены (с поддоменами) и IP-подсети туннеля.
	Domains []string
}

// BmstuRoute — локальный SOCKS-прокси туннеля МГТУ.
type BmstuRoute struct {
	Port     int
	User     string
	Password string
}

// TunOptions — параметры интерфейса TUN, зависящие от системы.
type TunOptions struct {
	// Name — имя интерфейса (адаптера Wintun на Windows).
	Name string
	// IPv6 — заворачивать ли IPv6 в туннель (если в системе IPv6 выключен, адаптер без него не стартует).
	IPv6 bool
	// SetDNS — назначить адаптеру DNS TunDNS (Windows).
	SetDNS bool
	// DNSToGateway — перевести системный резолвер на TUN через resolvectl (Linux с systemd-resolved).
	DNSToGateway bool
	// BlockDNSLeak — фильтры WFP: DNS остальных программ только через TUN (Windows).
	BlockDNSLeak bool
	// LogFile — журнал ошибок ядра ("" — в stderr).
	LogFile string
	Debug   bool
}

type obj = map[string]any
type arr = []any

// BuildConfig собирает конфиг Xray.
//
//	link       — разобранная ссылка на сервер
//	serverIP   — IP сервера (имя разрешено заранее, как в update-vpn)
//	localDNS   — DNS текущей сети (роутер или провайдер) для российских доменов, может быть ""
//	exceptions — исключения пользователя (домены и подсети)
//	bmstu      — прокси туннеля МГТУ или nil, если VPN МГТУ выключен
//
//	apps       — маршрутизация по приложениям (какие программы идут по правилам, а какие напрямую)
//	tunnels    — дополнительные туннели (без основного VPN не добавляются)
//
// link == nil — режим «только МГТУ»: основного сервера нет, bmstu.ru идёт в туннель университета,
// всё остальное (и DNS) — напрямую.
func BuildConfig(link *ProxyLink, serverIP, localDNS string, exceptions []string, builtins Builtins, bmstu *BmstuRoute, apps AppRules, tunnels []TunnelRoute, tun TunOptions) (string, error) {
	corpOnly := link == nil
	if corpOnly {
		tunnels = nil
	}
	apps = withTunnelApps(apps, tunnels)
	var userDomains, userCIDRs []string
	for _, item := range exceptions {
		if IsCIDR(item) {
			userCIDRs = append(userCIDRs, item)
		} else {
			userDomains = append(userDomains, item)
		}
	}

	logCfg := obj{"loglevel": "warning", "access": "none"}
	if tun.Debug {
		logCfg = obj{"loglevel": "info", "dnsLog": true}
	}
	if tun.LogFile != "" {
		logCfg["error"] = tun.LogFile
	}

	// Первый outbound — маршрут по умолчанию: proxy (как final: proxy), без основного VPN — direct
	var outbounds arr
	if !corpOnly {
		proxy, err := proxyOutbound(link, serverIP, "proxy")
		if err != nil {
			return "", err
		}
		outbounds = append(outbounds, proxy)
	}
	for _, t := range tunnels {
		out, err := proxyOutbound(t.Link, t.ServerIP, t.Tag)
		if err != nil {
			return "", err
		}
		outbounds = append(outbounds, out)
	}
	outbounds = append(outbounds,
		obj{"tag": "direct", "protocol": "freedom",
			"streamSettings": obj{"sockopt": obj{"domainStrategy": "UseIPv4"}}},
		obj{"tag": "block", "protocol": "blackhole"},
		obj{"tag": "dns-out", "protocol": "dns", "settings": obj{"nonIPQuery": "reject"}},
	)
	if bmstu != nil {
		outbounds = append(outbounds, bmstuOutbound(bmstu))
	}
	// DNS сети при основном VPN — под постоянным адресом NetDNSAddress через выход net-dns: при смене сети
	// меняется только выход. Без основного VPN (только МГТУ) — как раньше, адресом сети напрямую.
	netDNS, netDNSOut := localDNS, "direct"
	if localDNS != "" && !corpOnly {
		netDNS, netDNSOut = NetDNSAddress, NetDNSTag
		outbounds = append(outbounds, NetDNSOutbound(localDNS))
	}

	dns := dnsConfig(netDNS, builtins.Direct, userDomains)
	if corpOnly {
		dns = directDNSConfig(netDNS)
	}
	root := obj{
		"log":       logCfg,
		"dns":       dns,
		"inbounds":  arr{tunInbound(tun)},
		"outbounds": outbounds,
		"routing":   routing(netDNS, netDNSOut, builtins, userDomains, userCIDRs, bmstu != nil, corpOnly, apps, tunnels),
	}
	b, err := json.MarshalIndent(root, "", "  ")
	return string(b), err
}

// BuildPingConfig — конфиг для замера задержки сервера: только выход на сервер, без TUN и правил.
func BuildPingConfig(link *ProxyLink, serverIP string) (string, error) {
	proxy, err := proxyOutbound(link, serverIP, "proxy")
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(obj{"log": obj{"loglevel": "none"}, "outbounds": arr{proxy}})
	return string(b), err
}

func tunInbound(t TunOptions) obj {
	gateway := arr{TunAddress + "/30"}
	routes := arr{"0.0.0.0/0"}
	if t.IPv6 {
		gateway = append(gateway, TunAddress6+"/126")
		routes = append(routes, "::/0")
	}
	settings := obj{
		"name":                   t.Name,
		"mtu":                    MTU,
		"gateway":                gateway,
		"autoSystemRoutingTable": routes,
		// Сокеты самого Xray (к VPS и напрямую) привязываются к физическому интерфейсу
		"autoOutboundsInterface": "auto",
	}
	if t.SetDNS {
		settings["dns"] = arr{TunDNS}
	}
	if t.DNSToGateway {
		settings["autoSystemDnsToGateway"] = true
	}
	if t.BlockDNSLeak {
		settings["autoSystemWfpBlockLeak"] = arr{"dns"}
	}
	return obj{
		"tag":      "tun-in",
		"port":     0,
		"protocol": "tun",
		"settings": settings,
		// Аналог sniff в sing-box: домен берётся из TLS SNI / HTTP Host, адрес назначения не меняется
		"sniffing": obj{
			"enabled":      true,
			"destOverride": arr{"http", "tls", "quic"},
			"routeOnly":    true,
		},
	}
}

func bmstuOutbound(r *BmstuRoute) obj {
	return obj{
		"tag":      "bmstu",
		"protocol": "socks",
		"settings": obj{"servers": arr{obj{
			"address": "127.0.0.1",
			"port":    r.Port,
			"users":   arr{obj{"user": r.User, "pass": r.Password}},
		}}},
	}
}

func dnsServer(address string) obj {
	return obj{"address": address, "timeoutMs": DNSTimeoutMs}
}

// dnsConfig — как в Android 1.4: напрямую по UDP 53 запросы идут только к DNS, выданному сетью (в
// корпоративных сетях вроде Wi-Fi МГТУ внешний UDP 53 закрыт). Запасные — по TCP и DoH.
func dnsConfig(localDNS string, direct, userDomains []string) obj {
	domains := domainList(direct, userDomains)
	servers := arr{bmstuDNSServer()}
	// Российские домены и исключения — через DNS текущей сети (как local-dns на Pi), затем запасные.
	// Без доменов такие серверы стали бы общими, поэтому при пустом списке они не добавляются
	if len(domains) > 0 {
		if localDNS != "" {
			s := dnsServer(localDNS)
			s["port"], s["domains"], s["skipFallback"] = 53, domains, true
			servers = append(servers, s)
		}
		for _, address := range FallbackLocalDNS {
			s := dnsServer(address)
			s["domains"], s["skipFallback"] = domains, true
			servers = append(servers, s)
		}
	}
	// Остальное — через VPN: Google DNS по TCP, затем DoH Cloudflare
	for _, address := range ProxyDNS {
		servers = append(servers, dnsServer(address))
	}
	return obj{"tag": "dns-internal", "queryStrategy": "UseIPv4", "servers": servers}
}

// directDNSConfig — DNS без основного VPN: все домены через DNS сети, затем запасные (TCP и DoH напрямую).
func directDNSConfig(localDNS string) obj {
	servers := arr{bmstuDNSServer()}
	if localDNS != "" {
		s := dnsServer(localDNS)
		s["port"] = 53
		servers = append(servers, s)
	}
	for _, address := range FallbackLocalDNS {
		servers = append(servers, dnsServer(address))
	}
	return obj{"tag": "dns-internal", "queryStrategy": "UseIPv4", "servers": servers}
}

func rule(kv ...any) obj {
	r := obj{"type": "field"}
	for i := 0; i+1 < len(kv); i += 2 {
		r[kv[i].(string)] = kv[i+1]
	}
	return r
}

func toArr(items []string) arr {
	a := make(arr, 0, len(items))
	for _, s := range items {
		a = append(a, s)
	}
	return a
}

func routing(netDNS, netDNSOut string, builtins Builtins, userDomains, userCIDRs []string, bmstu, corpOnly bool, apps AppRules, tunnels []TunnelRoute) obj {
	var rules arr
	// DNS МГТУ — в прокси туннеля МГТУ; без МГТУ запрос сразу отклоняется (blackhole закрывает соединение)
	bmstuDNSOut := "block"
	if bmstu {
		bmstuDNSOut = "bmstu"
	}
	rules = append(rules, rule("inboundTag", arr{"dns-internal"}, "ip", arr{BmstuDNSAddress}, "outboundTag", bmstuDNSOut))
	// Запросы DNS-модуля к DNS сети идут напрямую (через выход net-dns), к 8.8.8.8 — через VPN (правило
	// по умолчанию) (у запасных серверов «+local»: они и так идут мимо правил)
	if netDNS != "" {
		rules = append(rules, rule("inboundTag", arr{"dns-internal"}, "ip", arr{netDNS}, "outboundTag", netDNSOut))
	}
	// hijack-dns: любой DNS-запрос из туннеля обрабатывает DNS-модуль Xray. DNS запрашивает системный
	// резолвер, а не сама программа, поэтому он одинаков для всех приложений
	rules = append(rules, rule("inboundTag", arr{"tun-in"}, "port", "53", "outboundTag", "dns-out"))

	// Правила, которые действуют на приложения «по нашим правилам»
	var policy arr
	// Сайты МГТУ — через туннель университета; домен известен из HTTP и TLS, поэтому только TCP. Раньше
	// правила «локальные сети напрямую»: у внутренних сайтов (sup.bmstu.ru) может быть адрес из частной сети,
	// и они уходили бы мимо туннеля (issue #16)
	if bmstu {
		policy = append(policy, rule("domain", arr{"domain:" + BmstuDomain}, "network", "tcp", "outboundTag", "bmstu"))
		// QUIC к сайтам МГТУ отклоняется: прокси туннеля только TCP, браузер перейдёт на TCP
		policy = append(policy, rule("domain", arr{"domain:" + BmstuDomain}, "network", "udp", "port", "443", "outboundTag", "block"))
	}
	if !corpOnly {
		// Локальная сеть и VPN-протоколы — напрямую. Среди правил «по нашим правилам», но для всех приложений
		// итог тот же: исключённые и невыбранные программы и так идут напрямую
		policy = append(policy, rule("ip", toArr(PrivateCIDRs), "outboundTag", "direct"))
		policy = append(policy, rule("port", DirectPorts, "outboundTag", "direct"))
	}
	// Домены и подсети дополнительных туннелей — раньше «Напрямую»: выбор пользователя для конкретного
	// сайта важнее общих правил (так можно пустить через туннель и сайт в зоне .ru)
	for _, t := range tunnels {
		var names, cidrs []string
		for _, d := range t.Domains {
			if IsCIDR(d) {
				cidrs = append(cidrs, d)
			} else {
				names = append(names, d)
			}
		}
		if domains := domainList(names, nil); len(domains) > 0 {
			// QUIC отклоняется, как и для основного сервера: браузер перейдёт на TCP
			policy = append(policy, rule("domain", domains, "network", "udp", "port", "443", "outboundTag", "block"))
			policy = append(policy, rule("domain", domains, "outboundTag", t.Tag))
		}
		if len(cidrs) > 0 {
			policy = append(policy, rule("ip", toArr(cidrs), "outboundTag", t.Tag))
		}
	}
	// Без основного VPN всё остальное и так идёт напрямую: остальные правила не нужны
	if !corpOnly {
		// Правило с пустым списком доменов не добавляется (все встроенные могли быть удалены)
		if tunnels := domainList(builtins.Tunnel, nil); len(tunnels) > 0 {
			policy = append(policy, rule("domain", tunnels, "outboundTag", "direct"))
		}
		if direct := domainList(builtins.Direct, userDomains); len(direct) > 0 {
			policy = append(policy, rule("domain", direct, "outboundTag", "direct"))
		}
		if len(userCIDRs) > 0 {
			policy = append(policy, rule("ip", toArr(userCIDRs), "outboundTag", "direct"))
		}
		// QUIC к зарубежным ресурсам отклоняется: приложения сразу переходят на TCP
		policy = append(policy, rule("network", "udp", "port", "443", "outboundTag", "block"))
	}

	// Программы дополнительных туннелей: всё, что не ушло напрямую по правилам выше, идёт не на основной
	// сервер, а в свой туннель (после всех правил «по нашим правилам», как в Android)
	var tunnelApps arr
	for _, t := range tunnels {
		if n := processNames(t.Processes); len(n) > 0 {
			tunnelApps = append(tunnelApps, rule("process", n, "outboundTag", t.Tag))
		}
	}

	// Маршрутизация по приложениям (процессам)
	names := processNames(apps.Names)
	switch {
	case apps.Mode == AppsExclude && len(names) > 0:
		// Выбранные — целиком напрямую (и мимо туннеля МГТУ), остальные — по правилам
		rules = append(rules, rule("process", names, "outboundTag", "direct"))
		rules = append(rules, policy...)
		rules = append(rules, tunnelApps...)
	case apps.Mode == AppsInclude && len(names) > 0:
		// По правилам — только выбранные: у каждого правила условие «процесс из списка»; выбранные, не
		// попавшие ни под одно правило, — в маршрут по умолчанию; все остальные приложения — напрямую
		for _, r := range policy {
			r.(obj)["process"] = names
			rules = append(rules, r)
		}
		rules = append(rules, tunnelApps...)
		def := "direct"
		if !corpOnly {
			def = "proxy"
		}
		rules = append(rules, rule("process", names, "network", "tcp,udp", "outboundTag", def))
		rules = append(rules, rule("network", "tcp,udp", "outboundTag", "direct"))
	default:
		rules = append(rules, policy...)
		rules = append(rules, tunnelApps...)
	}
	return obj{"domainStrategy": "AsIs", "rules": rules}
}

// withTunnelApps — программы туннелей всегда идут по правилам (как на Android они всегда попадают
// в туннель): в режиме «Только выбранные» они добавляются к выбранным, в «Кроме выбранных» не исключаются.
func withTunnelApps(apps AppRules, tunnels []TunnelRoute) AppRules {
	inTunnel := map[string]bool{}
	var extra []string
	for _, t := range tunnels {
		for _, p := range t.Processes {
			if k := strings.ToLower(strings.TrimSpace(p)); k != "" && !inTunnel[k] {
				inTunnel[k] = true
				extra = append(extra, strings.TrimSpace(p))
			}
		}
	}
	if len(extra) == 0 {
		return apps
	}
	switch apps.Mode {
	case AppsInclude:
		if len(apps.Names) == 0 {
			return apps // никто не выбран — по правилам и так идут все
		}
		names := append([]string{}, apps.Names...)
		have := map[string]bool{}
		for _, n := range names {
			have[strings.ToLower(n)] = true
		}
		for _, p := range extra {
			if !have[strings.ToLower(p)] {
				names = append(names, p)
			}
		}
		return AppRules{Mode: apps.Mode, Names: names}
	case AppsExclude:
		var names []string
		for _, n := range apps.Names {
			if !inTunnel[strings.ToLower(strings.TrimSpace(n))] {
				names = append(names, n)
			}
		}
		return AppRules{Mode: apps.Mode, Names: names}
	}
	return apps
}

// processNames — имена процессов для правила Xray. Xray сравнивает имя без «.exe» с учётом регистра,
// поэтому к имени добавляется вариант в нижнем регистре (имя, введённое вручную, может отличаться).
func processNames(names []string) arr {
	seen := map[string]bool{}
	var a arr
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		for _, v := range []string{n, strings.ToLower(n)} {
			if !seen[v] {
				seen[v] = true
				a = append(a, v)
			}
		}
	}
	return a
}

// domain:example.com в Xray — сам домен и все поддомены (как domain_suffix в sing-box).
func domainList(builtin, extra []string) arr {
	all := append(append([]string{}, builtin...), extra...)
	var a arr
	for _, name := range Compact(all) {
		a = append(a, "domain:"+name)
	}
	return a
}

// VLESS-выход: то же, что update_xray в update-vpn.py.
func proxyOutbound(p *ProxyLink, serverIP, tag string) (obj, error) {
	if p.IsHysteria() {
		return hysteriaOutbound(p, serverIP, tag), nil
	}
	enc := p.Encryption
	if enc == "" {
		enc = "none"
	}
	user := obj{"id": p.UUID, "encryption": enc}
	if p.Flow != "" {
		user["flow"] = p.Flow
	}
	stream := obj{"network": p.Network, "security": p.Security}
	fp := p.FP
	if fp == "" {
		fp = "chrome"
	}
	switch p.Security {
	case "reality":
		sn := p.SNI
		if sn == "" {
			sn = p.Server
		}
		stream["realitySettings"] = obj{"show": false, "fingerprint": fp, "serverName": sn,
			"publicKey": p.PBK, "shortId": p.SID, "spiderX": ""}
	case "tls":
		tls := obj{"serverName": firstNonEmpty(p.SNI, p.Host, p.Server), "fingerprint": fp}
		if p.ALPN != "" {
			tls["alpn"] = alpnList(p.ALPN)
		}
		applyCertChecks(tls, p)
		stream["tlsSettings"] = tls
	}
	// Параметр fm: фрагментация TLS Hello и другие маски поверх транспорта
	if fm := jsonObject(p.Finalmask); fm != nil {
		stream["finalmask"] = fm
	}
	switch p.Network {
	case "ws", "httpupgrade", "xhttp":
		path := p.Path
		if path == "" {
			path = "/"
		}
		t := obj{"path": path}
		if host := firstNonEmpty(p.Host, p.SNI); host != "" {
			t["host"] = host
		}
		if p.Network == "xhttp" {
			if p.Mode != "" {
				t["mode"] = p.Mode
			}
			// extra: xmux, паддинг и прочие настройки xhttp от панели
			if extra := jsonObject(p.Extra); extra != nil {
				t["extra"] = extra
			}
		}
		stream[p.Network+"Settings"] = t
	case "grpc":
		stream["grpcSettings"] = obj{"serviceName": p.ServiceName}
	}

	out := obj{
		"tag":            tag,
		"protocol":       "vless",
		"settings":       obj{"vnext": arr{obj{"address": serverIP, "port": p.Port, "users": arr{user}}}},
		"streamSettings": stream,
	}
	// Mux несовместим с flow xtls-rprx-vision, а XHTTP мультиплексирует соединения сам (xmux)
	if p.Flow == "" && p.Network != "xhttp" {
		out["mux"] = obj{"enabled": true, "concurrency": 8, "xudpConcurrency": 16, "xudpProxyUDP443": "reject"}
	}
	return out, nil
}

// Hysteria2 (QUIC): protocol hysteria версии 2, TLS с ALPN h3, обфускация salamander — маска finalmask.udp.
func hysteriaOutbound(p *ProxyLink, serverIP, tag string) obj {
	alpn := p.ALPN
	if alpn == "" {
		alpn = "h3"
	}
	tls := obj{"serverName": firstNonEmpty(p.SNI, p.Server), "alpn": alpnList(alpn)}
	if p.FP != "" {
		tls["fingerprint"] = p.FP
	}
	applyCertChecks(tls, p)
	stream := obj{
		"network":          "hysteria",
		"hysteriaSettings": obj{"version": 2, "auth": p.UUID},
		"security":         "tls",
		"tlsSettings":      tls,
	}
	fm := jsonObject(p.Finalmask)
	if p.Obfs == "salamander" {
		if fm == nil {
			fm = obj{}
		}
		udp, _ := fm["udp"].([]any)
		udp = append(udp, obj{"type": "salamander", "settings": obj{"password": p.ObfsPassword}})
		fm["udp"] = udp
	}
	if fm != nil {
		stream["finalmask"] = fm
	}
	return obj{
		"tag":            tag,
		"protocol":       "hysteria",
		"settings":       obj{"address": serverIP, "port": p.Port, "version": 2},
		"streamSettings": stream,
	}
}

// Проверка сертификата: по другому имени (vcn) и/или по отпечатку (pcs, pinSHA256).
func applyCertChecks(tls obj, p *ProxyLink) {
	if p.VerifyName != "" {
		tls["verifyPeerCertByName"] = p.VerifyName
	}
	if p.PinnedCert != "" {
		tls["pinnedPeerCertSha256"] = p.PinnedCert
	}
}

func alpnList(alpn string) arr {
	var a arr
	for _, s := range strings.Split(alpn, ",") {
		if s = strings.TrimSpace(s); s != "" {
			a = append(a, s)
		}
	}
	return a
}

// jsonObject — JSON-объект из параметра ссылки; nil, если параметра нет или он испорчен.
func jsonObject(text string) obj {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var o obj
	if json.Unmarshal([]byte(text), &o) != nil {
		return nil
	}
	return o
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
