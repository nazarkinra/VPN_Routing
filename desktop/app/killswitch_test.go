package app

import (
	"testing"

	xcore "github.com/xtls/xray-core/core"
)

// TestSyncKillSwitch — блокировка стоит, только пока основной VPN включён, ядра нет и настройка включена.
func TestSyncKillSwitch(t *testing.T) {
	enabled := 0
	oldS, oldE, oldD := killSwitchSupported, enableKillSwitch, disableKillSwitch
	killSwitchSupported = func() bool { return true }
	enableKillSwitch = func() error { enabled++; return nil }
	disableKillSwitch = func() { enabled-- }
	defer func() { killSwitchSupported, enableKillSwitch, disableKillSwitch = oldS, oldE, oldD }()

	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	v := &VPN{store: store}
	check := func(step string, want bool) {
		t.Helper()
		v.syncKillSwitch()
		if v.KillSwitchActive() != want || enabled != map[bool]int{false: 0, true: 1}[want] {
			t.Fatalf("%s: active=%v filters=%d, want %v", step, v.KillSwitchActive(), enabled, want)
		}
	}

	v.mainOn = true
	check("настройка выключена", false)

	p := store.Prefs()
	p.KillSwitch = true
	store.SetPrefs(p)
	check("VPN подключается", true)
	check("повторный вызов", true)

	v.inst = &xcore.Instance{}
	check("ядро работает", false)

	v.inst = nil
	check("перезапуск ядра", true)

	v.mainOn = false
	check("VPN выключен", false)

	v.mainOn = true
	check("снова включён", true)
	p.KillSwitch = false
	store.SetPrefs(p)
	check("настройку выключили", false)
}
