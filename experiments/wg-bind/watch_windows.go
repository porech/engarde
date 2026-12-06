package wgbind

import "golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"

func watchChanges(notify func()) func() {
	a, _ := winipcfg.RegisterUnicastAddressChangeCallback(func(winipcfg.MibNotificationType, *winipcfg.MibUnicastIPAddressRow) { notify() })
	b, _ := winipcfg.RegisterInterfaceChangeCallback(func(winipcfg.MibNotificationType, *winipcfg.MibIPInterfaceRow) { notify() })
	return func() {
		if a != nil {
			a.Unregister()
		}
		if b != nil {
			b.Unregister()
		}
	}
}
