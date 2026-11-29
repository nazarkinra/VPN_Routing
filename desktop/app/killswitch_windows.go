package app

import firewall "vpnrouting/desktop/wfp"

// Kill switch на Windows — фильтры WFP (пакет wfp — копия из wireguard-windows) в динамической сессии: всё, кроме трафика
// нашего процесса, loopback, DHCP и NDP, блокируется. Сессия динамическая — если программа упадёт или
// будет закрыта, Windows сама снимает фильтры, и интернет не останется заблокированным навсегда.

var killSwitchSupported = func() bool { return true }

// enableKillSwitch — TUN в это время нет, поэтому разрешённого интерфейса тоже нет (LUID 0).
var enableKillSwitch = func() error { return firewall.EnableFirewall(0, false, nil) }

var disableKillSwitch = func() { firewall.DisableFirewall() }
