//go:build windows

package main

// The Windows side of "Follow my location": the backup lives under
// HKCU\Software\IPTray (engine: follow_core.go).

import "golang.org/x/sys/windows/registry"

const stateKey = `Software\IPTray`

func init() { followers = []*follower{tzFollower, localeFollower} }

// registryStore keeps the backup values under HKCU\Software\IPTray.
type registryStore struct{}

func (registryStore) get(name string) string {
	k, err := registry.OpenKey(registry.CURRENT_USER, stateKey, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, _ := k.GetStringValue(name)
	return v
}

func (registryStore) put(name, value string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, stateKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(name, value)
}

func (registryStore) del(name string) {
	if k, err := registry.OpenKey(registry.CURRENT_USER, stateKey, registry.SET_VALUE); err == nil {
		k.DeleteValue(name)
		k.Close()
	}
}
