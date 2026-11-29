//go:build !windows

package app

import "errors"

var killSwitchSupported = func() bool { return false }

var enableKillSwitch = func() error { return errors.New("kill switch есть только на Windows") }

var disableKillSwitch = func() {}
