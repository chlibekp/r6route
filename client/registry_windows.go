//go:build windows

package main

import "golang.org/x/sys/windows/registry"

func windowsRegistryCreate(path string) (registry.Key, bool, error) {
	return registry.CreateKey(registry.LOCAL_MACHINE, path, registry.SET_VALUE|registry.QUERY_VALUE)
}
